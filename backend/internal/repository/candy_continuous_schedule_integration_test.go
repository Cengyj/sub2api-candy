//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (f *candyScheduleFixture) addContinuous(id int64, due time.Time, seconds int, accounts ...int64) {
	f.t.Helper()
	f.add(id, due, accounts...)
	cfg := candy.MonitorConfig{
		Name: "test", GroupID: id + 1000, AccountIDs: []int64{}, Mode: "random", Rounds: 1,
		Model: candy.ContinuousDefaultModel, Effort: "medium", Timezone: "UTC", AcceptUnknownCost: true,
		IntervalSeconds: seconds, FailureAction: "pause", FailureThreshold: 3,
	}
	require.True(f.t, cfg.ValidContinuous())
	raw, err := json.Marshal(cfg)
	require.NoError(f.t, err)
	f.exec("UPDATE candy_monitor_policies SET config=$2::jsonb,expires_at='9999-12-31' WHERE id=$1", id, string(raw))
	f.exec("UPDATE candy_monitor_revisions SET config=$2::jsonb WHERE policy_id=$1", id, string(raw))
}

// Drive only the queue with a fixed clock. The fixture already contains the
// precise membership snapshot that live reconciliation would have produced.
func (f *candyScheduleFixture) queueAt(now time.Time) []service.CandyMonitorJob {
	f.t.Helper()
	jobs, _, err := queueCandyPeriods(f.t.Context(), f.tx, now, 10)
	require.NoError(f.t, err)
	return jobs
}

func (f *candyScheduleFixture) checkTick(policy, sequence int64, next time.Time) {
	f.t.Helper()
	var actual time.Time
	var n, count int64
	require.NoError(f.t, f.tx.QueryRowContext(f.t.Context(), `
		SELECT t.sequence,t.next_due,(SELECT count(*) FROM candy_monitor_runs WHERE policy_id=t.policy_id)
		FROM candy_monitor_targets t WHERE t.policy_id=$1`, policy).Scan(&n, &actual, &count))
	require.Equal(f.t, sequence, n)
	require.Equal(f.t, sequence, count)
	require.True(f.t, actual.Equal(next))
}

func TestCandyContinuousScheduleBusyTargetKeepsSequence(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now, 1, 21)
	require.ErrorIs(t, enqueueCandyOnce(t.Context(), f.tx, 9, 11, 1, f.now), candy.ErrConflict)
	jobs := f.queueAt(f.now)
	require.Len(t, jobs, 1)
	require.Empty(t, jobs[0].Reason)
	require.Equal(t, 1, jobs[0].Config.Rounds)
	require.Equal(t, "random", jobs[0].Config.Mode)
	require.Equal(t, candy.ContinuousDefaultModel, jobs[0].Config.Model)
	require.True(t, jobs[0].LatestStart.Equal(f.now.Add(time.Second-time.Microsecond)))
	require.True(t, jobs[0].WindowEnd.Equal(jobs[0].LatestStart.Add(candy.ScheduleRoundDuration)))
	firstNext := f.now.Add(time.Second)
	f.exec("UPDATE candy_monitor_targets SET next_due=$1", f.now)
	require.Equal(t, jobs, f.queueAt(f.now))
	f.checkTick(11, 1, firstNext)

	// The pending run stays visible for terminal handling, not a fresh run
	// per missed tick. A leased or cancelling run must keep the same sequence.
	require.Equal(t, jobs, f.queueAt(firstNext))
	f.checkTick(11, 1, firstNext)
	f.exec(`UPDATE candy_monitor_runs SET status='running',token=$1,started_at=$2,
			lease_until=$2::timestamptz+interval '1 minute'`, uuid.NewString(), f.now)
	require.Empty(t, f.queueAt(f.now.Add(10*time.Second)))
	f.checkTick(11, 1, firstNext)
	f.exec("UPDATE candy_monitor_runs SET status='cancelling'")
	require.Empty(t, f.queueAt(f.now.Add(20*time.Second)))
	f.checkTick(11, 1, firstNext)

	finish := f.now.Add(30 * time.Second)
	f.exec("UPDATE candy_monitor_runs SET status='cancelled',token=NULL,lease_until=NULL,finished_at=$1", finish)
	jobs = f.queueAt(finish)
	require.Len(t, jobs, 1)
	require.Equal(t, "overlap_skipped", jobs[0].Reason)
	require.True(t, jobs[0].ScheduledFor.Equal(firstNext))
	require.True(t, jobs[0].LatestStart.Before(finish))
	next := finish.Add(time.Second)
	f.checkTick(11, 2, next)
	f.exec("UPDATE candy_monitor_runs SET status='skipped',finished_at=$1 WHERE status='pending'", finish)
	jobs = f.queueAt(next)
	require.Len(t, jobs, 1)
	require.Empty(t, jobs[0].Reason)
	f.checkTick(11, 3, next.Add(time.Second))
}

func TestCandyContinuousScheduleDoesNotReserveUnusedResponseTime(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now, 120, 21)
	f.add(12, f.now, 22)
	require.Len(t, f.queueAt(f.now), 2)
	f.exec("UPDATE candy_monitor_runs SET status='completed',started_at=$1,finished_at=$2", f.now, f.now.Add(35*time.Second))
	// Both the previous continuous response tail and a completed legacy
	// window still cover this tick, but neither account is actually busy.
	next := f.now.Add(120 * time.Second)
	f.addContinuous(13, next, 120, 22)
	jobs := f.queueAt(next)
	require.Len(t, jobs, 2)
	for _, j := range jobs {
		require.Empty(t, j.Reason)
		require.True(t, j.ScheduledFor.Equal(next))
	}
	f.checkTick(11, 2, next.Add(120*time.Second))
}

