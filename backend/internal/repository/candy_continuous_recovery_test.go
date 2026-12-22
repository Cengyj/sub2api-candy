//go:build unit || integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousRecoveryThresholds(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"", 3}, {"next_pass", 1}, {"three_passes", 3}, {"manual", 0},
		{"after_2_passes", 2}, {"after_4_passes", 4}, {"after_100_passes", 100},
	} {
		t.Run("mode_"+tc.mode, func(t *testing.T) {
			// Selecting a recovery rule must not change the trigger threshold.
			trigger := continuousEvidenceJob(1, "pause", 2, false)
			trigger.Config.RecoveryMode = tc.mode
			require.True(t, validContinuousControl(trigger, []int64{trigger.ID - 1, trigger.ID}))
			var prev continuousChain
			for n := 1; n <= max(4, tc.want+1); n++ {
				j := continuousEvidenceJob(n, "pause", 2, true)
				j.Config.RecoveryMode = tc.mode
				report := continuousReportFor(j, true)
				next, valid, why := advanceContinuous(prev, j, 10, 20, report.UpdatedAt, report)
				require.True(t, valid)
				require.Equal(t, min(n, tc.want), next.Streak)
				require.Equal(t, next.Streak, len(next.RunIDs))
				if tc.want == 0 {
					require.Empty(t, why)
					require.False(t, next.matches(j, 10, 20))
					require.False(t, validContinuousControl(j, []int64{j.ID}))
				} else {
					require.True(t, next.matches(j, 10, 20))
				}
				if tc.want > 0 && n >= tc.want {
					require.Equal(t, "threshold_met", why)
					require.Equal(t, candy.DecisionSuggestRestore, next.Decision)
					require.Equal(t, j.ID-int64(tc.want)+1, next.RunIDs[0])
					require.True(t, validContinuousControl(j, next.RunIDs))
					require.False(t, validContinuousControl(j, next.RunIDs[1:]))
				} else {
					require.Equal(t, candy.DecisionNone, next.Decision)
					require.False(t, validContinuousControl(j, next.RunIDs))
				}
				prev = next
			}
		})
	}
}

func TestCandyContinuousRecoveryCustomResets(t *testing.T) {
	var prev continuousChain
	for i := 1; i <= 3; i++ {
		j := continuousEvidenceJob(i, "move", 2, true)
		j.Config.RecoveryMode = "after_4_passes"
		r := continuousReportFor(j, true)
		prev, _, _ = advanceContinuous(prev, j, 10, 20, r.UpdatedAt, r)
	}
	require.Equal(t, 3, prev.Streak)
	require.Equal(t, candy.DecisionNone, prev.Decision)
	for _, tc := range []struct {
		fault string
		want  int
	}{
		{"new threshold", 1}, {"revision", 1}, {"another action", 1},
		{"manual", 0}, {"timeout", 0}, {"wrong answer", 0}, {"repeated problem", 0},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			j := continuousEvidenceJob(4, "move", 2, true)
			j.Config.RecoveryMode = "after_4_passes"
			r := continuousReportFor(j, tc.fault != "wrong answer")
			switch tc.fault {
			case "new threshold":
				j.Config.RecoveryMode = "after_5_passes"
			case "revision":
				j.Version++
			case "another action":
				j.ActionID++
			case "manual":
				j.Config.RecoveryMode = "manual"
			case "timeout":
				r.Rounds[0].ErrorCode = "timeout"
			case "repeated problem":
				r.Rounds[0] = continuousReportFor(continuousEvidenceJob(1, "move", 2, true), true).Rounds[0]
			}
			next, _, _ := advanceContinuous(prev, j, 10, 20, r.UpdatedAt, r)
			require.Equal(t, tc.want, next.Streak)
			require.Equal(t, candy.DecisionNone, next.Decision)
			require.False(t, validContinuousControl(j, next.RunIDs))
		})
	}
}

func TestCandyContinuousNextPassRejectsUnverifiedRecovery(t *testing.T) {
	j := continuousEvidenceJob(1, "move", 3, true)
	j.Config.RecoveryMode = "next_pass"
	for name, change := range map[string]func(*candy.Round){
		"unsent":       func(q *candy.Round) { q.Called = false },
		"uncertain":    func(q *candy.Round) { q.DispatchUncertain = true },
		"wrong answer": func(q *candy.Round) { q.Output = "FINAL_ANSWER: 0" },
		"wrong model":  func(q *candy.Round) { q.Model = "other" },
		"timeout":      func(q *candy.Round) { q.ErrorCode = "timeout" },
		"network":      func(q *candy.Round) { q.ErrorCode = "transport_error" },
		"limited":      func(q *candy.Round) { q.ErrorCode = "rate_limited" },
	} {
		t.Run(name, func(t *testing.T) {
			report := continuousReportFor(j, true)
			change(&report.Rounds[0])
			next, valid, _ := advanceContinuous(continuousChain{}, j, 10, 20, report.UpdatedAt, report)
			require.False(t, valid)
			require.Zero(t, next.Streak)
			require.Equal(t, candy.DecisionNone, next.Decision)
		})
	}
	report := continuousReportFor(j, false)
	next, valid, _ := advanceContinuous(continuousChain{}, j, 10, 20, report.UpdatedAt, report)
	require.True(t, valid)
	require.Zero(t, next.Streak)
	require.Equal(t, candy.DecisionNone, next.Decision)
}
