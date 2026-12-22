//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func monitorReadFixture(t *testing.T, tx *sql.Tx, admin int64, m candyMembership) service.CandyMonitorJob {
	t.Helper()
	cfg := candy.MonitorConfig{Name: "owner policy", AccountIDs: []int64{m.AccountID}, GroupID: m.GroupID,
		Model: "gpt-5.4", Effort: "high", Mode: "random", Rounds: 2, IntervalMinutes: 360,
		WindowMinutes: 10, Timezone: "UTC", EndHour: 24, DailyBudget: 8, DurationDays: 7, AcceptUnknownCost: true}
	job := service.CandyMonitorJob{AdminID: admin, Version: 1, AccountID: m.AccountID, GroupID: m.GroupID, Config: cfg,
		UpstreamModel: cfg.Model, RunMode: "standard", Origin: candy.EvidenceScheduled}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(t.Context(), `
		INSERT INTO candy_monitor_policies(admin_id,group_id,name,state,config,run_mode,expires_at)
		VALUES($1,$2,$3,'enabled',$4,'standard',NOW()+interval '2 days') RETURNING id`,
		admin, m.GroupID, cfg.Name, raw).Scan(&job.PolicyID))
	_, err = tx.ExecContext(t.Context(), `
		INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
		VALUES($1,$2,$3,$4,$5,NOW()+interval '5 hours')`, job.PolicyID, m.AccountID, m.AccountGeneration, m.GroupGeneration, cfg.Model)
	require.NoError(t, err)
	_, err = tx.ExecContext(t.Context(), "UPDATE candy_monitor_settings SET enabled=TRUE")
	require.NoError(t, err)
	return job
}

func readMonitorAs[T any](t *testing.T, db sqlQueryer, admin int64, cmd candy.MonitorCommand) *T {
	t.Helper()
	value, err := readMonitor(t.Context(), db, admin, cmd)
	require.NoError(t, err)
	got, ok := value.(*T)
	require.True(t, ok, "unexpected read type %T", value)
	// Only an explicitly requested run may contain the ordered private
	// report. Its summary must meet exactly the same rules as the list.
	var projection any = got
	if run, ok := projection.(*candy.MonitorRun); ok && cmd.Op == "run" {
		copy := *run
		copy.Report = nil
		projection = copy
	}
	data, err := json.Marshal(projection)
	require.NoError(t, err)
	for _, token := range []string{"private marker", "prompt", "output", "answer", "admin_id", "config_hash", "tables", "monitor_run_id"} {
		require.NotContains(t, string(data), token)
	}
	return got
}

func TestCandyMonitorReadBatchAndOwner(t *testing.T) {
	ctx, owner, other := t.Context(), candyFixture(t), candyFixture(t)
	tx, m, keep, empty := candyMembershipFixture(t)
	job := monitorReadFixture(t, tx, owner.AdminID, m)
	foreign := monitorReadFixture(t, tx, other.AdminID, m)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_reports (id,account_id,admin_id,model,upstream_model,effort,mode,planned,status)
		VALUES ($1,$2,$3,'gpt-5.4','gpt-5.4','medium','fixed',1,'completed')`, owner.ID, m.AccountID, owner.AdminID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output)
		VALUES($1,1,'fixed','candy-v1','{7,9,8,7,6,4}','private marker',21,9,12,'correct',TRUE,'21','private marker')`, owner.ID)
	require.NoError(t, err)
	ids := []int64{empty, m.AccountID, m.AccountID}
	for len(ids) < 100 {
		ids = append(ids, int64(1<<50)+int64(len(ids)))
	}
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	cmd := candy.MonitorCommand{Op: "summaries", AccountIDs: ids}
	summary := readMonitorAs[candy.MonitorSummaries](t, q, owner.AdminID, cmd)
	require.Equal(t, 3, q.calls, "one authorization/clock, one manual and one automatic page")
	require.True(t, summary.Enabled)
	require.Len(t, summary.Items, 2)
	require.Equal(t, empty, summary.Items[0].AccountID)
	require.Zero(t, summary.Items[0].PolicyCount)
	item := summary.Items[1]
	require.Equal(t, job.PolicyID, item.PolicyID)
	require.Equal(t, 1, item.PolicyCount)
	require.Nil(t, item.LastAttempt)
	require.Nil(t, item.LastValid)
	require.Equal(t, owner.ID, item.ManualAttempt.ReportID)
	require.Equal(t, 1, item.ManualValid.Correct)
	require.Equal(t, 1, item.ManualValid.Scored)
	require.NotNil(t, item.NextDue)
	require.Equal(t, "unchanged", item.Membership)
	require.Empty(t, item.Sync)
	hidden := readMonitorAs[candy.MonitorSummaries](t, tx, other.AdminID, cmd)
	require.Equal(t, foreign.PolicyID, hidden.Items[1].PolicyID)
	require.Nil(t, hidden.Items[1].ManualAttempt)
	_, err = readMonitor(ctx, tx, other.AdminID, candy.MonitorCommand{Op: "policy", ID: job.PolicyID})
	require.ErrorIs(t, err, candy.ErrNotFound)
	page := candy.MonitorCommand{Op: "policies", Page: 1, PageSize: 1, AccountID: m.AccountID, GroupID: m.GroupID, Status: "enabled"}
	policies := readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, tx, owner.AdminID, page)
	require.Equal(t, 1, policies.Total)
	require.Len(t, policies.Items, 1)
	require.Equal(t, job.Config, policies.Items[0].Config)
	require.Equal(t, []int64{keep}, policies.Items[0].Targets[0].RemainingGroupIDs)
	page.Page = 2
	next := readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, tx, owner.AdminID, page)
	require.Equal(t, 1, next.Total)
	require.Equal(t, []candy.MonitorPolicy{}, next.Items)
	_, err = tx.ExecContext(ctx, "UPDATE candy_monitor_policies SET expires_at=NOW() WHERE id=$1", job.PolicyID)
	require.NoError(t, err)
	page.Page, page.Status = 1, "expired"
	expired := readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, tx, owner.AdminID, page)
	require.Equal(t, "expired", expired.Items[0].State)
	require.Nil(t, expired.Items[0].Targets[0].NextDue)
	_, err = tx.ExecContext(ctx, "UPDATE users SET status='disabled' WHERE id=$1", owner.AdminID)
	require.NoError(t, err)
	_, err = readMonitor(ctx, tx, owner.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
}

