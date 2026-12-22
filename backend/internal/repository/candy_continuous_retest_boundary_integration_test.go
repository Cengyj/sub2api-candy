//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousRetestStraddlesRemoval(t *testing.T) {
	for _, tc := range []struct {
		kind, mode string
		lag        time.Duration
	}{
		{"pause", "fixed", 0},
		{"pause", "random", time.Millisecond},
		{"move", "random", 0},
		{"move", "fixed", time.Millisecond},
	} {
		t.Run(tc.kind+"_"+tc.mode, func(t *testing.T) {
			f := newContinuousEvidenceFixtureWithMode(t, tc.kind, true, tc.mode)
			// A scheduler waiting for the preceding decision retains the
			// original tick. It is a valid check, but it cannot be the first
			// link in a proof that must start strictly after removal.
			step := time.Duration(f.job.Config.IntervalSeconds) * time.Second
			tick := f.site.AsOf.Add(-3*step - 5*time.Second)
			f.exec("UPDATE candy_monitor_actions SET removed_at=$1 WHERE id=$2", tick.Add(tc.lag), f.job.ActionID)
			boundary := f.terminalAt(tick, 3*time.Second, "")
			f.check(`SELECT status='completed' AND result->>'correct'='1' AND streak=0 AND decision='none'
				FROM candy_monitor_runs WHERE id=$1`, boundary)
			f.check(`SELECT last_attempt=last_valid AND (last_valid->>'run_id')::bigint=$1
				AND sequence=last_sequence AND streak=0 AND decision='none'
				FROM candy_monitor_targets WHERE action_id=$2`, boundary, f.job.ActionID)
			f.check(`SELECT state='removed' AND streak=0 AND decision='none'
				FROM candy_monitor_actions WHERE id=$1`, f.job.ActionID)

			var ids []int64
			for i := 1; i <= 3; i++ {
				id := f.terminalAt(tick.Add(time.Duration(i)*step), 3*time.Second, "")
				ids = append(ids, id)
				f.check(`SELECT state='removed' AND streak=$1 AND (decision='none')=$2
					FROM candy_monitor_actions WHERE id=$3`, i, i < 3, f.job.ActionID)
			}
			a := readRecoveryAction(t, f)
			require.Equal(t, candy.DecisionSuggestRestore, a.Decision)
			require.Equal(t, ids, a.RecoveryRunIDs)
			check := f.preflight()
			require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, check))
			a = readRecoveryAction(t, f)
			require.Equal(t, "restored", a.State)
			require.Equal(t, ids, a.RecoveryRunIDs)
			f.check("SELECT schedulable FROM accounts WHERE id=$1", f.job.AccountID)
			f.check("SELECT EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)", f.job.AccountID, f.job.GroupID)
		})
	}
}
