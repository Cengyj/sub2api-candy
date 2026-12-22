//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func (f *candyWorkerFixture) continuousPreview(cfg candy.MonitorConfig, start bool) candy.MonitorCommand {
	f.t.Helper()
	site, err := f.second.Settings(f.t.Context(), false)
	require.NoError(f.t, err)
	f.plan = service.CandyMonitorPlan{Start: start, SiteVersion: site.Version, Mode: "standard", Config: cfg, Preview: &candy.MonitorPreview{Config: cfg}}
	cmd := f.preview("save-policy")
	cmd.Start = start
	return cmd
}

func (f *candyWorkerFixture) continuousClaim(j service.CandyMonitorJob, model string) service.CandyMonitorJob {
	f.t.Helper()
	ctx := f.t.Context()
	c, err := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, j)
	require.NoError(f.t, err)
	require.Equal(f.t, j.AccountID, c.AccountID)
	require.Equal(f.t, j.GroupID > 0 && !(j.Config.FailureAction == "move" && j.ActionID != 0), c.Bound)
	c.Capacity.Allowed, c.Capacity.UpstreamModel = true, model
	got, err := f.second.Claim(ctx, j, c, "")
	require.NoError(f.t, err)
	require.NotNil(f.t, got)
	require.Equal(f.t, model, got.UpstreamModel)
	require.NoError(f.t, f.first.Heartbeat(ctx, *got, true))
	require.NoError(f.t, f.second.Heartbeat(ctx, *got, false))
	return *got
}

func (f *candyWorkerFixture) continuousQuery(query string, args ...any) {
	f.t.Helper()
	var ok bool
	require.NoError(f.t, f.db.QueryRowContext(f.t.Context(), query, args...).Scan(&ok))
	require.True(f.t, ok, query)
}

