//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyMonitorBatchLiveBeforeEnqueue(t *testing.T) {
	for _, tc := range []struct {
		name      string
		old, live int
	}{
		{"outside lookahead", 64, 1},
		{"partial expired batch", 15, 3},
		{"more than one live batch", 128, 33},
		{"no expired backlog", 0, 17},
		{"only expired backlog", 70, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCandyScheduleFixture(t)
			due := f.now.Add(-121 * time.Second)
			add := func(id int64, start time.Time, step, n, base int) {
				t.Helper()
				if n == 0 {
					return
				}
				accounts := make([]int64, n)
				for i := range accounts {
					accounts[i] = int64(i + base)
				}
				f.addContinuous(id, start, step, accounts...)
			}
			add(11, due, 120, tc.old, 1)
			add(12, f.now, 1, tc.live, 1001)
			f.addContinuous(13, f.now.Add(time.Microsecond), 1, 2001)
			const limit = 16
			jobs, _, err := queueCandyPeriods(t.Context(), f.tx, f.now, limit)
			require.NoError(t, err)
			ready, old := min(tc.live, limit), min(tc.old, limit)
			require.Len(t, jobs, min(limit, old+ready))
			for i, j := range jobs {
				if i < ready {
					require.EqualValues(t, 12, j.PolicyID, "expired periods must not consume a live slot")
					require.True(t, j.ScheduledFor.Equal(f.now))
					require.True(t, j.LatestStart.Equal(f.now.Add(time.Second-time.Microsecond)))
					require.Empty(t, j.Reason)
				} else {
					require.EqualValues(t, 11, j.PolicyID)
					require.Equal(t, "window_closed", j.Reason)
				}
			}
			var closedCount, openCount, future, drift int
			require.NoError(t, f.tx.QueryRowContext(t.Context(), `SELECT
       count(*) FILTER(WHERE policy_id=11 AND scheduled_for=$1 AND reason='window_closed' AND status='pending'),
       count(*) FILTER(WHERE policy_id=12 AND scheduled_for=$2 AND reason='' AND status='pending'),
       count(*) FILTER(WHERE policy_id=13),count(*) FILTER(WHERE sequence<>1 OR lease_until IS NOT NULL)
       FROM candy_monitor_runs`, due, f.now).Scan(&closedCount, &openCount, &future, &drift))
			require.Equal(t, old, closedCount, "record the original expired periods")
			require.Equal(t, ready, openCount, "one bounded live allowance")
			require.Zero(t, future)
			require.Zero(t, drift)
			require.NoError(t, f.tx.QueryRowContext(t.Context(), `SELECT count(*) FROM candy_monitor_targets
       WHERE (policy_id=11 AND sequence=1 AND next_due<>$1)
          OR (policy_id=12 AND sequence=1 AND next_due<>$2)
          OR (policy_id=13 AND (sequence<>0 OR next_due<>$3))`,
				f.now.Add(119*time.Second), f.now.Add(time.Second), f.now.Add(time.Microsecond)).Scan(&drift))
			require.Zero(t, drift, "do not reset phase or touch a future period")
		})
	}
}

func TestCandyMonitorBatchOfflineMalformedPeriod(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.addContinuous(11, f.now.Add(-121*time.Second), 120, 1, 2)
	f.addContinuous(12, f.now.Add(-time.Second), 1, 3)
	f.addContinuous(13, f.now.Add(-121*time.Second), 1, 4)
	f.addContinuous(14, f.now, 1, 5)
	f.addContinuous(15, f.now.Add(-time.Millisecond), 1, 6)
	f.addContinuous(16, f.now.Add(-time.Millisecond), 1, 7)
	f.addContinuous(17, f.now.Add(-time.Millisecond), 1, 8)
	// Invalid historical JSON must not be cast to int. A period at its exact
	// next tick is closed and cannot displace the live check.
	f.exec(`UPDATE candy_monitor_policies SET config=config || '{"interval_seconds":"9999999999999"}' WHERE id=13`)
	f.exec(`UPDATE candy_monitor_policies SET config=config || '{"interval_seconds":9999999999999}' WHERE id=15`)
	f.exec(`UPDATE candy_monitor_policies SET config=config || '{"interval_seconds":"1"}' WHERE id=16`)
	f.exec(`UPDATE candy_monitor_policies SET config=config || '{"interval_seconds":"bad"}' WHERE id=17`)
	jobs, _, err := queueCandyPeriods(t.Context(), f.tx, f.now, 2)
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	require.EqualValues(t, 5, jobs[0].AccountID)
	require.True(t, jobs[0].ScheduledFor.Equal(f.now))
	require.Equal(t, "window_closed", jobs[1].Reason)
}