func TestCandyContinuousScheduleOfflineCoalescesAndKeepsPhase(t *testing.T) {
	f := newCandyScheduleFixture(t)
	due := f.now.Add(-48*time.Hour - time.Minute)
	f.addContinuous(11, due, 120, 21)
	jobs := f.queueAt(f.now)
	require.Len(t, jobs, 1)
	require.Equal(t, "window_closed", jobs[0].Reason)
	require.True(t, jobs[0].ScheduledFor.Equal(due))
	next := f.now.Add(time.Minute)
	f.checkTick(11, 1, next)
	f.exec("UPDATE candy_monitor_runs SET status='skipped',finished_at=$1", f.now)
	require.Empty(t, f.queueAt(next.Add(-time.Microsecond)))
	jobs = f.queueAt(next)
	require.Len(t, jobs, 1)
	require.Empty(t, jobs[0].Reason)
	f.checkTick(11, 2, next.Add(120*time.Second))
}

func TestCandyContinuousScheduleCrossPolicyOverlap(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now.Add(-2*time.Hour), 86400, 21, 24)
	f.add(12, f.now, 22, 23)
	require.Len(t, f.queueAt(f.now), 4)
	f.exec("UPDATE candy_monitor_runs SET status='completed',started_at=$1,finished_at=$2", f.now, f.now.Add(5*time.Second))

	// A live sibling is free at +6s even though it was busy at +3s.
	// A legacy check still blocks another legacy window, and still
	// blocks a continuous check whose original tick it occupied.
	f.addContinuous(13, f.now.Add(3*time.Second), 120, 21, 23)
	f.add(14, f.now.Add(6*time.Second), 22)
	f.addContinuous(15, f.now.Add(3*time.Second), 1, 24) // too late to start
	jobs := f.queueAt(f.now.Add(6 * time.Second))
	require.Len(t, jobs, 4)
	reasons := make(map[int64]string)
	for _, j := range jobs {
		reasons[j.AccountID] = j.Reason
	}
	require.Equal(t, map[int64]string{
		21: "", 22: "overlap_skipped", 23: "overlap_skipped", 24: "window_closed",
	}, reasons)
}

// A group may become due just before an earlier check on the same account
// finishes. If the next scan is just after that finish, the second group
// still has a start window. This must not starve it every period.
func TestCandyContinuousScheduleStaggeredGroupsAfterFinish(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now, 120, 21)
	f.addContinuous(12, f.now.Add(3200*time.Millisecond), 120, 21)
	const periods = 5
	ready := 0
	for i := 0; i < periods; i++ {
		due := f.now.Add(time.Duration(i) * 120 * time.Second)
		a := f.queueAt(due)
		require.Len(t, a, 1)
		require.EqualValues(t, 11, a[0].PolicyID)
		require.Empty(t, a[0].Reason)
		f.exec("UPDATE candy_monitor_runs SET status='completed',started_at=$1,finished_at=$2 WHERE id=$3",
			due, due.Add(3500*time.Millisecond), a[0].ID)

		scan := due.Add(4 * time.Second)
		b := f.queueAt(scan)
		require.Len(t, b, 1)
		require.EqualValues(t, 12, b[0].PolicyID)
		require.EqualValues(t, i+1, b[0].Sequence)
		require.True(t, b[0].ScheduledFor.Equal(due.Add(3200*time.Millisecond)))
		if b[0].Reason == "" && b[0].LatestStart.After(scan) {
			ready++
			f.exec("UPDATE candy_monitor_runs SET status='completed',started_at=$1,finished_at=$2 WHERE id=$3",
				scan, scan.Add(2*time.Second), b[0].ID)
		} else {
			f.exec("UPDATE candy_monitor_runs SET status='skipped',finished_at=$1 WHERE id=$2", scan, b[0].ID)
		}
	}
	require.Equal(t, periods, ready, "all five checks should be eligible after the other policy has released the account")
}

func TestCandyContinuousScheduleRetestAndInvalidConfig(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now, 120, 21, 22)
	f.addContinuous(12, f.now, 120, 23)
	f.exec(`INSERT INTO candy_monitor_actions(id,policy_id,policy_name,admin_id,account_id,group_id,account_generation,
		group_generation,state,sync,original_priority,original_created_at,retest_until,evidence_run_ids,retained_group_ids)
		VALUES(44,11,'test',9,21,1011,1,1,'removed','synced',7,now(),'9999-12-31','{1,2,3}','{8}')`)
	f.exec("UPDATE candy_monitor_targets SET action_id=44 WHERE policy_id=11")
	f.exec(`UPDATE candy_monitor_policies SET config=jsonb_set(config,'{failure_threshold}','0') WHERE id=12`)
	jobs := f.queueAt(f.now)
	require.Len(t, jobs, 3)
	require.Equal(t, "retest", jobs[0].Origin)
	require.EqualValues(t, 21, jobs[0].AccountID)
	require.EqualValues(t, 44, jobs[0].ActionID)
	require.Empty(t, jobs[0].Reason)
	reasons := map[int64]string{}
	for _, j := range jobs[1:] {
		reasons[j.AccountID] = j.Reason
		require.True(t, j.LatestStart.Before(f.now))
	}
	require.Equal(t, map[int64]string{22: "authorization_expired", 23: "config_changed"}, reasons)
	var count int
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT count(*) FROM candy_monitor_targets WHERE next_due IS NOT NULL").Scan(&count))
	require.Equal(t, 1, count)
}