func TestCandyContinuousCycleDynamicScope(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	f.exec("DELETE FROM account_groups WHERE group_id=$1", workerGroup)
	cfg := continuousEvidenceJob(1, "pause", 3, false).Config
	cmd := f.continuousPreview(cfg, true)
	scope := f.first.(service.CandyContinuousPreviewSource)
	snap, err := scope.ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Empty(t, snap.Checks)
	require.Zero(t, snap.Members)
	// Membership may change while the ticket is in flight. Redirection
	// or toggling its grant must still require a separate confirmation.
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account, workerGroup)
	other := f.plan
	other.Start = false
	bad := cmd
	bad.Start = false
	_, err = f.second.Apply(ctx, workerOwner, bad, other)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = f.second.Apply(ctx, workerOther, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.policy = f.apply(cmd)
	f.continuousQuery(`SELECT enabled AND NOT allow_removal AND NOT allow_auto_restore FROM candy_monitor_settings`)
	f.continuousQuery(`SELECT config->'account_ids'='[]'::jsonb AND expires_at>NOW()+interval '100 years'
      AND EXISTS(SELECT 1 FROM candy_monitor_control_accounts WHERE account_id=$2) FROM candy_monitor_policies WHERE id=$1`, f.policy, f.account)
	jobs, err := f.first.Due(ctx, 16)
	require.NoError(t, err)
	require.Empty(t, jobs, "an account waits for enrollment on all replicas")
	f.continuousQuery("SELECT next_due IS NULL AND reason='fleet_unconfirmed' AND sequence=0 FROM candy_monitor_targets")
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint] WHERE instance_id=$2`, f.account, service.RequestIDPrefix())
	jobs, err = f.second.Due(ctx, 16)
	require.NoError(t, err)
	require.Empty(t, jobs, "one replica is not enough")
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
      control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
	jobs, err = f.first.Due(ctx, 16)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, workerGroup, jobs[0].GroupID)
	j := f.continuousClaim(jobs[0], "gpt-6-astra")
	// A member added to the same group must not disturb this dispatch.
	newMember := f.account + 1
	f.exec(`INSERT INTO accounts(id,name,platform,type) VALUES($1,'new','openai','apikey')`, newMember)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", newMember, workerGroup)
	otherJobs, err := f.second.Due(ctx, 16)
	require.NoError(t, err)
	require.Empty(t, otherJobs)
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint,$2::bigint],
      control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account, newMember)
	otherJobs, err = f.second.Due(ctx, 16)
	require.NoError(t, err)
	require.Len(t, otherJobs, 1)
	require.Equal(t, newMember, otherJobs[0].AccountID)
	f.continuousQuery("SELECT count(*)=2 FROM candy_monitor_control_accounts")
	require.NoError(t, f.second.Heartbeat(ctx, j, false))
	f.continuousQuery("SELECT count(*)=1 FROM candy_monitor_reservations WHERE continuous")
	f.budget(0, 0, 0, 1)
	s, err := f.second.Settings(ctx, true)
	require.NoError(t, err)
	require.Equal(t, 1, s.ContinuousReserved)
	// Removing the old member cancels only its in-flight work.
	f.exec("DELETE FROM account_groups WHERE group_id=$1 AND account_id=$2", workerGroup, f.account)
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, false), candy.ErrCancelled)
	same, err := f.second.Due(ctx, 16)
	require.NoError(t, err)
	require.Equal(t, otherJobs, same)
	f.status(j.ID, "cancelling", "membership_changed")
	decision, err := f.first.Complete(ctx, j, "interrupted")
	require.NoError(t, err)
	require.False(t, decision)
	f.status(j.ID, "cancelled", "membership_changed")
	f.continuousQuery("SELECT count(*)=1 AND min(account_id)=$1 FROM candy_monitor_targets", newMember)
	f.apply(candy.MonitorCommand{Op: "pause", OperationID: uuid.NewString(), Version: 1, ID: f.policy})
	f.status(otherJobs[0].ID, "cancelled", "paused")
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account, workerGroup)
	jobs, err = f.second.Due(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, jobs)
	f.apply(f.continuousPreview(cfg, true))
	jobs, err = f.second.Due(ctx, 10)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	f.continuousQuery("SELECT count(*)=2 AND bool_and(next_due>NOW()+interval '100 seconds') FROM candy_monitor_targets")
}

func TestCandyContinuousCycleBoundedPreviewAndIndependentGrant(t *testing.T) {
	f := newCandyWorkerFixture(t)
	ctx := t.Context()
	f.exec(`INSERT INTO accounts(id,name,platform,type)
        SELECT $1::bigint+i,'new','openai','apikey' FROM generate_series(1,110) i`, f.account)
	f.exec(`INSERT INTO account_groups(account_id,group_id)
        SELECT $1::bigint+i,$2 FROM generate_series(1,110) i`, f.account, workerGroup)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	cmd := f.continuousPreview(cfg, false)
	s, err := f.first.(service.CandyContinuousPreviewSource).ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Equal(t, 111, s.Members)
	require.Len(t, s.Checks, 100)
	f.policy = f.apply(cmd)
	f.continuousQuery("SELECT count(*)=111 AND bool_and(next_due IS NULL) FROM candy_monitor_targets")
	for _, op := range []string{"observe-once", "enable", "arm-removal", "disarm-removal"} {
		before := f.preview(op)
		_, err = f.second.Apply(ctx, workerOwner, before, f.plan)
		require.ErrorIs(t, err, candy.ErrConflict, op)
	}
	f.apply(f.continuousPreview(cfg, true))
	f.continuousQuery("SELECT count(*)=111 AND bool_and(next_due IS NOT NULL) FROM candy_monitor_targets")
	f.continuousQuery("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_control_accounts)")
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_runs")
	f.continuousQuery("SELECT count(*)=2 FROM candy_monitor_revisions")
	before := f.continuousPreview(cfg, false)
	f.exec("UPDATE users SET status='disabled' WHERE id=$1", workerOwner)
	f.exec("UPDATE users SET status='active' WHERE id=$1", workerOwner)
	_, err = f.first.Apply(ctx, workerOwner, before, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
}

func TestCandyContinuousCyclePreviewManualOverride(t *testing.T) {
	f := newCandyWorkerFixture(t)
	ctx := t.Context()
	scope := f.first.(service.CandyContinuousPreviewSource)
	f.exec(`INSERT INTO accounts(id,name,platform,type)
		SELECT $1::bigint+i,'new','openai','apikey' FROM generate_series(1,100) i`, f.account)
	f.exec(`INSERT INTO account_groups(account_id,group_id)
		SELECT $1::bigint+i,$2 FROM generate_series(1,100) i`, f.account, workerGroup)
	cfg := continuousEvidenceJob(1, "pause", 3, false).Config
	id := f.apply(f.continuousPreview(cfg, false))
	f.exec(`UPDATE candy_monitor_targets SET manual_override=true
		WHERE policy_id=$1 AND account_id IN ($2,$3)`, id, f.account, f.account+100)
	cmd := candy.MonitorCommand{Op: "preview", ID: id, Version: 1, Config: cfg, Start: true}
	snap, err := scope.ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Equal(t, 101, snap.Members)
	require.Len(t, snap.Checks, 100)
	require.Equal(t, f.account, snap.Checks[0].AccountID)
	require.Equal(t, []int64{f.account}, snap.ManualOverrideIDs)
	cmd.Config.GroupID, cmd.Config.AccountIDs = 0, []int64{f.account + 100}
	snap, err = scope.ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Equal(t, []int64{f.account + 100}, snap.ManualOverrideIDs)
	_, err = scope.ContinuousScope(ctx, workerOther, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	cfg.Name = "independent"
	cmd.ID = f.apply(f.continuousPreview(cfg, false))
	require.NotEqual(t, id, cmd.ID)
	snap, err = scope.ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Empty(t, snap.ManualOverrideIDs)
}

func TestCandyContinuousCycleControlAndReenable(t *testing.T) {
	for _, action := range []string{"pause", "move"} {
		t.Run(action, func(t *testing.T) {
			f := newCandyWorkerFixture(t)
			ctx := t.Context()
			cfg := continuousEvidenceJob(1, action, 1, false).Config
			if action == "pause" {
				cfg.GroupID, cfg.AccountIDs = 0, []int64{f.account}
			} else {
				f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'destination','openai')", cfg.TargetGroupID)
			}
			f.exec("CREATE TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL)")
			f.policy = f.apply(f.continuousPreview(cfg, true))
			f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
                control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
			jobs, err := f.first.Due(ctx, 8)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			j := f.continuousClaim(jobs[0], cfg.Model)
			// Simulate committed provider receipts in this private schema.
			q := continuousReportFor(j, false).Rounds[0]
			f.exec(`INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,
               status,called,answer,output,model,effort) VALUES($1,1,'random',$2,$3,$4,$5,$6,$7,$8,true,$9,$10,$11,$12)`,
				j.ReportID, q.Version, pq.Array(q.Numbers[:]), q.Prompt, q.Expected, q.Circles, q.Stars, q.Status, q.Answer, q.Output, q.Model, q.Effort)
			f.exec("UPDATE candy_evaluation_reports SET status='completed',lease_until=NULL,updated_at=clock_timestamp() WHERE id=$1", j.ReportID)
			decide, err := f.second.Complete(ctx, j, "")
			require.NoError(t, err)
			require.True(t, decide)
			c, err := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, j)
			require.NoError(t, err)
			c.Capacity.UpstreamModel, c.Capacity.Allowed, c.GuardReady = cfg.Model, true, true
			require.NoError(t, f.first.Decide(ctx, j, c))
			f.continuousQuery("SELECT state='removed' AND control_kind=$1 FROM candy_monitor_actions", action)
			f.apply(candy.MonitorCommand{Op: "pause", OperationID: uuid.NewString(), ID: f.policy, Version: 1})
			f.continuousQuery("SELECT state='removed' AND retest_until IS NULL AND auto_restore_until IS NULL FROM candy_monitor_actions")
			changed := cfg
			changed.FailureThreshold = 2
			cmd := f.continuousPreview(changed, true)
			_, err = f.first.Apply(ctx, workerOwner, cmd, f.plan)
			require.ErrorIs(t, err, candy.ErrConflict)
			var sibling service.CandyMonitorJob
			if action == "move" {
				// The destination's own observation starts a little earlier.
				// Its in-flight request must not starve the recovery patrol.
				owner := f.policy
				f.policy = 0
				observe := continuousEvidenceJob(1, "none", 3, false).Config
				observe.GroupID, observe.Name = cfg.TargetGroupID, "destination"
				f.apply(f.continuousPreview(observe, true))
				pending, e := f.first.Due(ctx, 8)
				require.NoError(t, e)
				require.Len(t, pending, 1)
				require.Equal(t, cfg.TargetGroupID, pending[0].GroupID)
				sibling = f.continuousClaim(pending[0], observe.Model)
				f.policy = owner
			}
			f.apply(f.continuousPreview(cfg, true))
			jobs, err = f.second.Due(ctx, 8)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			require.Equal(t, "retest", jobs[0].Origin)
			require.Positive(t, jobs[0].ActionID)
			if action == "move" {
				require.Empty(t, jobs[0].Reason)
				check, e := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, jobs[0])
				require.NoError(t, e)
				check.Capacity.UpstreamModel, check.Capacity.Allowed = cfg.Model, true
				claimed, e := f.second.Claim(ctx, jobs[0], check, "")
				require.NoError(t, e)
				require.Nil(t, claimed)
				first := jobs[0]
				f.continuousQuery(`SELECT status='pending' AND reason='cluster_busy' AND retry_at<=latest_start
					AND report_id IS NULL AND token IS NULL AND NOT EXISTS
					(SELECT 1 FROM candy_monitor_reservations WHERE run_id=$1) FROM candy_monitor_runs WHERE id=$1`, first.ID)
				// With two account slots the service precheck now sees only
				// one free business slot and cannot return a capacity grant.
				f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp() WHERE id=$1", first.ID)
				denied := service.CandyMonitorCheck{AccountID: f.account, RunMode: "standard",
					Capacity: service.CandyMonitorCapacityResult{Reason: "account_busy"}}
				claimed, e = f.first.Claim(ctx, first, denied, "account_busy")
				require.NoError(t, e)
				require.Nil(t, claimed)
				f.continuousQuery(`SELECT status='pending' AND reason='cluster_busy' AND retry_at<=latest_start
					AND report_id IS NULL AND token IS NULL AND NOT EXISTS
					(SELECT 1 FROM candy_monitor_reservations WHERE run_id=$1) FROM candy_monitor_runs WHERE id=$1`, first.ID)
				_, e = f.first.Complete(ctx, sibling, "interrupted")
				require.NoError(t, e)
				// Advance just this pending retry. No second sequence or window.
				f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp() WHERE id=$1", first.ID)
				jobs, err = f.first.Due(ctx, 8)
				require.NoError(t, err)
				require.Len(t, jobs, 1)
				require.Equal(t, first.ID, jobs[0].ID)
				require.Equal(t, first.Sequence, jobs[0].Sequence)
				require.Equal(t, first.LatestStart, jobs[0].LatestStart)
			}
			got := f.continuousClaim(jobs[0], cfg.Model)
			require.Empty(t, got.Reason)
			require.Greater(t, got.WindowEnd.Sub(f.now()), 90*time.Second)
			f.exec("UPDATE accounts SET schedulable=false WHERE id=$1", f.account)
			require.ErrorIs(t, f.first.Heartbeat(ctx, got, false), candy.ErrCancelled)
			jobs, err = f.first.Due(ctx, 10)
			require.NoError(t, err)
			require.Empty(t, jobs)
			f.continuousQuery("SELECT state='taken_over' AND reason='manual_override' FROM candy_monitor_actions")
			f.continuousQuery("SELECT manual_override AND next_due IS NULL AND action_id IS NULL FROM candy_monitor_targets WHERE policy_id=$1", f.policy)
			f.continuousQuery("SELECT NOT schedulable FROM accounts WHERE id=$1", f.account)
			f.apply(f.continuousPreview(cfg, true))
			f.continuousQuery("SELECT manual_override AND next_due IS NULL FROM candy_monitor_targets WHERE policy_id=$1", f.policy)
			f.exec("INSERT INTO groups(id,name,platform) VALUES(99,'independent','openai')")
			other := cfg
			other.GroupID, other.AccountIDs = 99, []int64{}
			switchGroup := f.continuousPreview(other, true)
			f.apply(switchGroup)
			f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_targets WHERE policy_id=$1", f.policy)
			f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,99)", f.account)
			// Only the prior action records this takeover before the next scan.
			preview := candy.MonitorCommand{Op: "preview", ID: f.policy, Version: switchGroup.Version + 1, Config: other, Start: true}
			snap, err := f.first.(service.CandyContinuousPreviewSource).ContinuousScope(ctx, workerOwner, preview)
			require.NoError(t, err)
			require.Equal(t, []int64{f.account}, snap.ManualOverrideIDs)
			jobs, err = f.second.Due(ctx, 10)
			require.NoError(t, err)
			require.Empty(t, jobs, "switching a group must not take over a human-controlled account")
			f.continuousQuery("SELECT manual_override AND next_due IS NULL FROM candy_monitor_targets WHERE policy_id=$1", f.policy)
		})
	}
}

func TestCandyContinuousCyclePreflightGroupRace(t *testing.T) {
	for _, edit := range []bool{false, true} {
		name := "unrelated new member"
		if edit {
			name = "source restrictions changed"
		}
		t.Run(name, func(t *testing.T) {
			f := newCandyWorkerFixture(t)
			ctx := t.Context()
			cfg := continuousEvidenceJob(1, "none", 3, false).Config
			f.policy = f.apply(f.continuousPreview(cfg, true))
			jobs, err := f.first.Due(ctx, 8)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			j := jobs[0]
			c, err := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, j)
			require.NoError(t, err)
			c.Capacity.Allowed, c.Capacity.UpstreamModel = true, cfg.Model
			if edit {
				f.exec(`UPDATE groups SET model_allowlist='{"enabled":true,"models":["other"]}' WHERE id=$1`, workerGroup)
			} else {
				f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'independent','openai','apikey')", f.account+1)
				f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account+1, workerGroup)
			}
			got, err := f.second.Claim(ctx, j, c, "")
			require.NoError(t, err)
			if edit {
				require.Nil(t, got)
				f.status(j.ID, "skipped", "membership_changed")
				f.continuousQuery("SELECT count(*)=0 FROM candy_evaluation_reports")
			} else {
				require.NotNil(t, got)
				require.NoError(t, f.first.Heartbeat(ctx, *got, false))
			}
		})
	}
}

// Two live group policies can discover the same new member in one scan.
// They must receive independent samples, serialized inside the same period.
// A blocked task owns neither a report nor an upstream reservation.
func TestCandyContinuousCycleSimultaneousMembership(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	f.exec("DELETE FROM account_groups WHERE account_id=$1", f.account)
	f.exec("INSERT INTO groups(id,name,platform) VALUES(99,'peer','openai')")
	for _, group := range []int64{workerGroup, 99} {
		cfg := continuousEvidenceJob(1, "none", 3, false).Config
		cfg.GroupID = group
		if group == 99 {
			cfg.Name, cfg.Model = "second", "gpt-6-astra"
		}
		f.apply(f.continuousPreview(cfg, true))
	}
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2),($1,99)", f.account, workerGroup)
	jobs, err := f.first.Due(ctx, 8)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	require.Equal(t, jobs[0].ScheduledFor, jobs[1].ScheduledFor)
	require.NotEqual(t, jobs[0].GroupID, jobs[1].GroupID)
	require.NotEqual(t, jobs[0].Config.Model, jobs[1].Config.Model)
	require.Empty(t, jobs[0].Reason)
	require.Empty(t, jobs[1].Reason)
	first := f.continuousClaim(jobs[0], jobs[0].Config.Model)
	for _, blocked := range []bool{false, true} {
		other := jobs[1]
		c, e := f.second.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, other)
		require.NoError(t, e)
		c.Capacity.Allowed, c.Capacity.UpstreamModel = true, other.Config.Model
		reason := ""
		if blocked {
			reason = "account_busy"
			c.Capacity = service.CandyMonitorCapacityResult{Reason: reason}
		}
		got, e := f.first.Claim(ctx, other, c, reason)
		require.NoError(t, e)
		require.Nil(t, got)
		f.continuousQuery(`SELECT status='pending' AND reason='cluster_busy' AND retry_at<=latest_start
			AND report_id IS NULL AND token IS NULL AND NOT EXISTS
			(SELECT 1 FROM candy_monitor_reservations WHERE run_id=$1) FROM candy_monitor_runs WHERE id=$1`, other.ID)
		f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp() WHERE id=$1", other.ID)
	}
	f.continuousQuery("SELECT count(*)=1 FROM candy_evaluation_reports")
	_, err = f.second.Complete(ctx, first, "interrupted")
	require.NoError(t, err)
	pending, err := f.second.Due(ctx, 8)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, jobs[1].ID, pending[0].ID)
	second := f.continuousClaim(pending[0], jobs[1].Config.Model)
	require.NotEqual(t, first.ReportID, second.ReportID)
	require.NotEqual(t, first.UpstreamModel, second.UpstreamModel)
	require.Equal(t, first.ScheduledFor, second.ScheduledFor)
	f.continuousQuery("SELECT count(*)=2 AND count(*) FILTER (WHERE status='running')=1 FROM candy_evaluation_reports")
	_, err = f.first.Complete(ctx, second, "interrupted")
	require.NoError(t, err)
	pending, err = f.first.Due(ctx, 8)
	require.NoError(t, err)
	require.Empty(t, pending)
}
