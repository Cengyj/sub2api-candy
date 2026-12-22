//go:build unit || integration

package repository

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func continuousEvidenceJob(n int, action string, threshold int, retest bool) service.CandyMonitorJob {
	cfg := candy.MonitorConfig{
		Name: "live", AccountIDs: []int64{}, GroupID: 20, Model: candy.ContinuousDefaultModel,
		Effort: "medium", Mode: "random", Rounds: 1, Timezone: "UTC", AcceptUnknownCost: true,
		IntervalSeconds: 120, FailureThreshold: threshold, FailureAction: action,
	}
	if action == "move" {
		cfg.TargetGroupID = 21
	}
	at := time.Date(2026, 9, 1, 0, 2*n, 0, 0, time.UTC)
	j := service.CandyMonitorJob{
		ID: int64(n + 100), Sequence: int64(n), Config: cfg, Version: 1, PolicyID: 10,
		AccountID: 30, AdminID: 40, GroupID: cfg.GroupID, ReportID: uuid.NewString(),
		Origin: candy.EvidenceScheduled, UpstreamModel: cfg.Model, RunMode: "standard",
		ScheduledFor: at, WindowEnd: at.Add(4 * time.Minute),
	}
	if retest {
		j.ActionID, j.Origin = 44, candy.EvidenceRetest
	}
	return j
}

func continuousReportFor(j service.CandyMonitorJob, correct bool) *candy.Report {
	n := int(j.Sequence)
	numbers := candy.Numbers{3 + n%12, 3 + n/12%12, 4, 8, 7, 3}
	if j.Config.Mode == "fixed" {
		numbers = candy.Fixed()
	}
	expected, circles, stars := candy.Solve(numbers)
	status, answer := "incorrect", "0"
	if correct {
		status, answer = "correct", strconv.Itoa(expected)
	}
	r := &candy.Report{
		ID: j.ReportID, AccountID: j.AccountID, AdminID: j.AdminID, Model: j.Config.Model, UpstreamModel: j.UpstreamModel,
		Effort: j.Config.Effort, Planned: 1, Status: "completed", Mode: j.Config.Mode,
		CreatedAt: j.ScheduledFor, UpdatedAt: j.ScheduledFor.Add(2 * time.Second),
		Rounds: []candy.Round{{
			Number: 1, Kind: j.Config.Mode, Version: candy.Version, Called: true, Model: j.UpstreamModel, Effort: j.Config.Effort,
			Numbers: numbers, Prompt: candy.Prompt(numbers), Expected: expected, Circles: circles, Stars: stars,
			Status: status, Answer: &answer, Output: "FINAL_ANSWER: " + answer,
		}},
	}
	r.Summarize()
	return r
}

func TestCandyContinuousEvidenceThresholds(t *testing.T) {
	for _, tc := range []struct {
		action                string
		retest                bool
		configured, threshold int
		decision              string
	}{
		{"none", false, 2, 2, candy.DecisionNone},
		{"pause", false, 1, 1, candy.DecisionSuggestRemoval},
		{"move", false, 3, 3, candy.DecisionSuggestRemoval},
		{"pause", false, 100, 100, candy.DecisionSuggestRemoval},
		{"move", true, 1, 3, candy.DecisionSuggestRestore},
		{"pause", true, 99, 3, candy.DecisionSuggestRestore},
	} {
		t.Run(tc.action+"_"+strconv.Itoa(tc.configured), func(t *testing.T) {
			var e continuousChain
			for n := 1; n <= tc.threshold+1; n++ {
				j := continuousEvidenceJob(n, tc.action, tc.configured, tc.retest)
				if tc.action == "pause" {
					j.GroupID, j.Config.GroupID, j.Config.AccountIDs = 0, 0, []int64{j.AccountID}
				}
				r := continuousReportFor(j, tc.retest)
				// The second response arrives after the previous display expiry.
				end := r.UpdatedAt.Add(time.Duration(n%5) * time.Second)
				next, valid, reason := advanceContinuous(e, j, 12, 13, end, r)
				require.True(t, valid)
				require.True(t, next.matches(j, 12, 13))
				require.Equal(t, min(n, tc.threshold), next.Streak)
				require.Equal(t, j.ID, next.RunIDs[next.Streak-1])
				require.True(t, next.ExpiresAt.Equal(end.Add(120*time.Second)))
				if n < tc.threshold {
					require.Equal(t, candy.DecisionNone, next.Decision)
					require.Equal(t, "collecting", reason)
				} else {
					require.Equal(t, tc.decision, next.Decision)
					require.Equal(t, "threshold_met", reason)
				}
				data, err := json.Marshal(next)
				require.NoError(t, err)
				require.NotContains(t, string(data), "FINAL_ANSWER")
				require.NotContains(t, string(data), "prompt")
				e = continuousChain{}
				require.NoError(t, json.Unmarshal(data, &e))
			}
		})
	}
}

