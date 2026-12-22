//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousCycleBeyondLegacyDailyBudgets(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)

	// Exhaust the fixture's site, account and policy budgets with an actual
	// two-round legacy job. Its receipts must remain live throughout the test.
	legacy := f.claim()
	f.dispatched(legacy, true)
	_, err := f.first.Complete(ctx, legacy, "")
	require.NoError(t, err)
	f.status(legacy.ID, "completed", "")
	site, err := f.second.Settings(ctx, true)
	require.NoError(t, err)
	require.Equal(t, 2, site.Used)
	require.Equal(t, site.Used, site.DailyBudget)
	require.Equal(t, site.Used, site.AccountBudget)
	require.Equal(t, site.Used, legacy.Config.DailyBudget)

	f.policy = 0
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, true))
	const checks = 10 // also exceed the production default of eight per account
	for n := 1; n <= checks; n++ {
		if n > 1 {
			// Advance only a scheduled tick. Never revive a stopped target,
			// backdate across the previous run, or expire a reservation.
			require.NoError(t, candyChanged(f.db.ExecContext(ctx, `UPDATE candy_monitor_targets
				SET next_due=clock_timestamp() WHERE policy_id=$1 AND account_id=$2
				AND next_due IS NOT NULL AND last_sequence=$3`, f.policy, f.account, n-1)))
		}
		pending, err := f.first.Due(ctx, 1)
		require.NoError(t, err)
		require.Len(t, pending, 1, "tick %d", n)
		require.Equal(t, f.policy, pending[0].PolicyID)
		require.Equal(t, f.account, pending[0].AccountID)
		require.Equal(t, int64(n), pending[0].Sequence)
		require.Empty(t, pending[0].Reason)
		job := f.continuousClaim(pending[0], cfg.Model)

		f.finishContinuousReport(job)
		decide, err := f.first.Complete(ctx, job, "")
		require.NoError(t, err)
		require.False(t, decide)
		f.status(job.ID, "completed", "")
		next := job.ScheduledFor.Add(time.Duration(cfg.IntervalSeconds) * time.Second)
		f.continuousQuery(`SELECT next_due=$3 AND (last_valid->>'run_id')::bigint=$4
			FROM candy_monitor_targets WHERE policy_id=$1 AND account_id=$2`, f.policy, f.account, next, job.ID)
	}

	site, err = f.second.Settings(ctx, true)
	require.NoError(t, err)
	require.Equal(t, checks, site.ContinuousUsed)
	require.Zero(t, site.ContinuousReserved)
	require.Zero(t, site.ContinuousUncertain)
	f.budget(2, 0, 0, 0)
	f.continuousQuery(`SELECT count(*)=$3 AND sum(q.input_tokens)=1024*$3 AND sum(q.output_tokens)=32*$3
		FROM candy_monitor_runs r JOIN candy_evaluation_rounds q ON q.report_id=r.report_id
		WHERE r.policy_id=$1 AND r.account_id=$2 AND r.started_at>clock_timestamp()-interval '24 hours'
		  AND r.status='completed' AND q.called AND q.status='correct'`, f.policy, f.account, checks)
}

func (f *candyWorkerFixture) finishContinuousReport(job service.CandyMonitorJob) {
	f.t.Helper()
	t, ctx := f.t, f.t.Context()
	reports := NewCandyEvaluationRepository(f.db)
	// Simulate just the dispatch markers in the private schema. Exercise
	// the real round claim, usage recording, grading and settlement paths.
	auto, key := candy.WithMonitorRun(ctx, job.ID), workerKey(job)
	round := continuousReportFor(job, true).Rounds[0]
	require.NoError(t, reports.Claim(auto, key, round))
	require.NoError(t, candyChanged(f.db.ExecContext(ctx, `WITH sent AS (
			UPDATE candy_monitor_reservations SET state='uncertain'
			WHERE run_id=$1 AND number=1 AND continuous AND state='reserved' AND release_at>clock_timestamp()
			RETURNING number
		) UPDATE candy_evaluation_rounds q SET dispatch_uncertain=true FROM sent
		  WHERE q.report_id=$2 AND q.number=sent.number AND q.status='running'`, job.ID, job.ReportID)))
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	input, output := int64(1024), int64(32)
	round.InputTokens, round.OutputTokens = &input, &output
	_, err := reports.Finish(auto, key, round)
	require.NoError(t, err)
}
