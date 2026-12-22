//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func readMonitorExec(t *testing.T, tx *sql.Tx, query string, args ...any) {
	t.Helper()
	_, err := tx.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func readMonitorAccount(t *testing.T, tx *sql.Tx, job service.CandyMonitorJob) candy.MonitorSummary {
	t.Helper()
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	page := readMonitorAs[candy.MonitorSummaries](t, q, job.AdminID, candy.MonitorCommand{
		Op: "summaries", AccountIDs: []int64{job.AccountID, job.AccountID},
	})
	require.Equal(t, 3, q.calls)
	require.Len(t, page.Items, 1)
	return page.Items[0]
}

func TestCandyMonitorReadImmediateObservation(t *testing.T) {
	ctx, owner, other := t.Context(), candyFixture(t), candyFixture(t)
	tx, member, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, member)
	foreign := monitorReadFixture(t, tx, other.AdminID, member)
	start := func(job service.CandyMonitorJob) int64 {
		var id int64
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
			  scheduled_for,window_end,latest_start,retry_at,status)
			VALUES($1,$2,'observe',1,$3,$4,0,'once',NOW(),NOW(),NOW(),NOW(),'pending') RETURNING id`,
			job.AdminID, job.PolicyID, job.AccountID, job.GroupID).Scan(&id))
		return id
	}
	once := start(j)
	otherID := start(foreign)
	row := readMonitorAccount(t, tx, j)
	require.Equal(t, "enabled", row.PolicyState)
	require.NotNil(t, row.OnceAttempt)
	require.Equal(t, "pending", row.OnceAttempt.Status)
	require.Equal(t, j.Config.Model, row.OnceAttempt.Model)
	require.Equal(t, once, row.OnceAttempt.RunID)
	require.Equal(t, otherID, readMonitorAccount(t, tx, foreign).OnceAttempt.RunID)
	require.Nil(t, row.LastAttempt)
	require.Nil(t, row.ManualAttempt)
	require.Nil(t, row.LastValid)

	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET status='running',started_at=NOW(),lease_until=NOW()+interval '2 minutes',
		token=$2,report_id=$3 WHERE id=$1`, once, uuid.NewString(), owner.ID)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,$2,$3,$4,'gpt-5.4','gpt-5.4','high','random',2,'running',NOW()+interval '2 minutes')`,
		owner.ID, j.AccountID, j.AdminID, once)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output)
		VALUES($1,1,'random','candy-v1','{3,3,3,3,3,3}','private marker',11,4,7,'correct',TRUE,'11','private marker')`, owner.ID)
	row = readMonitorAccount(t, tx, j)
	require.Equal(t, "running", row.OnceAttempt.Status)
	require.Equal(t, 1, row.OnceAttempt.Correct)
	require.Equal(t, owner.ID, row.OnceAttempt.ReportID)
	require.Nil(t, row.ManualValid)

	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET status='failed',finished_at=NOW(),token=NULL,lease_until=NULL,
		result=jsonb_build_object('status','failed','at',NOW(),'run_id',999,'report_id',$2::text,'output','private marker')
		WHERE id=$1`, once, other.ID)
	readMonitorExec(t, tx, `DELETE FROM candy_monitor_targets WHERE policy_id=$1`, j.PolicyID)
	row = readMonitorAccount(t, tx, j)
	require.Zero(t, row.PolicyCount)
	require.Zero(t, row.PolicyID)
	require.Empty(t, row.PolicyState)
	require.Equal(t, "failed", row.OnceAttempt.Status)
	require.Equal(t, once, row.OnceAttempt.RunID)
	require.Equal(t, owner.ID, row.OnceAttempt.ReportID)
	require.Nil(t, row.LastAttempt)
	require.Nil(t, row.NextDue)
	require.Zero(t, row.Streak)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE id=$1`, owner.ID)
	require.Empty(t, readMonitorAccount(t, tx, j).OnceAttempt.ReportID)
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE id=$1`, once)
	require.Nil(t, readMonitorAccount(t, tx, j).OnceAttempt)
}

func monitorReadContinuousFixture(t *testing.T, tx *sql.Tx, adminID int64, m candyMembership, action string, destination int64) service.CandyMonitorJob {
	t.Helper()
	j := monitorReadFixture(t, tx, adminID, m)
	j.Config = candy.MonitorConfig{
		Name: j.Config.Name, Model: candy.ContinuousDefaultModel, Mode: "random", Effort: "medium", Rounds: 1,
		AcceptUnknownCost: true, Timezone: "UTC", AccountIDs: []int64{}, GroupID: m.GroupID, IntervalSeconds: 120,
		FailureAction: action, FailureThreshold: 5, TargetGroupID: destination,
	}
	if m.GroupID == 0 {
		j.Config.AccountIDs = []int64{m.AccountID}
	}
	require.True(t, j.Config.ValidContinuous())
	raw, err := json.Marshal(j.Config)
	require.NoError(t, err)
	j.UpstreamModel = j.Config.Model
	readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET config=$2,expires_at='9999-12-31 00:00:00Z' WHERE id=$1`, j.PolicyID, raw)
	require.NoError(t, monitorRevision(t.Context(), tx, j.PolicyID))
	readMonitorExec(t, tx, `UPDATE candy_monitor_targets SET upstream_model=$2,next_due=NOW()+interval '90 seconds' WHERE policy_id=$1`,
		j.PolicyID, j.UpstreamModel)
	return j
}

