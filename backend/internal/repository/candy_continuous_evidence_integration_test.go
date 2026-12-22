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

type continuousEvidenceFixture struct {
	t     *testing.T
	tx    *sql.Tx
	site  candy.MonitorSettings
	job   service.CandyMonitorJob
	limit *candy.RateLimit
}

func (f *continuousEvidenceFixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.tx.ExecContext(f.t.Context(), q, args...)
	require.NoError(f.t, err)
}

func (f *continuousEvidenceFixture) check(q string, args ...any) {
	f.t.Helper()
	var ok bool
	require.NoError(f.t, f.tx.QueryRowContext(f.t.Context(), q, args...).Scan(&ok))
	require.True(f.t, ok, q)
}

func newContinuousEvidenceFixture(t *testing.T, kind string, retest bool) *continuousEvidenceFixture {
	t.Helper()
	return newContinuousEvidenceFixtureWithMode(t, kind, retest, "random")
}

func newContinuousEvidenceFixtureWithMode(t *testing.T, kind string, retest bool, mode string) *continuousEvidenceFixture {
	t.Helper()
	ctx := t.Context()
	worker := newCandyWorkerFixture(t)
	worker.exec("CREATE TABLE IF NOT EXISTS scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL)")
	tx, err := worker.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	f := &continuousEvidenceFixture{t: t, tx: tx, job: continuousEvidenceJob(1, kind, 2, false)}
	f.site, err = monitorSettingsTx(ctx, tx, true)
	require.NoError(t, err)
	require.False(t, f.site.AllowRemoval)
	require.False(t, f.site.AllowAutoRestore)
	j := &f.job
	j.Config.Mode = mode
	j.AdminID, j.AccountID, j.Sequence = workerOwner, worker.account, 0
	if kind == "move" {
		f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'destination','openai')", j.Config.TargetGroupID)
	}
	raw, err := json.Marshal(j.Config)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_policies
		(admin_id,group_id,name,config,state,run_mode,expires_at)
		VALUES($1,$2,$3,$4,'enabled','standard','9999-12-31') RETURNING id`,
		j.AdminID, j.GroupID, j.Config.Name, raw).Scan(&j.PolicyID))
	require.NoError(t, monitorRevision(ctx, tx, j.PolicyID))
	m := worker.plan.Checks[0]
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
		VALUES($1,$2,$3,$4,$5,NOW()+interval '2 minutes')`, j.PolicyID, j.AccountID, m.AccountGeneration, m.GroupGeneration, j.UpstreamModel)
	f.exec("INSERT INTO candy_monitor_control_accounts(account_id) VALUES ($1) ON CONFLICT DO NOTHING", j.AccountID)
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch WHERE singleton)`, j.AccountID)
	if retest {
		// Establish a real paused or moved account in the private schema.
		// Backdate only this setup action, so later retests need no sleep.
		j.Sequence = 2
		require.NoError(t, applyContinuousControl(ctx, tx, *j, []int64{j.ID - 1, j.ID}, f.site.AsOf))
		require.NoError(t, tx.QueryRowContext(ctx, `UPDATE candy_monitor_actions SET removed_at=NOW()-interval '1 hour'
			WHERE policy_id=$1 RETURNING id`, j.PolicyID).Scan(&j.ActionID))
		j.Origin = candy.EvidenceRetest
	}
	return f
}

// Store the same linked run, report and confirmed provider observations as a
// worker. Each call advances one real scheduling interval on a fixed DB clock.
func (f *continuousEvidenceFixture) terminal(remaining int, fault string) int64 {
	f.t.Helper()
	return f.terminalAt(f.site.AsOf.Add(-time.Duration(remaining)*120*time.Second-5*time.Second), 3*time.Second, fault)
}

func (f *continuousEvidenceFixture) terminalAt(scheduled time.Time, elapsed time.Duration, fault string) int64 {
	t, ctx, j := f.t, f.t.Context(), &f.job
	t.Helper()
	j.Sequence++
	j.ScheduledFor = scheduled
	j.LatestStart = j.ScheduledFor.Add(time.Duration(j.Config.IntervalSeconds)*time.Second - time.Microsecond)
	j.WindowEnd = j.LatestStart.Add(candy.ScheduleRoundDuration)
	j.ReportID = uuid.NewString()
	require.NoError(t, f.tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_runs
		(admin_id,policy_id,policy_name,version,account_id,group_id,action_id,sequence,origin,
		scheduled_for,window_end,latest_start,retry_at,status,report_id,token,lease_until,started_at)
		VALUES($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),$8,$9,$10,$11,$12,$10,'running',$13,$14,$11,$10) RETURNING id`,
		j.AdminID, j.PolicyID, j.Config.Name, j.Version, j.AccountID, j.GroupID, j.ActionID, j.Sequence, j.Origin,
		j.ScheduledFor, j.WindowEnd, j.LatestStart, j.ReportID, uuid.NewString()).Scan(&j.ID))
	f.exec("UPDATE candy_monitor_targets SET sequence=$2 WHERE policy_id=$1", j.PolicyID, j.Sequence)
	return f.finish(elapsed, fault)
}