func TestCandyMonitorReadRunsAndProgress(t *testing.T) {
	ctx, owner, other := t.Context(), candyFixture(t), candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	var run int64
	require.NoError(t, tx.QueryRowContext(ctx, `
		INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,scheduled_for,
		   window_end,latest_start,retry_at,status,report_id,token,lease_until,started_at)
		VALUES($1,$2,'owner policy',1,$3,$4,1,'scheduled',NOW(),NOW()+interval '10 minutes',NOW()+interval '5 minutes',NOW(),
		   'running',$5,$6,NOW()+interval '2 minutes',NOW()) RETURNING id`, owner.AdminID, j.PolicyID, m.AccountID, m.GroupID, owner.ID, uuid.NewString()).Scan(&run))
	_, err := tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_reports(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,$2,$3,$4,'gpt-5.4','gpt-5.4','high','random',2,'running',NOW()+interval '2 minutes')`, owner.ID, m.AccountID, owner.AdminID, run)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,dispatch_uncertain)
		VALUES($1,1,'random','candy-v1','{3,3,3,3,3,3}','private marker',11,4,7,'running',true)`, owner.ID)
	require.NoError(t, err)
	cmd := candy.MonitorCommand{Op: "run", ID: run}
	page := candy.MonitorCommand{Op: "runs", Page: 1, PageSize: 10, AccountID: m.AccountID, GroupID: m.GroupID, PolicyID: j.PolicyID, Status: "running"}
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	rows := readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, q, owner.AdminID, page)
	require.Equal(t, 3, q.calls, "a list performs authorization, count and one summary query only")
	require.Equal(t, 1, rows.Total)
	require.Nil(t, rows.Items[0].Report)
	require.Equal(t, 1, rows.Items[0].Result.DispatchUncertain)
	require.Zero(t, rows.Items[0].Result.Calls)
	require.Equal(t, owner.ID, rows.Items[0].Result.ReportID)
	require.Equal(t, run, rows.Items[0].Result.RunID)
	detail := readMonitorAs[candy.MonitorRun](t, q, owner.AdminID, cmd)
	require.Equal(t, 6, q.calls, "one owner-scoped detail lookup and its report on the same queryer")
	require.Equal(t, rows.Items[0].Result, detail.Result)
	require.NotNil(t, detail.Report)
	require.Equal(t, candy.Key{ID: owner.ID, AccountID: m.AccountID, AdminID: owner.AdminID}, detail.Report.Key())
	require.Equal(t, 1, detail.Report.Stats.DispatchUncertain)
	require.Len(t, detail.Report.Rounds, 1)
	require.Equal(t, "private marker", detail.Report.Rounds[0].Prompt)
	_, err = readMonitor(ctx, tx, other.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Zero(t, readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, tx, other.AdminID, page).Total)
	summary := func() candy.MonitorSummary {
		return readMonitorAs[candy.MonitorSummaries](t, tx, owner.AdminID, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{m.AccountID}}).Items[0]
	}
	progress := summary()
	require.Nil(t, progress.ManualAttempt)
	require.Nil(t, progress.LastValid)
	require.Equal(t, rows.Items[0].Result, progress.LastAttempt)
	// Neither an untrusted cached report link nor another owner's UUID
	// can make a report visible in the list or the detail projection.
	_, err = tx.ExecContext(ctx, `
		UPDATE candy_monitor_runs SET status='failed',token=NULL,lease_until=NULL,finished_at=NOW(),
		result=jsonb_build_object('status','failed','at',NOW(),'run_id',99,'report_id',$2::text,'output','private marker')
		WHERE id=$1`, run, other.ID)
	require.NoError(t, err)
	result := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, cmd)
	require.Equal(t, run, result.Result.RunID)
	require.Equal(t, owner.ID, result.Result.ReportID)
	require.NotNil(t, result.Report)
	require.Equal(t, owner.ID, result.Report.ID)
	for _, tc := range []struct {
		name, query string
		arg         any
	}{
		{"other owner", "UPDATE candy_evaluation_reports SET admin_id=$1 WHERE id=$2", other.AdminID},
		{"other account", "UPDATE candy_evaluation_reports SET account_id=$1 WHERE id=$2", other.AccountID},
		{"other run", "UPDATE candy_evaluation_reports SET monitor_run_id=$1 WHERE id=$2", run + 1<<40},
		{"manual", "UPDATE candy_evaluation_reports SET monitor_run_id=$1 WHERE id=$2", nil},
		{"wrong report", "UPDATE candy_monitor_runs SET report_id=$1 WHERE report_id=$2", other.ID},
		{"expired even with lease", "UPDATE candy_evaluation_reports SET created_at=NOW()-$1::interval WHERE id=$2", "91 days"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tx.ExecContext(ctx, "SAVEPOINT hidden_body")
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, tc.query, tc.arg, owner.ID)
			require.NoError(t, err)
			q := &candySummaryQueryCounter{sqlQueryer: tx}
			hidden := readMonitorAs[candy.MonitorRun](t, q, owner.AdminID, cmd)
			require.Nil(t, hidden.Report)
			require.Empty(t, hidden.Result.ReportID)
			require.Equal(t, 2, q.calls, "never load a mismatched or expired body")
			_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT hidden_body")
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT hidden_body")
			require.NoError(t, err)
		})
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM candy_evaluation_rounds WHERE report_id=$1", owner.ID)
	require.NoError(t, err)
	empty := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, cmd)
	require.NotNil(t, empty.Report)
	require.Equal(t, []candy.Round{}, empty.Report.Rounds)
	_, err = tx.ExecContext(ctx, "UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE id=$1", run)
	require.NoError(t, err)
	_, err = readMonitor(ctx, tx, owner.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
}