// Use the production writer to persist the chain, its digests, and the
// linked result. Deliberately let the last cycle finish after its due interval.
func monitorReadStreak(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob, count int) int64 {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT NOW()").Scan(&now))
	if j.ActionID > 0 {
		j.Origin = candy.EvidenceRetest
		readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET action_id=$2 WHERE policy_id=$1", j.PolicyID, j.ActionID)
	}
	interval := time.Duration(j.Config.IntervalSeconds) * time.Second
	for i := 1; i <= count; i++ {
		j.Sequence, j.ReportID = int64(i), uuid.NewString()
		j.ScheduledFor = now.Add(-140*time.Second - time.Duration(count-i)*interval)
		// A slow first retest consumes the next tick. The second real run
		// therefore lands two intervals later, with no skipped run in between.
		slowFirst := i == 1 && j.ActionID > 0 && count == candy.ContinuousRestoreThreshold
		if slowFirst {
			j.ScheduledFor = j.ScheduledFor.Add(-interval)
		}
		j.LatestStart = j.ScheduledFor.Add(interval - time.Microsecond)
		j.WindowEnd = j.LatestStart.Add(candy.ScheduleRoundDuration)
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,action_id,sequence,origin,
				scheduled_for,window_end,latest_start,retry_at,status,report_id,token,lease_until,started_at)
			VALUES($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),$8,$9,$10,$11,$12,$10,'running',$13,$14,$11,$10) RETURNING id`,
			j.AdminID, j.PolicyID, j.Config.Name, j.Version, j.AccountID, j.GroupID, j.ActionID, j.Sequence, j.Origin,
			j.ScheduledFor, j.WindowEnd, j.LatestStart, j.ReportID, uuid.NewString()).Scan(&j.ID))
		readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET sequence=$2 WHERE policy_id=$1", j.PolicyID, j.Sequence)
		report := continuousReportFor(j, j.ActionID > 0)
		if slowFirst {
			report.UpdatedAt = j.ScheduledFor.Add(interval + 10*time.Second)
		}
		if i == count {
			report.UpdatedAt = now.Add(-10 * time.Second)
		}
		readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
			(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,'random',1,'completed',$8,$9)`,
			report.ID, j.AccountID, j.AdminID, j.ID, report.Model, report.UpstreamModel, report.Effort, report.CreatedAt, report.UpdatedAt)
		q := report.Rounds[0]
		readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
			(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output,model,effort)
			VALUES($1,1,'random',$2,$3,$4,$5,$6,$7,$8,TRUE,$9,$10,$11,$12)`,
			report.ID, q.Version, pq.Array(q.Numbers[:]), q.Prompt, q.Expected, q.Circles, q.Stars, q.Status, q.Answer, q.Output, q.Model, q.Effort)
		site := candy.MonitorSettings{Enabled: true, AsOf: report.UpdatedAt}
		require.NoError(t, continuousTerminal(ctx, tx, j, site, "completed", "", report))
	}
	return j.ID
}

func TestCandyMonitorReadContinuousEvidence(t *testing.T) {
	owner := candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "none", 0)
	runID := monitorReadStreak(t, tx, j, 5)
	readRun := func(t *testing.T) *candy.MonitorRun {
		t.Helper()
		return readMonitorAs[candy.MonitorRun](t, tx, j.AdminID, candy.MonitorCommand{Op: "run", ID: runID})
	}
	// Enrolling a new member changes the group generation, not this account.
	readMonitorExec(t, tx, "INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,8)", owner.AccountID, m.GroupID)
	p := readMonitorAs[candy.MonitorPolicy](t, tx, j.AdminID, candy.MonitorCommand{Op: "policy", ID: j.PolicyID})
	require.Nil(t, p.ExpiresAt)
	require.Len(t, p.Targets, 1)
	require.Equal(t, 5, p.Targets[0].Streak)
	row := readMonitorAccount(t, tx, j)
	require.Equal(t, "enabled", row.PolicyState)
	require.Equal(t, 5, row.Streak)
	require.Equal(t, candy.DecisionNone, row.Decision)
	require.NotNil(t, row.NextDue)
	require.NotNil(t, row.LastValid)
	require.NotNil(t, row.LastValid.ExpiresAt)
	require.True(t, row.LastValid.ExpiresAt.Equal(row.LastValid.At.Add(120*time.Second)))
	require.Equal(t, 5, readRun(t).Streak)
	for name, statement := range map[string]string{
		"new cycle":         `UPDATE candy_monitor_targets SET sequence=sequence+1 WHERE policy_id=$1`,
		"expired":           `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{expires_at}',to_jsonb(NOW())) WHERE policy_id=$1`,
		"previous account":  `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{account_id}','0') WHERE policy_id=$1`,
		"replaced run":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{run_ids,4}','0') WHERE policy_id=$1`,
		"technical failure": `UPDATE candy_evaluation_rounds SET status='failed',answer=NULL WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE policy_id=$1 ORDER BY id DESC LIMIT 1)`,
		"revoked":           `UPDATE candy_monitor_policies SET grant_epoch=grant_epoch+1 WHERE id=$1`,
		"manual override":   `UPDATE candy_monitor_targets SET manual_override=TRUE WHERE policy_id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			readMonitorExec(t, tx, "SAVEPOINT read_stale")
			defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT read_stale")
			readMonitorExec(t, tx, statement, j.PolicyID)
			got := readMonitorAccount(t, tx, j)
			require.Zero(t, got.Streak)
			require.Equal(t, candy.DecisionNone, got.Decision)
			if name == "manual override" {
				require.Equal(t, "manual_override", got.Reason)
				require.Nil(t, got.NextDue)
			}
			if name == "revoked" {
				require.Equal(t, "paused", got.PolicyState)
				require.Nil(t, got.NextDue)
			}
			require.Zero(t, readRun(t).Streak)
		})
	}
	readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET state='paused',version=version+1,
		config=config||'{"failure_threshold":2,"interval_seconds":60}'::jsonb WHERE id=$1`, j.PolicyID)
	row = readMonitorAccount(t, tx, j)
	require.Equal(t, "paused", row.PolicyState)
	require.Nil(t, row.NextDue)
	require.Zero(t, row.Streak)
	require.NotNil(t, row.LastAttempt)
	require.Equal(t, runID, row.LastAttempt.RunID)
	run := readRun(t)
	require.Zero(t, run.Streak)
	require.Equal(t, 5, run.RecordedStreak)
	require.Equal(t, 5, run.FailureThreshold)
	require.Equal(t, 120, run.IntervalSeconds)
}