func (f *continuousEvidenceFixture) finish(elapsed time.Duration, fault string) int64 {
	t, ctx, j := f.t, f.t.Context(), &f.job
	t.Helper()
	r := continuousReportFor(*j, j.ActionID != 0)
	r.UpdatedAt = j.ScheduledFor.Add(elapsed)
	q := &r.Rounds[0]
	status, reason := "completed", ""
	if fault != "" {
		status, reason = "failed", "failed"
		q.ErrorCode, q.Answer, q.Output, q.Status = fault, nil, "", "failed"
		q.SetRateLimit(f.limit)
		r.Summarize()
	}
	f.exec(`INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at,monitor_run_id)
		VALUES($1,$2,$3,$4,$5,$6,$10,1,'completed',$7,$8,$9)`,
		r.ID, r.AccountID, r.AdminID, r.Model, r.UpstreamModel, r.Effort, r.CreatedAt, r.UpdatedAt, j.ID, r.Mode)
	f.exec(`INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,
		status,called,answer,output,model,effort,error_code) VALUES($1,1,$14,$2,$3,$4,$5,$6,$7,$8,true,$9,$10,$11,$12,$13)`,
		r.ID, q.Version, pq.Array(q.Numbers[:]), q.Prompt, q.Expected, q.Circles, q.Stars, q.Status, q.Answer, q.Output, q.Model, q.Effort, q.ErrorCode, q.Kind)
	if q.RateLimit != nil {
		payload, err := json.Marshal(q.RateLimit)
		require.NoError(t, err)
		f.exec("UPDATE candy_evaluation_rounds SET rate_limit=$2 WHERE report_id=$1", r.ID, payload)
	}
	f.exec(`INSERT INTO candy_monitor_reservations(run_id,number,account_id,policy_id,state,release_at,continuous)
		VALUES($1,1,$2,$3,'confirmed',NOW()+interval '24 hours',true)`, j.ID, j.AccountID, j.PolicyID)
	cycle := f.site
	cycle.AsOf = r.UpdatedAt
	require.NoError(t, monitorTerminal(ctx, f.tx, *j, cycle, status, reason, r))
	return j.ID
}

func (f *continuousEvidenceFixture) preflight() service.CandyMonitorCheck {
	f.t.Helper()
	var err error
	f.site.AsOf, err = candyActionClock(f.t.Context(), f.tx)
	require.NoError(f.t, err)
	c, err := continuousSnapshot(f.t.Context(), f.tx, f.job)
	require.NoError(f.t, err)
	c.GuardReady, c.Capacity.Allowed, c.Capacity.UpstreamModel = true, true, f.job.UpstreamModel
	return c
}