func TestCandyMonitorRunRecommendationFreshness(t *testing.T) {
	f := newCandyActionFixture(t)
	f.exec("UPDATE candy_monitor_settings SET enabled=TRUE,allow_removal=TRUE")
	job := f.evidence(time.Hour)
	detail := candy.MonitorCommand{Op: "run", ID: job.ID}
	page := candy.MonitorCommand{Op: "runs", PolicyID: job.PolicyID, Page: 1, PageSize: 100, Status: "completed"}
	check := func(t *testing.T, decision string, streak int) {
		t.Helper()
		q := &candySummaryQueryCounter{sqlQueryer: f.tx}
		got := readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, q, f.owner, page)
		require.Equal(t, 3, q.calls, "authorization, count and one summary query including current recommendations")
		require.Len(t, got.Items, 3)
		one := readMonitorAs[candy.MonitorRun](t, f.tx, f.owner, detail)
		for _, run := range []candy.MonitorRun{got.Items[0], *one} {
			require.Equal(t, job.ID, run.ID)
			require.Equal(t, candy.DecisionSuggestRemoval, run.RecordedDecision)
			require.Equal(t, 3, run.RecordedStreak)
			require.Equal(t, decision, run.Decision)
			require.Equal(t, streak, run.Streak)
		}
		policy := readMonitorAs[candy.MonitorPolicy](t, f.tx, f.owner, candy.MonitorCommand{Op: "policy", ID: f.policy})
		require.Len(t, policy.Targets, 1)
		require.Equal(t, decision, policy.Targets[0].Decision)
		require.Equal(t, streak, policy.Targets[0].Streak)
		q.calls = 0
		summary := readMonitorAs[candy.MonitorSummaries](t, q, f.owner, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{job.AccountID}})
		require.Equal(t, 3, q.calls)
		require.Len(t, summary.Items, 1)
		require.Equal(t, decision, summary.Items[0].Decision)
		require.Equal(t, streak, summary.Items[0].Streak)
		for i, old := range got.Items[1:] {
			require.Equal(t, 2-i, old.RecordedStreak)
			require.Zero(t, old.Streak, "an earlier run cannot inherit the current streak")
			require.Equal(t, candy.DecisionNone, old.Decision)
		}
	}
	t.Run("latest observation", func(t *testing.T) { check(t, candy.DecisionSuggestRemoval, 3) })
	t.Run("observation without removal approval", func(t *testing.T) {
		f.exec("SAVEPOINT observe")
		defer f.exec("ROLLBACK TO SAVEPOINT observe")
		f.exec("UPDATE candy_monitor_policies SET removal_until=NULL WHERE id=$1", job.PolicyID)
		check(t, candy.DecisionSuggestRemoval, 3)
	})
	t.Run("current partial streak", func(t *testing.T) {
		f.exec("SAVEPOINT partial")
		defer f.exec("ROLLBACK TO SAVEPOINT partial")
		e := f.scope().evidence
		e.Chain = e.Chain[1:]
		e.Streak, e.Decision, e.Reason, e.ActionUntil = 2, candy.DecisionNone, "collecting", time.Time{}
		proof, err := json.Marshal(e)
		require.NoError(t, err)
		f.exec("UPDATE candy_monitor_targets SET evidence=$1,decision='none',streak=2,reason='collecting' WHERE policy_id=$2", proof, job.PolicyID)
		f.exec("UPDATE candy_monitor_runs SET decision='none',streak=2,reason='collecting' WHERE id=$1", job.ID)
		run := readMonitorAs[candy.MonitorRun](t, f.tx, f.owner, detail)
		require.Equal(t, 2, run.RecordedStreak)
		require.Equal(t, 2, run.Streak)
		require.Equal(t, candy.DecisionNone, run.Decision)
		policy := readMonitorAs[candy.MonitorPolicy](t, f.tx, f.owner, candy.MonitorCommand{Op: "policy", ID: job.PolicyID})
		require.Equal(t, 2, policy.Targets[0].Streak)
		summary := readMonitorAs[candy.MonitorSummaries](t, f.tx, f.owner, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{job.AccountID}})
		require.Equal(t, 2, summary.Items[0].Streak)
		require.Equal(t, "collecting", summary.Items[0].Reason)
		// A valid latest score cannot revive a malformed earlier cycle in
		// the same two-period streak. Only the historical count survives.
		f.exec("UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{chain,0,incorrect}','1') WHERE policy_id=$1", job.PolicyID)
		run = readMonitorAs[candy.MonitorRun](t, f.tx, f.owner, detail)
		require.Equal(t, 2, run.RecordedStreak)
		require.Zero(t, run.Streak)
		policy = readMonitorAs[candy.MonitorPolicy](t, f.tx, f.owner, candy.MonitorCommand{Op: "policy", ID: job.PolicyID})
		require.Zero(t, policy.Targets[0].Streak)
		summary = readMonitorAs[candy.MonitorSummaries](t, f.tx, f.owner, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{job.AccountID}})
		require.Zero(t, summary.Items[0].Streak)
		require.Equal(t, "invalidated", summary.Items[0].Reason)
		require.NotNil(t, summary.Items[0].LastValid)
	})
	for name, query := range map[string]string{
		"expired score":            "UPDATE candy_monitor_targets SET last_valid=jsonb_set(last_valid,'{expires_at}',to_jsonb(NOW())) WHERE policy_id=$1",
		"expired policy":           "UPDATE candy_monitor_policies SET expires_at=NOW() WHERE id=$1",
		"expired removal approval": "UPDATE candy_monitor_policies SET removal_until=NOW() WHERE id=$1",
		"digest mismatch":          "UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{scope,config_hash}','\"old\"') WHERE policy_id=$1",
		"membership generation":    "UPDATE accounts SET priority=priority+1 WHERE id=(SELECT account_id FROM candy_monitor_targets WHERE policy_id=$1)",
		"changed evidence":         "UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{chain,0,incorrect}','1') WHERE policy_id=$1",
		"running successor":        "UPDATE candy_monitor_targets SET sequence=sequence+1 WHERE policy_id=$1",
		"new attempt":              "UPDATE candy_monitor_targets SET last_attempt=NULL WHERE policy_id=$1",
		"same version skip":        "UPDATE candy_monitor_targets SET sequence=4,last_sequence=4,decision='none',streak=0,evidence=NULL,reason='account_busy' WHERE policy_id=$1",
		"revoked":                  "UPDATE candy_monitor_policies SET grant_epoch=grant_epoch+1 WHERE id=$1",
	} {
		t.Run(name, func(t *testing.T) {
			f.exec("SAVEPOINT stale_run")
			defer func() {
				f.exec("ROLLBACK TO SAVEPOINT stale_run")
				f.exec("RELEASE SAVEPOINT stale_run")
			}()
			f.exec(query, job.PolicyID)
			check(t, candy.DecisionNone, 0)
			if name == "expired removal approval" {
				policy := readMonitorAs[candy.MonitorPolicy](t, f.tx, f.owner, candy.MonitorCommand{Op: "policy", ID: job.PolicyID})
				require.Equal(t, "enabled", policy.State)
				require.True(t, policy.Targets[0].Eligible)
				require.Nil(t, policy.Targets[0].NextDue, "claims stop before policy maintenance updates the row")
				require.NotNil(t, policy.Targets[0].LastValid)
			}
		})
	}
}

