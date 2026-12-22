//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorLegacyLiveDispatchUsage(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	job := f.claim()
	check := func(sent, reserved, uncertain, running int) {
		t.Helper()
		for _, admin := range []int64{workerOwner, workerOther} {
			s, err := f.second.AdminSettings(ctx, admin)
			require.NoError(t, err)
			require.Equal(t, []int{sent, reserved, uncertain, running},
				[]int{s.Used, s.Reserved, s.Uncertain, s.Running})
			require.Zero(t, s.ContinuousUsed+s.ContinuousReserved+s.ContinuousUncertain)
		}
	}
	check(0, 2, 0, 1)
	f.dispatched(job, false)
	check(0, 1, 1, 1)
	reports := NewCandyEvaluationRepository(f.db)
	auto, key := candy.WithMonitorRun(ctx, job.ID), workerKey(job)
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	check(1, 1, 0, 1)
	check(1, 1, 0, 1)
	// Live receipts affect presentation only. The original budget remains
	// reserved until the normal completion transaction settles both rounds.
	f.budget(0, 1, 1, 1)
	f.continuousQuery("SELECT state='uncertain' FROM candy_monitor_reservations WHERE run_id=$1 AND number=1", job.ID)
	f.continuousQuery("SELECT state='reserved' FROM candy_monitor_reservations WHERE run_id=$1 AND number=2", job.ID)
	_, err := reports.Finish(auto, key, candy.Round{Number: 1, Status: "failed", Called: true, ErrorCode: "timeout"})
	require.NoError(t, err)
	check(1, 1, 0, 1)
	_, err = f.first.Complete(ctx, job, "timeout")
	require.NoError(t, err)
	check(1, 0, 0, 0)
	f.budget(1, 0, 0, 0)
}

func TestCandyMonitorWorkbenchLiveDispatchUsage(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "pause", 3, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, true))
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
	jobs, err := f.first.Due(ctx, 8)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	job := f.continuousClaim(jobs[0], cfg.Model)
	check := func(sent, reserved, uncertain, running int) {
		t.Helper()
		s, err := f.second.Settings(ctx, true)
		require.NoError(t, err)
		require.Equal(t, []int{sent, reserved, uncertain, running},
			[]int{s.ContinuousUsed, s.ContinuousReserved, s.ContinuousUncertain, s.Running})
		require.Zero(t, s.Used+s.Reserved+s.Uncertain, "separate legacy budget")
	}
	check(0, 1, 0, 1)
	f.dispatched(job, false)
	check(0, 0, 1, 1)
	reports := NewCandyEvaluationRepository(f.db)
	auto := candy.WithMonitorRun(ctx, job.ID)
	key := workerKey(job)
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	check(1, 0, 0, 1)
	check(1, 0, 0, 1)
	f.continuousQuery("SELECT state='uncertain' FROM candy_monitor_reservations WHERE run_id=$1", job.ID)
	// A different round or an expired reservation cannot be confirmed by
	// this receipt. Both changes are confined to the private test schema.
	f.exec("UPDATE candy_monitor_reservations SET number=2 WHERE run_id=$1", job.ID)
	check(0, 0, 1, 1)
	f.exec("UPDATE candy_monitor_reservations SET number=1,release_at=NOW()-interval '1 second' WHERE run_id=$1", job.ID)
	check(0, 0, 0, 1)
	f.exec("UPDATE candy_monitor_reservations SET release_at=NOW()+interval '1 hour' WHERE run_id=$1", job.ID)
	_, err = reports.Finish(auto, key, candy.Round{Number: 1, Status: "failed", Called: true, ErrorCode: "timeout"})
	require.NoError(t, err)
	check(1, 0, 0, 1)
	_, err = f.first.Complete(ctx, job, "timeout")
	require.NoError(t, err)
	check(1, 0, 0, 0)
	f.continuousQuery("SELECT state='confirmed' FROM candy_monitor_reservations WHERE run_id=$1", job.ID)
}
