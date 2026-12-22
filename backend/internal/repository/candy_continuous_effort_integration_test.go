//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousEffortOptionsRecheckAdmin(t *testing.T) {
	f := newCandyWorkerFixture(t)
	scope := f.first.(service.CandyContinuousPreviewSource)
	cmd := candy.MonitorCommand{Op: "options", Config: continuousEvidenceJob(1, "none", 1, false).Config}
	read := func(ok bool) {
		t.Helper()
		snap, err := scope.ContinuousScope(t.Context(), workerOwner, cmd)
		if ok {
			require.NoError(t, err)
			require.Equal(t, 1, snap.Members)
			require.Len(t, snap.Checks, 1)
		} else {
			require.ErrorIs(t, err, candy.ErrNotFound)
			require.Zero(t, snap.Members)
			require.Empty(t, snap.Checks)
		}
	}
	read(true)
	for _, change := range []string{"role='user'", "status='disabled'", "deleted_at=now()"} {
		f.exec("UPDATE users SET "+change+" WHERE id=$1", workerOwner)
		read(false)
		f.exec("UPDATE users SET role='admin', status='active', deleted_at=NULL WHERE id=$1", workerOwner)
		read(true)
	}
	f.exec("DELETE FROM settings WHERE key='admin_compliance_acknowledgement:' || $1::text", workerOwner)
	read(false)
	f.continuousQuery("SELECT NOT EXISTS (SELECT 1 FROM candy_monitor_previews)")
}

func TestCandyContinuousEffortCycle(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	f.exec("CREATE TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL)")
	cfg := continuousEvidenceJob(1, "pause", 1, false).Config
	cfg.Effort, cfg.Mode, cfg.RecoveryMode = "xhigh", "fixed", "next_pass"
	cmd := f.continuousPreview(cfg, true)

	// Even a consistent command and plan cannot reuse another effort's preview.
	other, plan := cmd, f.plan
	other.Config.Effort = "high"
	plan.Config, plan.Preview = other.Config, &candy.MonitorPreview{Config: other.Config}
	_, err := f.second.Apply(ctx, workerOwner, other, plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.policy = f.apply(cmd)
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)

	var lastValid int64
	for _, retest := range []bool{false, true} {
		for _, echo := range []string{"", "medium", cfg.Effort} {
			// Only advance an active target. Both thresholds are one, so a
			// single unverified response would otherwise change scheduling.
			f.exec("UPDATE candy_monitor_targets SET next_due=clock_timestamp() WHERE next_due IS NOT NULL")
			jobs, err := f.first.Due(ctx, 1)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			j := f.continuousClaim(jobs[0], cfg.Model)
			require.Equal(t, retest, j.ActionID > 0)
			require.Equal(t, cfg.Effort, j.Config.Effort)
			f.finishContinuousReport(j)
			// The fixture supplies a passing receipt. Substitute the provider's
			// answer and echo before Complete reads the committed round.
			if !retest || echo != cfg.Effort {
				q := continuousReportFor(j, retest).Rounds[0]
				f.exec(`UPDATE candy_evaluation_rounds SET status=$2,answer=$3,output=$4,effort=$5
					WHERE report_id=$1 AND number=1`, j.ReportID, q.Status, q.Answer, q.Output, echo)
			}
			decide, err := f.second.Complete(ctx, j, "")
			require.NoError(t, err)
			require.Equal(t, echo == cfg.Effort, decide)
			run := readMonitorAs[candy.MonitorRun](t, f.db, j.AdminID, candy.MonitorCommand{Op: "run", ID: j.ID})
			require.NotNil(t, run.Report)
			require.Equal(t, cfg.Effort, run.Report.Effort)
			require.Len(t, run.Report.Rounds, 1)
			require.Equal(t, echo, run.Report.Rounds[0].Effort)
			require.NotNil(t, run.Result)
			require.Equal(t, cfg.Effort, run.Result.Effort)
			if !decide {
				require.Equal(t, "unverified_effort", run.Result.Reason)
				f.continuousQuery(`SELECT decision='none' AND streak=0 AND reason='unverified_effort'
					AND COALESCE((last_valid->>'run_id')::bigint,0)=$1 FROM candy_monitor_targets`, lastValid)
				f.continuousQuery("SELECT schedulable=$1 FROM accounts", !retest)
				continue
			}
			lastValid = j.ID
			require.Equal(t, 1, run.Result.Scored)
			require.Equal(t, retest, run.Result.Correct == 1)
			require.Equal(t, !retest, run.Result.Incorrect == 1)
			c, err := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, j)
			require.NoError(t, err)
			c.GuardReady, c.Capacity.Allowed, c.Capacity.UpstreamModel = true, true, cfg.Model
			require.NoError(t, f.first.Decide(ctx, j, c))
			f.continuousQuery("SELECT schedulable=$1 FROM accounts", retest)
			if !retest {
				// A pending retest still belongs to its original effort.
				edit := f.continuousPreview(other.Config, true)
				_, err = f.second.Apply(ctx, workerOwner, edit, f.plan)
				require.ErrorIs(t, err, candy.ErrConflict)
			} else {
				a := readMonitorAs[candy.MonitorAction](t, f.db, j.AdminID, candy.MonitorCommand{Op: "action", ID: j.ActionID})
				require.Equal(t, "restored", a.State)
				require.Equal(t, []int64{j.ID}, a.RecoveryRunIDs)
			}
		}
	}
}