func TestCandyMonitorReadNextDueBeforeRemovalDeadline(t *testing.T) {
	f := newCandyActionFixture(t)
	f.exec("UPDATE candy_monitor_settings SET enabled=TRUE,allow_removal=TRUE")
	f.exec("UPDATE candy_monitor_targets SET next_due=NOW()+interval '6 hours' WHERE policy_id=$1", f.policy)
	for _, tc := range []struct {
		name     string
		deadline string
		visible  bool
	}{
		{"observation only", "NULL", true},
		{"within approval", "NOW()+interval '7 hours'", true},
		{"expires before next check", "NOW()+interval '5 hours'", false},
		{"expires exactly at next check", "NOW()+interval '6 hours'", false},
		{"just expired", "NOW()", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec("UPDATE candy_monitor_policies SET removal_until="+tc.deadline+" WHERE id=$1", f.policy)
			policy := readMonitorAs[candy.MonitorPolicy](t, f.tx, f.owner, candy.MonitorCommand{Op: "policy", ID: f.policy})
			summary := readMonitorAs[candy.MonitorSummaries](t, f.tx, f.owner, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{f.initial.AccountID}})
			require.Len(t, policy.Targets, 1)
			require.Len(t, summary.Items, 1)
			require.Equal(t, "enabled", policy.State)
			require.True(t, policy.Targets[0].Eligible)
			require.Equal(t, tc.visible, policy.Targets[0].NextDue != nil)
			require.Equal(t, policy.Targets[0].NextDue, summary.Items[0].NextDue)
		})
	}
}