func TestCandyContinuousEvidenceEnforcement(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		for _, retest := range []bool{false, true} {
			event, threshold := "removed", 2
			if retest {
				event, threshold = "restored", 3
			}
			t.Run(kind+"_"+event, func(t *testing.T) {
				f := newContinuousEvidenceFixture(t, kind, retest)
				old := f.terminal(threshold+1, "")
				f.terminal(threshold, "rate_limited")
				f.check(`SELECT decision='none' AND streak=0 AND reason='rate_limited'
					AND last_attempt->>'reason'='rate_limited' AND last_valid->>'run_id'=$1::bigint::text
					FROM candy_monitor_targets`, old)
				for n := 1; n <= threshold; n++ {
					f.terminal(threshold-n, "")
					f.check(`SELECT streak=$1 AND (decision='none')=$2 FROM candy_monitor_targets`, n, n < threshold)
				}
				c := f.preflight()
				require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
				f.check(`SELECT count(*)=1 FROM candy_monitor_events WHERE kind=$1 AND run_id=$2
					AND jsonb_array_length(detail->'evidence_run_ids')=$3`, event, f.job.ID, threshold)
				f.check(`SELECT decision='none' AND streak=0 AND evidence IS NULL AND last_attempt=last_valid
					AND (action_id IS NULL)=$1 FROM candy_monitor_targets`, retest)
				f.check(`SELECT schedulable=$2 FROM accounts WHERE id=$1`, f.job.AccountID, kind == "move" || retest)
				f.check(`SELECT EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)=$3`,
					f.job.AccountID, f.job.GroupID, kind == "pause" || retest)
				require.ErrorIs(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c), candy.ErrConflict)
			})
		}
	}
}

func TestCandyContinuousEvidenceFixedControl(t *testing.T) {
	for _, tc := range []struct {
		kind, event string
		retest      bool
		threshold   int
	}{
		{"pause", "removed", false, 2},
		{"move", "restored", true, 3},
	} {
		t.Run(tc.kind+"_"+tc.event, func(t *testing.T) {
			f := newContinuousEvidenceFixtureWithMode(t, tc.kind, tc.retest, "fixed")
			ids := make([]int64, 0, tc.threshold)
			for remaining := tc.threshold - 1; remaining >= 0; remaining-- {
				ids = append(ids, f.terminal(remaining, ""))
			}
			target := readRecoveryTarget(t, f)
			require.Equal(t, tc.threshold, target.Streak)
			require.NotNil(t, target.LastValid)
			require.Equal(t, "fixed", target.LastValid.Mode)
			require.Equal(t, tc.threshold, readMonitorAccount(t, f.tx, f.job).Streak)
			if tc.retest {
				require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
			}

			f.exec("SAVEPOINT damaged_last_round")
			f.exec(`UPDATE candy_evaluation_rounds SET numbers='{3,4,5,6,7,8}' WHERE report_id=$1`, f.job.ReportID)
			require.Zero(t, readRecoveryTarget(t, f).Streak)
			require.Zero(t, readMonitorAccount(t, f.tx, f.job).Streak)
			if tc.retest {
				require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
			}
			f.exec("ROLLBACK TO SAVEPOINT damaged_last_round")

			for _, statement := range []string{
				`UPDATE candy_evaluation_rounds SET numbers='{3,4,5,6,7,8}' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
				`UPDATE candy_evaluation_rounds SET kind='random' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
				`UPDATE candy_monitor_runs SET result=jsonb_set(result,'{mode}','"random"') WHERE id=$1`,
			} {
				f.exec("SAVEPOINT wrong_mode")
				f.exec(statement, ids[0])
				if tc.retest {
					require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
				}
				c := f.preflight()
				require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
				f.check(`SELECT count(*)=1 FROM candy_monitor_events WHERE kind='protected' AND reason='invalidated' AND run_id=$1`, f.job.ID)
				f.exec("ROLLBACK TO SAVEPOINT wrong_mode")
			}
			c := f.preflight()
			require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
			f.check(`SELECT state=$1 FROM candy_monitor_actions WHERE policy_id=$2`, tc.event, f.job.PolicyID)
			f.check(`SELECT count(*)=1 FROM candy_monitor_events WHERE kind=$1 AND run_id=$2
				AND detail->'evidence_run_ids'=to_jsonb($3::bigint[])`, tc.event, f.job.ID, pq.Array(ids))
			if tc.retest {
				// The target evidence has been cleared. Read the original revision.
				require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
			}
		})
	}
}