func TestCandyContinuousEffortRevisionReplay(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "move", false)
	f.job.Config.Effort = "low"
	recoveryPolicyRevision(t, f, "", true)
	old := f.terminal(2, "")
	f.job.Config.Effort = "max"
	recoveryPolicyRevision(t, f, "", true)
	first := f.terminal(1, "")
	f.check(`SELECT streak=1 AND decision='none' AND last_valid->>'effort'='max'
		AND evidence->'run_ids'=jsonb_build_array($1::bigint) FROM candy_monitor_targets`, first)
	f.terminal(0, "")
	require.Equal(t, 2, readRecoveryTarget(t, f).Streak)
	require.Equal(t, 2, readMonitorAccount(t, f.tx, f.job).Streak)
	history := readMonitorAs[candy.MonitorRun](t, f.tx, f.job.AdminID, candy.MonitorCommand{Op: "run", ID: old})
	require.NotNil(t, history.Report)
	require.Equal(t, "low", history.Report.Effort)

	// A good latest round cannot compensate for a different effort or
	// policy revision earlier in the series. Check the actual control gate.
	for _, change := range []string{
		`UPDATE candy_evaluation_rounds SET effort='' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
		`UPDATE candy_evaluation_rounds SET effort='high' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
		`UPDATE candy_evaluation_reports SET effort='low' WHERE monitor_run_id=$1`,
		`UPDATE candy_monitor_runs SET result=jsonb_set(result,'{effort}','"low"') WHERE id=$1`,
		`UPDATE candy_monitor_runs SET result=result-'effort' WHERE id=$1`,
		`UPDATE candy_monitor_runs SET version=version-1 WHERE id=$1`,
	} {
		f.exec("SAVEPOINT wrong_effort")
		f.exec(change, first)
		c := f.preflight()
		require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
		f.check(`SELECT count(*)=1 FROM candy_monitor_events WHERE kind='protected' AND reason='invalidated' AND run_id=$1`, f.job.ID)
		f.check("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions)")
		f.exec("ROLLBACK TO SAVEPOINT wrong_effort")
	}
	c := f.preflight()
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
	f.check(`SELECT state='removed' AND control_kind='move' AND evidence_run_ids=ARRAY[$1::bigint,$2::bigint]
		FROM candy_monitor_actions`, first, f.job.ID)
}

func TestCandyContinuousEffortCachedRecovery(t *testing.T) {
	// Existing medium policies must keep their live progress and history.
	f := newContinuousEvidenceFixture(t, "pause", true)
	ids := []int64{f.terminal(2, ""), f.terminal(1, ""), f.terminal(0, "")}
	require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
	require.Equal(t, len(ids), readRecoveryTarget(t, f).Streak)

	// Corrupt all three copies consistently so only the report can expose
	// this mismatch. No live recommendation should survive it.
	f.exec("SAVEPOINT stale_effort")
	f.exec(`WITH changed AS (
			UPDATE candy_monitor_runs SET result=jsonb_set(result,'{effort}','"high"')
			WHERE id=$1 RETURNING result
		)
		UPDATE candy_monitor_targets SET last_attempt=changed.result,last_valid=changed.result FROM changed`, f.job.ID)
	require.Zero(t, readRecoveryTarget(t, f).Streak)
	require.Zero(t, readMonitorAccount(t, f.tx, f.job).Streak)
	require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
	f.exec("ROLLBACK TO SAVEPOINT stale_effort")

	// The closed action can only be verified from the original event and
	// every linked report, including the middle of the chain.
	c := f.preflight()
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
	a := readRecoveryAction(t, f)
	require.Equal(t, "restored", a.State)
	require.Equal(t, ids, a.RecoveryRunIDs)
	f.exec(`UPDATE candy_monitor_runs SET result=jsonb_set(result,'{effort}','"high"') WHERE id=$1`, ids[1])
	require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
	f.exec(`UPDATE candy_monitor_runs SET result=result-'effort' WHERE id=$1`, ids[1])
	require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
}