func TestCandyMonitorReadBoundaries(t *testing.T) {
	owner := candyFixture(t)
	ctx, repo := t.Context(), &candyMonitorRepository{db: integrationDB}
	cmd := candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{owner.AccountID}}
	got, err := repo.Read(ctx, owner.AdminID, cmd)
	require.NoError(t, err)
	require.Equal(t, owner.AccountID, got.(*candy.MonitorSummaries).Items[0].AccountID)
	_, err = repo.Read(candy.WithMonitorRun(ctx, 1), owner.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = repo.Read(ctx, 0, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	for _, bad := range []candy.MonitorCommand{
		{Op: "summaries"}, {Op: "summaries", AccountIDs: []int64{-1}}, {Op: "summaries", AccountIDs: make([]int64, 101)},
		{Op: "unknown"}, {Op: "run"}, {Op: "action"}, {Op: "policy", ID: -1},
		{Op: "actions", Page: 1, PageSize: 101}, {Op: "runs", Page: math.MaxInt, PageSize: 2}, {Op: "policies", PageSize: 5},
	} {
		_, err = repo.Read(ctx, owner.AdminID, bad)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
}

func monitorReadRetest(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob, removed candyMembership, now time.Time) candy.Evidence {
	t.Helper()
	ctx := t.Context()
	hash := monitorConfigHash(j, removed.AccountGeneration, removed.GroupGeneration)
	var evidence candy.Evidence
	var ids []int64
	for i := int64(1); i <= 3; i++ {
		slot := now.Add(-time.Hour - time.Duration(3-i)*6*time.Hour)
		finish := slot.Add(2 * time.Minute)
		report := &candy.Report{
			ID: uuid.NewString(), AccountID: j.AccountID, AdminID: j.AdminID, Model: j.Config.Model, UpstreamModel: j.UpstreamModel,
			Effort: j.Config.Effort, Mode: "random", Planned: 2, Status: "completed", CreatedAt: slot, UpdatedAt: finish,
		}
		var runID int64
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,action_id,sequence,origin,
				scheduled_for,window_end,latest_start,retry_at,status,report_id,finished_at)
			VALUES($1,$2,'owner policy',$10,$3,$4,$5,$6,'retest',$7,$7::timestamptz+interval '10 minutes',$7,$7,'completed',$8,$9)
			RETURNING id`, j.AdminID, j.PolicyID, j.AccountID, j.GroupID, j.ActionID, i, slot, report.ID, finish, j.Version).Scan(&runID))
		ids = append(ids, runID)
		_, err := tx.ExecContext(ctx, `
			INSERT INTO candy_evaluation_reports(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$5,'high','random',2,'completed',$6,$7)`, report.ID, j.AccountID, j.AdminID, runID, j.Config.Model, slot, finish)
		require.NoError(t, err)
		for k := range 2 {
			table := candy.Numbers{3 + int(i), 3, 3, 3, 3, 3 + k}
			text := strconv.Itoa(11 + k)
			round := candy.Round{Number: k + 1, Kind: "random", Version: candy.Version, Prompt: candy.Prompt(table), Numbers: table,
				Status: "correct", Called: true, Expected: 11 + k, Circles: 4, Stars: 7 + k, Answer: &text, Output: "private marker\nFINAL_ANSWER: " + text,
				Model: j.UpstreamModel, Effort: j.Config.Effort}
			report.Rounds = append(report.Rounds, round)
			_, err = tx.ExecContext(ctx, `
				INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output,model,effort)
				VALUES($1,$2,'random',$3,$4,$5,$6,4,$7,'correct',TRUE,$8,$9,$10,'high')`,
				report.ID, k+1, candy.Version, pq.Array(table[:]), round.Prompt, 11+k, 7+k, text, round.Output, round.Model)
			require.NoError(t, err)
		}
		report.Summarize()
		evidence = candy.EvaluateEvidence(evidence, candy.EvidenceInput{
			AccountID: j.AccountID, GroupID: j.GroupID, PolicyID: j.PolicyID, Revision: j.Version, Sequence: i, RunID: runID,
			Origin: candy.EvidenceRetest, ActionID: strconv.FormatInt(j.ActionID, 10), ConfigHash: hash, Model: j.Config.Model,
			UpstreamModel: j.UpstreamModel, Effort: j.Config.Effort, ScheduledFor: slot, WindowEnd: slot.Add(10 * time.Minute),
			FinishedAt: finish, Interval: 6 * time.Hour, Report: report,
		}, finish)
		result := monitorResult(report)
		result.RunID = runID
		until := slot.Add(6 * time.Hour)
		result.ExpiresAt = &until
		raw, err := json.Marshal(result)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "UPDATE candy_monitor_runs SET result=$1,decision=$3,streak=$4 WHERE id=$2", raw, runID, evidence.Decision, evidence.Streak)
		require.NoError(t, err)
	}
	require.True(t, evidence.Fresh(now))
	require.False(t, evidence.Actionable(now), "manual review outlives the automatic action window")
	data, err := json.Marshal(evidence)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `
		UPDATE candy_monitor_targets t SET sequence=3,last_sequence=3,last_attempt=r.result,last_valid=r.result,
		evidence=$1,decision='suggest_restore',reason='threshold_met',streak=3,action_id=$2,account_generation=$3,group_generation=$4
		FROM candy_monitor_runs r WHERE r.id=$5 AND t.policy_id=r.policy_id AND t.account_id=r.account_id`,
		data, j.ActionID, removed.AccountGeneration, removed.GroupGeneration, ids[2])
	require.NoError(t, err)
	return evidence
}

func TestCandyMonitorReadActionPrivacyAndRestore(t *testing.T) {
	ctx, owner, other := t.Context(), candyFixture(t), candyFixture(t)
	tx, m, keep, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	armed, err := guardCandyMembership(ctx, tx, m, j.PolicyID)
	require.NoError(t, err)
	// A legacy action keeps the three failed scheduled runs of its opening
	// revision. Successful retests belong to the next revision, never here.
	var now time.Time
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT NOW()").Scan(&now))
	f := candyActionFixture{t: t, tx: tx, owner: j.AdminID, policy: j.PolicyID, initial: armed,
		site: candy.MonitorSettings{Enabled: true, AsOf: now.Add(-24 * time.Hour)}}
	f.exec("UPDATE candy_monitor_targets SET account_generation=$2,group_generation=$3 WHERE policy_id=$1",
		j.PolicyID, armed.AccountGeneration, armed.GroupGeneration)
	f.evidence(time.Minute)
	scope := f.scope()
	trigger := scope.runIDs()
	require.Equal(t, candy.DecisionSuggestRemoval, scope.decision)
	require.Len(t, trigger, 3)
	removed, err := changeCandyMembership(ctx, tx, armed, j.PolicyID, false)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `
		INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
		  state,sync,original_priority,original_created_at,removed_at,retest_until,auto_restore_until,decision,streak,evidence_run_ids,retained_group_ids)
		VALUES($1,'owner policy',$2,$3,$4,$5,$6,'removed','synced',$7,$8,NOW()-interval '1 day',NOW()+interval '1 day',
		   NOW()+interval '1 hour','suggest_restore',3,$10,$9)
		RETURNING id,NOW()`, j.PolicyID, owner.AdminID, m.AccountID, m.GroupID, removed.AccountGeneration, removed.GroupGeneration,
		m.Priority, m.CreatedAt, pq.Array(removed.GroupIDs), pq.Array(trigger)).Scan(&j.ActionID, &now))
	require.NoError(t, scope.advance(ctx, tx, f.site.AsOf, "enabled", j.ActionID, removed.AccountGeneration, removed.GroupGeneration))
	j.Version++
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_monitor_events(admin_id,action_id,kind,reason,detail)
		VALUES($1,$2,'removed','threshold_met','{"secret":"private marker"}'),($3,$2,'private marker','','{}')`, owner.AdminID, j.ActionID, other.AdminID)
	require.NoError(t, err)
	e := monitorReadRetest(t, tx, j, removed, now)
	// Another policy on the same account must not displace an open action.
	second := monitorReadFixture(t, tx, owner.AdminID, candyMembership{
		AccountID: m.AccountID, AccountGeneration: removed.AccountGeneration,
	})
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
			scheduled_for,window_end,latest_start,retry_at,status)
		VALUES($1,$2,'newer policy',1,$3,0,1,'scheduled',NOW(),NOW(),NOW(),NOW(),'pending')`, owner.AdminID, second.PolicyID, m.AccountID)
	require.NoError(t, err)
	cmd := candy.MonitorCommand{Op: "action", ID: j.ActionID}
	get := func() *candy.MonitorAction { return readMonitorAs[candy.MonitorAction](t, tx, owner.AdminID, cmd) }
	summary := func() candy.MonitorSummary {
		return readMonitorAs[candy.MonitorSummaries](t, tx, owner.AdminID, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{m.AccountID}}).Items[0]
	}
	row := summary()
	require.NotNil(t, row.LastValid)
	require.NotNil(t, row.LastValid.ExpiresAt)
	require.Equal(t, 2, row.PolicyCount)
	require.Equal(t, j.PolicyID, row.PolicyID)
	require.Equal(t, j.GroupID, row.GroupID)
	require.Equal(t, "removed", row.Membership)
	require.Equal(t, "synced", row.Sync)
	require.Equal(t, candy.DecisionSuggestRestore, row.Decision)
	require.Equal(t, e.LastValid.RunID, row.LastValid.RunID)
	require.True(t, row.LastValid.ExpiresAt.Equal(e.LastValid.ExpiresAt))
	require.Nil(t, row.ManualValid)
	detail := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, candy.MonitorCommand{Op: "run", ID: e.LastValid.RunID})
	require.NotNil(t, detail.Report)
	require.Len(t, detail.Report.Rounds, 2)
	require.Equal(t, 1, detail.Report.Rounds[0].Number)
	require.Equal(t, 2, detail.Report.Rounds[1].Number)
	require.Contains(t, detail.Report.Rounds[1].Output, "private marker")
	require.Equal(t, detail.Result.Correct, detail.Report.Stats.Correct)
	require.Equal(t, candy.DecisionSuggestRestore, detail.Decision)
	require.Equal(t, 3, detail.Streak)
	action := get()
	require.True(t, action.CanRestore)
	require.Nil(t, action.StreakExpiresAt)
	require.Equal(t, m.Priority, action.OriginalPriority)
	require.True(t, m.CreatedAt.Equal(action.OriginalCreatedAt))
	require.Equal(t, []int64{keep}, action.CurrentGroupIDs)
	require.Equal(t, []int64{keep}, action.RetainedGroupIDs)
	require.Len(t, action.Events, 1)
	require.Len(t, action.EvidenceRunIDs, 3)
	require.Equal(t, trigger, action.EvidenceRunIDs)
	require.Len(t, e.Chain, 3)
	for _, retest := range e.Chain {
		require.NotContains(t, action.EvidenceRunIDs, retest.RunID)
	}
	list := candy.MonitorCommand{Op: "actions", Page: 1, PageSize: 15, AccountID: m.AccountID, GroupID: m.GroupID, PolicyID: j.PolicyID}
	page := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, tx, owner.AdminID, list)
	require.Equal(t, 1, page.Total)
	require.Empty(t, page.Items[0].Events)
	require.True(t, page.Items[0].CanRestore)
	_, err = readMonitor(ctx, tx, other.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Zero(t, readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, tx, other.AdminID, list).Total)
	for name, query := range map[string]string{
		"grant epoch":           "UPDATE candy_monitor_policies SET grant_epoch=grant_epoch+1 WHERE id=(SELECT policy_id FROM candy_monitor_actions WHERE id=$1)",
		"compliance version":    "UPDATE candy_monitor_policies SET compliance_version='stale' WHERE id=(SELECT policy_id FROM candy_monitor_actions WHERE id=$1)",
		"expired result":        "UPDATE candy_monitor_targets SET last_valid=jsonb_set(last_valid,'{expires_at}',to_jsonb(NOW())) WHERE action_id=$1",
		"expired authorization": "UPDATE candy_monitor_actions SET retest_until=NOW() WHERE id=$1",
		"pending sync":          "UPDATE candy_monitor_actions SET sync='pending' WHERE id=$1",
		"wrong binding":         "UPDATE candy_monitor_actions SET original_priority=99 WHERE id=$1",
		"retained mismatch":     "UPDATE candy_monitor_actions SET retained_group_ids='{}' WHERE id=$1",
		"action decision drift": "UPDATE candy_monitor_actions SET decision='none',streak=0 WHERE id=$1",
		"changed config":        "UPDATE accounts SET priority=priority+1 WHERE id=(SELECT account_id FROM candy_monitor_actions WHERE id=$1)",
		"tampered evidence":     "UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{chain,0,correct}','0') WHERE action_id=$1",
		"mismatched report":     "UPDATE candy_evaluation_reports SET model='gpt-5.5' WHERE monitor_run_id=(SELECT (last_valid->>'run_id')::bigint FROM candy_monitor_targets WHERE action_id=$1)",
		"new cycle":             "UPDATE candy_monitor_targets SET sequence=4 WHERE action_id=$1",
		"site stopped":          "UPDATE candy_monitor_settings SET enabled=FALSE,allow_removal=FALSE,allow_auto_restore=FALSE WHERE $1::bigint>0",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tx.ExecContext(ctx, "SAVEPOINT check_read")
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, query, j.ActionID)
			require.NoError(t, err)
			current := readMonitorAs[candy.MonitorAction](t, tx, owner.AdminID, cmd)
			require.False(t, current.CanRestore)
			require.Equal(t, candy.DecisionNone, current.Decision)
			require.Zero(t, current.Streak)
			item := summary()
			require.Equal(t, j.PolicyID, item.PolicyID, "pending disposition has priority over the other policy")
			require.Equal(t, candy.DecisionNone, item.Decision)
			require.Zero(t, item.Streak)
			policy := readMonitorAs[candy.MonitorPolicy](t, tx, owner.AdminID, candy.MonitorCommand{Op: "policy", ID: j.PolicyID})
			require.Len(t, policy.Targets, 1)
			require.Equal(t, candy.DecisionNone, policy.Targets[0].Decision)
			require.Zero(t, policy.Targets[0].Streak)
			run := readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, candy.MonitorCommand{Op: "run", ID: e.LastValid.RunID})
			require.Equal(t, candy.DecisionSuggestRestore, run.RecordedDecision)
			require.Equal(t, 3, run.RecordedStreak)
			require.Equal(t, candy.DecisionNone, run.Decision)
			require.Zero(t, run.Streak)
			if name == "grant epoch" || name == "compliance version" {
				require.Equal(t, "conflict", current.State)
				require.Equal(t, "authorization_revoked", current.Reason)
				require.Equal(t, candy.DecisionNone, current.Decision)
				require.Zero(t, current.Streak)
				require.Nil(t, current.RetestUntil)
				require.Nil(t, current.AutoRestoreUntil)
				require.Equal(t, "paused", policy.State)
				require.Nil(t, policy.RemovalUntil)
				require.False(t, policy.Targets[0].Eligible)
				require.Nil(t, policy.Targets[0].NextDue)
				require.Nil(t, policy.Targets[0].LastValid)
				require.Equal(t, candy.DecisionNone, policy.Targets[0].Decision)
				require.Equal(t, "authorization_revoked", policy.Targets[0].Reason)
			}
			if name == "expired result" || name == "changed config" {
				require.Zero(t, item.Streak)
				require.Equal(t, candy.DecisionNone, item.Decision)
				if name == "expired result" {
					require.Equal(t, "expired", item.Reason)
					require.NotNil(t, item.LastValid)
					require.True(t, item.LastValid.ExpiresAt.Equal(now))
				} else {
					require.Equal(t, "config_changed", item.Reason)
					require.Nil(t, item.LastValid)
				}
			}
			_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT check_read")
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT check_read")
			require.NoError(t, err)
		})
	}
	_, err = tx.ExecContext(ctx, "UPDATE users SET role='user' WHERE id=$1", owner.AdminID)
	require.NoError(t, err)
	orphan := readMonitorAs[candy.MonitorAction](t, tx, other.AdminID, cmd)
	require.Equal(t, "conflict", orphan.State)
	require.Empty(t, orphan.PolicyName)
	require.Empty(t, orphan.EvidenceRunIDs)
	require.Empty(t, orphan.Events)
	require.Nil(t, orphan.RetestUntil)
	require.Nil(t, orphan.AutoRestoreUntil)
	require.Equal(t, candy.DecisionNone, orphan.Decision)
	require.Zero(t, orphan.Streak)
	require.False(t, orphan.CanRestore)
	list.Status = "conflict"
	require.Equal(t, 1, readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, tx, other.AdminID, list).Total)
	_, err = readMonitor(ctx, tx, other.AdminID, candy.MonitorCommand{Op: "run", ID: e.LastValid.RunID})
	require.ErrorIs(t, err, candy.ErrNotFound)
	// Restoring the administrator's role does not reactivate old grants.
	_, err = tx.ExecContext(ctx, "UPDATE users SET role='admin' WHERE id=$1", owner.AdminID)
	require.NoError(t, err)
	require.False(t, get().CanRestore)
	require.Equal(t, "authorization_revoked", summary().Reason)
	require.Equal(t, candy.DecisionNone, summary().Decision)
	_, err = tx.ExecContext(ctx, "UPDATE users SET role='user' WHERE id=$1", owner.AdminID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE candy_monitor_actions SET state='taken_over' WHERE id=$1", j.ActionID)
	require.NoError(t, err)
	_, err = readMonitor(ctx, tx, other.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
}

func TestCandyMonitorReadDeletedAccountAction(t *testing.T) {
	ctx, owner := t.Context(), candyFixture(t)
	tx := testTx(t)
	var actionID int64
	require.NoError(t, tx.QueryRowContext(ctx, `
		INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
		  state,sync,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
		VALUES (99,'old policy',$1,$2,77,1,1,'taken_over','synced',7,NOW(),'{}','{33}')
		RETURNING id`, owner.AdminID, owner.AccountID).Scan(&actionID))
	_, err := tx.ExecContext(ctx, "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", owner.AccountID)
	require.NoError(t, err)
	read := readMonitorAs[candy.MonitorAction](t, tx, owner.AdminID, candy.MonitorCommand{Op: "action", ID: actionID})
	require.Equal(t, "taken_over", read.State)
	require.Equal(t, owner.AccountID, read.AccountID)
	require.Equal(t, []int64{33}, read.RetainedGroupIDs)
	require.Empty(t, read.CurrentGroupIDs)
	require.False(t, read.CanRestore)
	summary := readMonitorAs[candy.MonitorSummaries](t, tx, owner.AdminID, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{owner.AccountID}})
	require.Empty(t, summary.Items)
}