func TestCandyContinuousEvidenceFixedReports(t *testing.T) {
	for _, retest := range []bool{false, true} {
		var e continuousChain
		var firstID string
		for n := 1; n <= 3; n++ {
			j := continuousEvidenceJob(n, "pause", 3, retest)
			j.Config.Mode = "fixed"
			if n == 1 {
				firstID = j.ReportID
			} else {
				reused := j
				reused.ReportID = firstID
				r := continuousReportFor(reused, retest)
				reset, valid, reason := advanceContinuous(e, reused, 1, 2, r.UpdatedAt, r)
				require.True(t, valid)
				require.Equal(t, "duplicate_table", reason)
				require.Zero(t, reset.Streak)
			}
			r := continuousReportFor(j, retest)
			next, valid, _ := advanceContinuous(e, j, 1, 2, r.UpdatedAt, r)
			require.True(t, valid)
			require.True(t, next.matches(j, 1, 2))
			require.Equal(t, n, next.Streak)
			require.NotContains(t, e.Tables, next.Tables[n-1])
			e = next
		}
		// Changing the question mode alone invalidates the prior chain.
		j := continuousEvidenceJob(4, "pause", 3, retest)
		_, decision := continuousThreshold(j)
		require.Equal(t, decision, e.Decision)
		r := continuousReportFor(j, retest)
		reset, valid, reason := advanceContinuous(e, j, 1, 2, r.UpdatedAt, r)
		require.True(t, valid)
		require.Equal(t, "collecting", reason)
		require.Equal(t, 1, reset.Streak)
	}
}

func TestCandyContinuousEvidenceQuestionMismatch(t *testing.T) {
	for _, mode := range []string{"fixed", "random"} {
		j := continuousEvidenceJob(1, "pause", 1, false)
		j.Config.Mode = mode
		other := j
		if mode == "fixed" {
			other.Config.Mode = "random"
		} else {
			other.Config.Mode = "fixed"
		}
		for _, mismatch := range []string{"report", "round", "question"} {
			t.Run(mode+"_"+mismatch, func(t *testing.T) {
				r := continuousReportFor(other, false)
				if mismatch != "report" {
					r.Mode = mode
				}
				if mismatch == "question" {
					// Correctly scored question from the opposite mode, relabelled.
					r.Rounds[0].Kind = mode
				}
				e, valid, _ := advanceContinuous(continuousChain{}, j, 1, 2, r.UpdatedAt, r)
				require.False(t, valid)
				require.Zero(t, e.Streak)
				require.Equal(t, candy.DecisionNone, e.Decision)
			})
		}
	}
}

func TestCandyContinuousEvidenceInvalidRoundBreaksStreak(t *testing.T) {
	prevJob := continuousEvidenceJob(1, "pause", 2, false)
	r := continuousReportFor(prevJob, false)
	prev, valid, _ := advanceContinuous(continuousChain{}, prevJob, 0, 1, r.UpdatedAt, r)
	require.True(t, valid)
	for name, change := range map[string]func(*candy.Report, *candy.Round){
		"owner":            func(r *candy.Report, _ *candy.Round) { r.AdminID++ },
		"other report":     func(r *candy.Report, _ *candy.Round) { r.ID = uuid.NewString() },
		"other account":    func(r *candy.Report, _ *candy.Round) { r.AccountID++ },
		"cancel":           func(r *candy.Report, _ *candy.Round) { r.Status = "cancelled" },
		"wrong model":      func(r *candy.Report, _ *candy.Round) { r.UpstreamModel = "other" },
		"extra round":      func(r *candy.Report, q *candy.Round) { r.Rounds = append(r.Rounds, *q) },
		"before due":       func(r *candy.Report, _ *candy.Round) { r.CreatedAt = r.CreatedAt.Add(-time.Second) },
		"uncertain":        func(_ *candy.Report, q *candy.Round) { q.DispatchUncertain = true },
		"unsent":           func(_ *candy.Report, q *candy.Round) { q.Called = false },
		"fixed":            func(_ *candy.Report, q *candy.Round) { q.Kind = "fixed" },
		"stale version":    func(_ *candy.Report, q *candy.Round) { q.Version = "old" },
		"missing echo":     func(_ *candy.Report, q *candy.Round) { q.Model = "" },
		"invalid snapshot": func(_ *candy.Report, q *candy.Round) { q.Model += "-2026-13-32" },
		"missing effort":   func(_ *candy.Report, q *candy.Round) { q.Effort = "" },
		"timeout":          func(_ *candy.Report, q *candy.Round) { q.ErrorCode = "timeout" },
		"network":          func(_ *candy.Report, q *candy.Round) { q.ErrorCode = "transport_error" },
		"rate limit":       func(_ *candy.Report, q *candy.Round) { q.ErrorCode = "rate_limited" },
		"failed":           func(_ *candy.Report, q *candy.Round) { q.Status = "failed" },
		"ungradable":       func(_ *candy.Report, q *candy.Round) { q.Status = "ungradable" },
		"forged output":    func(_ *candy.Report, q *candy.Round) { q.Output = "FINAL_ANSWER: 2" },
		"forged grade":     func(_ *candy.Report, q *candy.Round) { q.Status = "correct" },
		"forged problem":   func(_ *candy.Report, q *candy.Round) { q.Prompt = "other" },
		"forged solution":  func(_ *candy.Report, q *candy.Round) { q.Expected++ },
	} {
		t.Run(name, func(t *testing.T) {
			j := continuousEvidenceJob(2, "pause", 2, false)
			r := continuousReportFor(j, false)
			change(r, &r.Rounds[0])
			// Deliberately leave cached percentages looking actionable.
			e, valid, _ := advanceContinuous(prev, j, 0, 1, r.UpdatedAt, r)
			require.False(t, valid)
			require.Zero(t, e.Streak)
			require.Equal(t, candy.DecisionNone, e.Decision)
		})
	}
}