func TestCandyMonitorReadContinuousSuggestionProof(t *testing.T) {
	owner := candyFixture(t)
	tx, member, _, _ := candyMembershipFixture(t)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, member, "pause", 0)
	runID := monitorReadStreak(t, tx, j, j.Config.FailureThreshold)
	check := func(t *testing.T, want string, count int) {
		t.Helper()
		item := readMonitorAccount(t, tx, j)
		require.Equal(t, want, item.Decision)
		require.Equal(t, count, item.Streak)
		p := readMonitorAs[candy.MonitorPolicy](t, tx, j.AdminID, candy.MonitorCommand{Op: "policy", ID: j.PolicyID})
		require.Len(t, p.Targets, 1)
		require.Equal(t, want, p.Targets[0].Decision)
		require.Equal(t, count, p.Targets[0].Streak)
		run := readMonitorAs[candy.MonitorRun](t, tx, j.AdminID, candy.MonitorCommand{Op: "run", ID: runID})
		require.Equal(t, want, run.Decision)
		require.Equal(t, count, run.Streak)
		require.Equal(t, candy.DecisionSuggestRemoval, run.RecordedDecision)
		require.Equal(t, j.Config.FailureThreshold, run.RecordedStreak)
	}
	check(t, candy.DecisionSuggestRemoval, j.Config.FailureThreshold)
	for name, statement := range map[string]string{
		"missing digest":       `UPDATE candy_monitor_targets SET evidence=evidence-'config_hash' WHERE policy_id=$1`,
		"wrong digest":         `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{config_hash}',to_jsonb(repeat('0',64))) WHERE policy_id=$1`,
		"missing tables":       `UPDATE candy_monitor_targets SET evidence=evidence-'tables' WHERE policy_id=$1`,
		"duplicate table":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{tables,0}',evidence->'tables'->1) WHERE policy_id=$1`,
		"malformed table":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{tables,3}','"short"') WHERE policy_id=$1`,
		"missing model":        `UPDATE candy_monitor_targets SET evidence=evidence-'observed_model' WHERE policy_id=$1`,
		"different model":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{observed_model}','"other"') WHERE policy_id=$1`,
		"changed last model":   `UPDATE candy_evaluation_rounds SET model='other' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE policy_id=$1 ORDER BY id DESC LIMIT 1)`,
		"extended expiry":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{expires_at}',to_jsonb(NOW()+interval '3 minutes')) WHERE policy_id=$1`,
		"wrong last run":       `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{run_ids,4}',to_jsonb((evidence->'run_ids'->>4)::bigint+1)) WHERE policy_id=$1`,
		"non-numeric first id": `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{run_ids,0}','"bad"') WHERE policy_id=$1`,
		"overflow first id":    `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{run_ids,0}','9223372036854775808') WHERE policy_id=$1`,
		"wrong first sequence": `UPDATE candy_monitor_runs SET sequence=0 WHERE policy_id=$1 AND sequence=1`,
		"failed first run":     `UPDATE candy_monitor_runs SET status='failed' WHERE policy_id=$1 AND sequence=1`,
		"foreign first run":    `UPDATE candy_monitor_runs SET admin_id=admin_id+1 WHERE policy_id=$1 AND sequence=1`,
		"other first action":   `UPDATE candy_monitor_runs SET action_id=123 WHERE policy_id=$1 AND sequence=1`,
		"off phase first run":  `UPDATE candy_monitor_runs SET scheduled_for=scheduled_for-interval '1 second' WHERE policy_id=$1 AND sequence=1`,
		"revision drift":       `UPDATE candy_monitor_revisions SET run_mode='other' WHERE policy_id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			readMonitorExec(t, tx, "SAVEPOINT invalid_suggestion")
			defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT invalid_suggestion")
			readMonitorExec(t, tx, statement, j.PolicyID)
			check(t, candy.DecisionNone, 0)
		})
	}
}

func TestCandyMonitorReadContinuousControl(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		accountOnly  bool
		count        int
	}{
		{"pause account", "pause", true, 2},
		{"pause within source", "pause", false, 3},
		{"moved from source", "move", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, owner := t.Context(), candyFixture(t)
			tx, original, keep, _ := candyMembershipFixture(t)
			var destination int64
			if tc.action == "move" {
				destination = keep
				readMonitorExec(t, tx, "DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", original.AccountID, original.GroupID)
			} else {
				readMonitorExec(t, tx, "UPDATE accounts SET schedulable=FALSE WHERE id=$1", original.AccountID)
			}
			member, err := lockCandyMembership(ctx, tx, original.AccountID, original.GroupID)
			require.NoError(t, err)
			if tc.accountOnly {
				member.GroupID, member.GroupGeneration = 0, 0
			}
			j := monitorReadContinuousFixture(t, tx, owner.AdminID, member, tc.action, destination)
			decision := candy.DecisionNone
			if tc.count == candy.ContinuousRestoreThreshold {
				decision = candy.DecisionSuggestRestore
			}
			require.NoError(t, tx.QueryRowContext(ctx, `
				INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
					state,sync,original_priority,original_created_at,removed_at,retest_until,auto_restore_until,decision,streak,
					evidence_run_ids,retained_group_ids,control_kind,target_group_id)
				VALUES($1,'owner policy',$2,$3,$4,$5,$6,'removed','synced',$7,$8,NOW()-interval '1 day',
					'9999-12-31 00:00:00Z','9999-12-31 00:00:00Z',$9,$10,'{}',$11,$12,$13)
				RETURNING id`, j.PolicyID, owner.AdminID, member.AccountID, member.GroupID, member.AccountGeneration,
				member.GroupGeneration, original.Priority, original.CreatedAt, decision, tc.count, pq.Array(member.GroupIDs),
				tc.action, destination).Scan(&j.ActionID))
			runID := monitorReadStreak(t, tx, j, tc.count)
			control := func() *candy.MonitorAction {
				return readMonitorAs[candy.MonitorAction](t, tx, owner.AdminID, candy.MonitorCommand{Op: "action", ID: j.ActionID})
			}
			got := control()
			require.Equal(t, tc.action, got.ControlKind)
			require.Equal(t, destination, got.TargetGroupID)
			require.Equal(t, "pending", got.Projection)
			if tc.accountOnly {
				checkMonitorActionProjection(t, tx, j)
			}
			require.Equal(t, tc.count, got.Streak)
			require.False(t, got.CanRestore)
			require.Nil(t, got.RetestUntil)
			require.Nil(t, got.AutoRestoreUntil)
			row := readMonitorAccount(t, tx, j)
			require.Equal(t, tc.action, row.ControlKind)
			require.Equal(t, destination, row.TargetGroupID)
			require.Equal(t, "removed", row.Membership)
			require.NotNil(t, row.NextDue)
			require.Equal(t, tc.count, row.Streak)
			require.Equal(t, decision, row.Decision)
			run := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, candy.MonitorCommand{Op: "run", ID: runID})
			require.Equal(t, tc.count, run.Streak)
			require.Equal(t, decision, run.Decision)
			// In the full restoration chain a fixed-period back-calculation
			// would put the first score one interval after this action.
			if tc.count == candy.ContinuousRestoreThreshold {
				var spanSeconds int
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM max(scheduled_for)-min(scheduled_for))::int
					FROM candy_monitor_runs WHERE action_id=$1`, j.ActionID).Scan(&spanSeconds))
				require.Equal(t, tc.count*j.Config.IntervalSeconds, spanSeconds)
			}
			readMonitorExec(t, tx, "SAVEPOINT late_control")
			readMonitorExec(t, tx, `UPDATE candy_monitor_actions SET removed_at=(
				SELECT min(scheduled_for) FROM candy_monitor_runs WHERE action_id=$1) WHERE id=$1`, j.ActionID)
			require.Zero(t, control().Streak)
			require.Equal(t, candy.DecisionNone, control().Decision)
			require.Zero(t, readMonitorAccount(t, tx, j).Streak)
			stale := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, candy.MonitorCommand{Op: "run", ID: runID})
			require.Zero(t, stale.Streak)
			require.Equal(t, decision, stale.RecordedDecision)
			readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT late_control")
			readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET sync='pending' WHERE id=$1", j.ActionID)
			require.Nil(t, readMonitorAccount(t, tx, j).NextDue)
			require.Zero(t, control().Streak)
			readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET sync='synced' WHERE id=$1", j.ActionID)
			readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET manual_override=TRUE WHERE policy_id=$1", j.PolicyID)
			row = readMonitorAccount(t, tx, j)
			require.Equal(t, "manual_override", row.Reason)
			require.Nil(t, row.NextDue)
			require.Zero(t, row.Streak)
			require.Zero(t, control().Streak)
		})
	}
}