func TestCandyContinuousEvidenceProtection(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", false)
	first := f.terminal(1, "")
	f.terminal(0, "")
	for _, tc := range []struct{ name, reason, sql string }{
		{"broken link", "invalidated", "UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE monitor_run_id=$1"},
		{"owner changed", "invalidated", "UPDATE candy_evaluation_reports SET admin_id=52 WHERE monitor_run_id=$1"},
		{"wrong original answer", "invalidated", `UPDATE candy_evaluation_rounds SET output='FINAL_ANSWER: 7'
			WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`},
		{"forged chain", "invalidated", `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{run_ids}',jsonb_build_array($1::bigint,$1::bigint))`},
		{"missing cycle", "invalidated", `UPDATE candy_monitor_runs SET scheduled_for=scheduled_for-interval '1 second' WHERE id=$1`},
		{"probe hold", "capacity_unverified", `INSERT INTO candy_monitor_probe_hold(blocked_until) SELECT NOW()+interval '2 minutes' WHERE $1::bigint>0`},
		{"manual change", "membership_changed", `UPDATE accounts SET schedulable=false WHERE $1::bigint>0`},
		{"source restrictions changed", "membership_changed", `UPDATE groups SET model_allowlist='{"enabled":true,"models":["other"]}' WHERE $1::bigint>0`},
		{"unpublished", "guard_unavailable", `UPDATE candy_monitor_guard_instances SET control_ids='{}' WHERE $1::bigint>0`},
		{"stale capacity", "capacity_unverified", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := *f
			local.t = t
			f := &local
			f.exec("SAVEPOINT candidate")
			defer f.exec("ROLLBACK TO SAVEPOINT candidate")
			c := f.preflight()
			if tc.sql != "" {
				f.exec(tc.sql, first)
			} else {
				c.Capacity.CheckedAt = c.Capacity.CheckedAt.Add(-time.Minute)
			}
			require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
			f.check(`SELECT count(*)=1 FROM candy_monitor_events WHERE kind='protected' AND reason=$1 AND run_id=$2`, tc.reason, f.job.ID)
			f.check("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions) AND NOT EXISTS(SELECT 1 FROM scheduler_outbox)")
			f.check("SELECT schedulable=$1 FROM accounts", tc.name != "manual change")
			f.check("SELECT streak=0 AND decision='none' AND reason=$1 AND last_valid IS NOT NULL FROM candy_monitor_targets", tc.reason)
			require.ErrorIs(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c), candy.ErrConflict)
		})
	}
}