func TestCandyContinuousEvidenceBreaks(t *testing.T) {
	for _, retest := range []bool{true, false} {
		j := continuousEvidenceJob(1, "move", 3, retest)
		r := continuousReportFor(j, retest)
		prev, valid, _ := advanceContinuous(continuousChain{}, j, 0, 1, r.UpdatedAt, r)
		require.True(t, valid)
		for _, why := range []string{"account generation", "policy revision", "new anchor", "gap", "snapshot", "configuration", "mapping", "duplicate", "opposite", "corrupt"} {
			t.Run(why, func(t *testing.T) {
				j := continuousEvidenceJob(2, "move", 3, retest)
				saved, gen := prev, int64(0)
				switch why {
				case "account generation":
					gen++
				case "policy revision":
					j.Version++
				case "new anchor":
					j.ScheduledFor = j.ScheduledFor.Add(time.Second)
				case "gap":
					j.Sequence++
				case "configuration":
					j.Config.FailureThreshold++
				case "mapping":
					j.UpstreamModel = "other"
				case "corrupt":
					saved.Streak = 77
				}
				rr := continuousReportFor(j, retest != (why == "opposite"))
				if why == "duplicate" {
					rr.Rounds[0] = r.Rounds[0]
				}
				if why == "snapshot" {
					rr.Rounds[0].Model += "-2026-01-01"
				}
				e, valid, _ := advanceContinuous(saved, j, gen, 1, rr.UpdatedAt, rr)
				require.True(t, valid)
				require.Equal(t, candy.DecisionNone, e.Decision)
				if why == "duplicate" || why == "opposite" {
					require.Zero(t, e.Streak)
				} else {
					require.Equal(t, 1, e.Streak)
				}
			})
		}
	}
}

func TestCandyContinuousEvidencePhase(t *testing.T) {
	at := time.Date(2026, 12, 20, 16, 25, 0, 123456000, time.UTC)
	for _, tc := range []struct{ elapsed, want time.Duration }{
		{0, time.Second},
		{time.Second - time.Microsecond, time.Second},
		{time.Second, 2 * time.Second},
		{3 * time.Second, 4 * time.Second},
		{3*time.Second + time.Microsecond, 4 * time.Second},
		{4*time.Second - time.Microsecond, 4 * time.Second},
	} {
		require.True(t, continuousNextAfter(at, at.Add(tc.elapsed), time.Second).Equal(at.Add(tc.want)))
	}
	require.True(t, continuousNextAfter(at, at.Add(-time.Microsecond), time.Second).IsZero())
	require.True(t, continuousNextAfter(at, at.Add(time.Hour), time.Second).IsZero())
	require.True(t, continuousNextAfter(at, at, 0).IsZero())
	for _, retest := range []bool{false, true} {
		var e continuousChain
		for n := 1; n <= 3; n++ {
			j := continuousEvidenceJob(n, "pause", 3, retest)
			j.Config.IntervalSeconds = 1
			j.ScheduledFor = at.Add(time.Duration(n-1) * 4 * time.Second)
			j.WindowEnd = j.ScheduledFor.Add(time.Second + candy.ScheduleRoundDuration - time.Microsecond)
			r := continuousReportFor(j, retest)
			r.UpdatedAt = j.ScheduledFor.Add(3 * time.Second)
			next, valid, _ := advanceContinuous(e, j, 2, 3, r.UpdatedAt, r)
			require.True(t, valid)
			require.Equal(t, n, next.Streak)
			if n == 3 {
				_, decision := continuousThreshold(j)
				require.Equal(t, decision, next.Decision)
			}
			if n == 2 {
				// A skipped free tick, an overlap, and a subsecond phase
				// change cannot be explained by the previous response.
				for _, offset := range []time.Duration{time.Second, -time.Second, time.Microsecond} {
					other := j
					other.ScheduledFor = other.ScheduledFor.Add(offset)
					rr := continuousReportFor(other, retest)
					reset, ok, _ := advanceContinuous(e, other, 2, 3, rr.UpdatedAt, rr)
					require.True(t, ok)
					require.Equal(t, 1, reset.Streak)
				}
				r.CreatedAt = j.ScheduledFor.Add(time.Second)
				reset, ok, _ := advanceContinuous(e, j, 2, 3, r.UpdatedAt, r)
				require.False(t, ok, "dispatch after the original claim window")
				require.Zero(t, reset.Streak)
			}
			e = next
		}
	}
}