func checkMonitorActionProjection(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob) {
	t.Helper()
	readMonitorExec(t, tx, "SAVEPOINT cache_projection")
	defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT cache_projection")
	var legacy int64
	require.NoError(t, tx.QueryRowContext(t.Context(), `
		INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
			state,sync,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
		VALUES($1,'legacy',$2,$3,0,0,0,'taken_over','synced',0,NOW(),'{}','{}') RETURNING id`,
		j.PolicyID, j.AdminID, j.AccountID).Scan(&legacy))
	check := func(want, sync string) {
		t.Helper()
		item := readMonitorAs[candy.MonitorAction](t, tx, j.AdminID, candy.MonitorCommand{Op: "action", ID: j.ActionID})
		require.Equal(t, want, item.Projection)
		require.Equal(t, sync, item.Sync)
		q := &candySummaryQueryCounter{sqlQueryer: tx}
		page := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, q, j.AdminID, candy.MonitorCommand{
			Op: "actions", Page: 1, PageSize: 10, AccountID: j.AccountID, PolicyID: j.PolicyID,
		})
		require.Equal(t, 3, q.calls)
		require.Len(t, page.Items, 2)
		require.Equal(t, legacy, page.Items[0].ID)
		require.Empty(t, page.Items[0].Projection)
		require.Equal(t, j.ActionID, page.Items[1].ID)
		require.Equal(t, want, page.Items[1].Projection)
		require.Equal(t, sync, page.Items[1].Sync)
	}
	// The trigger creates a pending repair; the guard is already active.
	check("pending", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET started_at=NOW()-interval '30 seconds' WHERE account_id=$1", j.AccountID)
	check("pending", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET started_at=NOW()-interval '31 seconds' WHERE account_id=$1", j.AccountID)
	check("timeout", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET confirmed_at=NOW() WHERE account_id=$1", j.AccountID)
	check("confirmed", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET sync='pending' WHERE id=$1", j.ActionID)
	check("confirmed", "pending")
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET action_id=$2 WHERE account_id=$1", j.AccountID, legacy)
	check("superseded", "pending")
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET action_id=$2,account_id=$1+1000000000000 WHERE account_id=$1", j.AccountID, j.ActionID)
	check("superseded", "pending")
}