func TestCandyContinuousEvidenceSlowCall(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", false)
	f.job.Config.IntervalSeconds = 1
	cfg, err := json.Marshal(f.job.Config)
	require.NoError(t, err)
	f.exec("UPDATE candy_monitor_policies SET config=$1", cfg)
	f.exec("UPDATE candy_monitor_revisions SET config=$1", cfg)
	first := f.site.AsOf.Add(-time.Minute)
	f.exec("UPDATE candy_monitor_targets SET next_due=$1", first.Add(time.Second))
	firstID := f.terminalAt(first, 3*time.Second, "")
	second := first.Add(4 * time.Second)
	f.check("SELECT next_due=$1 AND sequence=1 AND streak=1 FROM candy_monitor_targets", second)
	// Queue the next tick with the production scheduler; it must be a real
	// attempt, not an overlap or a burst of catch-up calls.
	jobs, _, err := queueCandyPeriods(t.Context(), f.tx, second, 8)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Empty(t, jobs[0].Reason)
	require.True(t, jobs[0].ScheduledFor.Equal(second))
	require.Equal(t, int64(2), jobs[0].Sequence)
	f.job = jobs[0]
	f.job.ReportID = uuid.NewString()
	f.exec(`UPDATE candy_monitor_runs SET status='running',report_id=$2,token=$3,lease_until=window_end,
		started_at=scheduled_for WHERE id=$1 AND status='pending'`, f.job.ID, f.job.ReportID, uuid.NewString())
	f.finish(3200*time.Millisecond, "")
	f.check(`SELECT next_due=$1 AND sequence=2 AND streak=2 AND decision='suggest_removal' FROM candy_monitor_targets`,
		second.Add(4*time.Second))
	var raw []byte
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT evidence FROM candy_monitor_targets").Scan(&raw))
	var chain continuousChain
	require.NoError(t, json.Unmarshal(raw, &chain))
	replay := func() error { return chain.replay(t.Context(), f.tx, f.job, time.Time{}, time.Second) }
	require.NoError(t, replay())
	f.exec("SAVEPOINT slow_tamper")
	f.exec("UPDATE candy_monitor_runs SET finished_at=scheduled_for+interval '4 seconds' WHERE id=$1", firstID)
	require.ErrorIs(t, replay(), candy.ErrConflict)
	f.exec("ROLLBACK TO SAVEPOINT slow_tamper")
	// The excluded period is earlier than latest minus one interval. It
	// must still be found using the locked first run as the lower bound.
	f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
		scheduled_for,window_end,latest_start,retry_at,status)
		SELECT admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
			scheduled_for+interval '2 seconds',window_end,latest_start,retry_at,'skipped'
		FROM candy_monitor_runs WHERE id=$1`, firstID)
	require.ErrorIs(t, replay(), candy.ErrConflict)
}

func TestCandyContinuousEvidenceSlowRetestAuthorization(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "move", true)
	first := f.site.AsOf.Add(-611 * time.Second)
	for i := 0; i < 3; i++ {
		due := first.Add(time.Duration(i) * 240 * time.Second)
		f.exec("UPDATE candy_monitor_targets SET next_due=$1", due.Add(120*time.Second))
		f.terminalAt(due, 130*time.Second, "")
		f.check("SELECT next_due=$1 AND streak=$2 FROM candy_monitor_targets", due.Add(240*time.Second), i+1)
	}
	c := f.preflight()
	f.exec("SAVEPOINT retest_grant")
	f.exec("UPDATE candy_monitor_actions SET removed_at=$1", first.Add(time.Second))
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
	f.check("SELECT state='removed' AND reason='invalidated' FROM candy_monitor_actions")
	f.exec("ROLLBACK TO SAVEPOINT retest_grant")
	c = f.preflight()
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
	f.check("SELECT state='restored' FROM candy_monitor_actions")
}

func TestCandyContinuousEvidencePreserveDue(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", false)
	for n, tc := range []struct {
		elapsed, offset time.Duration
		fault           string
	}{
		{2 * time.Second, 120 * time.Second, ""},   // fast
		{130 * time.Second, 122 * time.Second, ""}, // edited
		{130 * time.Second, 120 * time.Second, "timeout"},
		{130 * time.Second, 0, ""}, // disabled target
	} {
		due := f.site.AsOf.Add(time.Duration(n-4) * time.Hour)
		var next *time.Time
		if tc.offset != 0 {
			at := due.Add(tc.offset)
			next = &at
		}
		f.exec("UPDATE candy_monitor_targets SET next_due=$1", next)
		f.terminalAt(due, tc.elapsed, tc.fault)
		f.check("SELECT next_due IS NOT DISTINCT FROM $1::timestamptz FROM candy_monitor_targets", next)
		if tc.fault != "" {
			f.check("SELECT streak=0 AND decision='none' FROM candy_monitor_targets")
		}
	}
}
