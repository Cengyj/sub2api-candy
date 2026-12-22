//go:build unit

package candy

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The two tables have 3 + seq circle apples and i + 3 star watermelons.
// Taking four circles and 7+i stars is optimal for both. Keep the expected
// answers in this fixture independent of the production grader and solver.
func evidenceFixture(seq int64, origin string, correct int) EvidenceInput {
	slot := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(seq-1) * 6 * time.Hour)
	in := EvidenceInput{
		AccountID: 8, GroupID: 72, PolicyID: 16, Revision: 5, Sequence: seq, RunID: 50 + seq, ConfigHash: "config-a",
		Model: "gpt-5.4", UpstreamModel: "gpt-5.5", Effort: "high", Origin: origin, Interval: 6 * time.Hour,
		ScheduledFor: slot, WindowEnd: slot.Add(10 * time.Minute), FinishedAt: slot.Add(2 * time.Minute),
	}
	if origin == EvidenceRetest {
		in.ActionID = "original-removal"
	}
	r := &Report{
		ID: fmt.Sprintf("12345678-aaaa-4bbb-8ccc-%012d", seq), AdminID: 96, AccountID: in.AccountID,
		Model: in.Model, UpstreamModel: in.UpstreamModel, Effort: in.Effort, Mode: "random", Planned: 2,
		Status: "completed", CreatedAt: slot.Add(time.Minute), UpdatedAt: in.FinishedAt,
	}
	for i := range 2 {
		numbers := Numbers{3 + int(seq), 3, 3, 3, 3, 3 + i}
		verdict, text := "incorrect", "0"
		if i < correct {
			verdict, text = "correct", strconv.Itoa(11+i)
		}
		r.Rounds = append(r.Rounds, Round{
			Number: i + 1, Kind: "random", Numbers: numbers, Version: Version, Prompt: Prompt(numbers),
			Expected: 11 + i, Circles: 4, Stars: 7 + i, Status: verdict, Called: true,
			Answer: &text, Output: "private explanation\nFINAL_ANSWER: " + text,
			Model: in.UpstreamModel + "-2026-11-02", Effort: in.Effort,
		})
	}
	r.Summarize()
	in.Report = r
	return in
}

func evidenceSequence(n int64, origin string, correct int) Evidence {
	var e Evidence
	for i := int64(1); i <= n; i++ {
		in := evidenceFixture(i, origin, correct)
		e = EvaluateEvidence(e, in, in.FinishedAt)
	}
	return e
}

func TestCandyEvidenceThresholdAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		origin, decision string
		correct          int
	}{
		{EvidenceScheduled, DecisionSuggestRemoval, 0},
		{EvidenceRetest, DecisionSuggestRestore, 2},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			var previous Evidence
			for i := int64(1); i <= 4; i++ {
				in := evidenceFixture(i, tc.origin, tc.correct)
				e := EvaluateEvidence(previous, in, in.FinishedAt)
				require.Equal(t, min(3, int(i)), e.Streak)
				require.Len(t, e.Chain, e.Streak)
				require.Equal(t, i, e.LastAttempt.Sequence)
				require.Equal(t, e.LastAttempt, e.LastValid)
				require.Equal(t, 2, e.LastValid.Scored)
				require.Equal(t, tc.correct, e.LastValid.Correct)
				require.Equal(t, 2-tc.correct, e.LastValid.Incorrect)
				require.Equal(t, "gpt-5.5-2026-11-02", e.LastValid.Model)
				require.Equal(t, in.ScheduledFor.Add(in.Interval), e.LastValid.ExpiresAt)
				if i < 3 {
					require.Equal(t, DecisionNone, e.Decision)
					require.False(t, e.Actionable(in.FinishedAt))
				} else {
					require.Equal(t, i-2, e.Chain[0].Sequence)
					require.Equal(t, 12*time.Hour, e.Chain[2].ScheduledFor.Sub(e.Chain[0].ScheduledFor))
					require.Equal(t, tc.decision, e.Decision)
					require.Equal(t, in.WindowEnd, e.ActionUntil)
					require.True(t, e.Actionable(in.FinishedAt))
					require.True(t, e.Actionable(in.WindowEnd.Add(-time.Nanosecond)))
					require.False(t, e.Actionable(in.FinishedAt.Add(-time.Nanosecond)))
					require.False(t, e.Actionable(in.WindowEnd))
					require.False(t, e.Actionable(e.LastValid.ExpiresAt))
				}
				data, err := json.Marshal(e)
				require.NoError(t, err)
				for _, forbidden := range []string{"private explanation", "FINAL_ANSWER", "袋中", "numbers", "prompt", "output", "answer", "admin_id", "error_code"} {
					require.NotContains(t, string(data), forbidden)
				}
				previous = Evidence{}
				require.NoError(t, json.Unmarshal(data, &previous))
				require.Equal(t, e, previous)
				require.Equal(t, i >= 3, previous.Actionable(in.FinishedAt))
			}
		})
	}
}

func TestCandyEvidenceScheduleAndExpiry(t *testing.T) {
	var e Evidence
	for i := int64(1); i <= 3; i++ {
		in := evidenceFixture(i, EvidenceScheduled, 0)
		in.WindowEnd = in.ScheduledFor.Add(time.Hour)
		in.ScheduledFor = in.ScheduledFor.In(time.FixedZone("display", 8*60*60))
		e = EvaluateEvidence(e, in, in.FinishedAt)
	}
	deadline := e.LastValid.FinishedAt.Add(10 * time.Minute)
	require.Equal(t, deadline, e.ActionUntil)
	require.True(t, e.Actionable(deadline.Add(-time.Nanosecond)))
	require.False(t, e.Actionable(deadline))

	in := evidenceFixture(3, EvidenceScheduled, 0)
	e = EvaluateEvidence(evidenceSequence(2, EvidenceScheduled, 0), in, in.ScheduledFor.Add(in.Interval))
	require.Equal(t, "expired", e.Reason)
	require.Equal(t, int64(3), e.LastValid.Sequence)
	require.Zero(t, e.Streak)
	require.Equal(t, DecisionNone, e.Decision)
	require.False(t, e.Actionable(in.FinishedAt))
}

func TestCandyEvidenceCurrentStreak(t *testing.T) {
	require.False(t, (Evidence{}).HasCurrentStreak(time.Time{}))
	for _, origin := range []string{EvidenceScheduled, EvidenceRetest} {
		t.Run(origin, func(t *testing.T) {
			correct := 0
			if origin == EvidenceRetest {
				correct = 2
			}
			for n := int64(1); n <= 3; n++ {
				e := evidenceSequence(n, origin, correct)
				at := e.LastValid.FinishedAt
				require.False(t, e.HasCurrentStreak(at.Add(-time.Nanosecond)))
				require.True(t, e.HasCurrentStreak(at))
				require.True(t, e.HasCurrentStreak(e.LastValid.ExpiresAt.Add(-time.Nanosecond)))
				require.False(t, e.HasCurrentStreak(e.LastValid.ExpiresAt))
				require.Equal(t, n == 3, e.Fresh(at))
				require.Equal(t, n == 3, e.Actionable(at))
				e.Chain[0].Correct, e.Chain[0].Incorrect = 1, 1
				require.False(t, e.HasCurrentStreak(at))
			}
		})
	}
}

func TestCandyEvidenceFreshRetest(t *testing.T) {
	e := evidenceSequence(3, EvidenceRetest, 2)
	require.False(t, e.Fresh(e.LastValid.FinishedAt.Add(-time.Nanosecond)))
	require.True(t, e.Fresh(e.LastValid.FinishedAt))
	require.False(t, e.Actionable(e.ActionUntil))
	require.True(t, e.Fresh(e.ActionUntil))
	require.True(t, e.Fresh(e.LastValid.ExpiresAt.Add(-time.Nanosecond)))
	require.False(t, e.Fresh(e.LastValid.ExpiresAt))
	require.False(t, evidenceSequence(2, EvidenceRetest, 2).Fresh(e.LastValid.FinishedAt))
	e.Chain[0].Correct = 1
	require.False(t, e.Fresh(e.ActionUntil))
}

func TestCandyEvidenceValidNonCandidates(t *testing.T) {
	for _, origin := range []string{EvidenceScheduled, EvidenceRetest} {
		candidate := 0
		if origin == EvidenceRetest {
			candidate = 2
		}
		prev := evidenceSequence(2, origin, candidate)
		for _, correct := range []int{1, 2 - candidate} {
			in := evidenceFixture(3, origin, correct)
			in.Report.Stats = Stats{Incorrect: 2, Scored: 2} // never trust stale aggregates
			got := EvaluateEvidence(prev, in, in.FinishedAt)
			require.Equal(t, "score_reset", got.Reason)
			require.Zero(t, got.Streak)
			require.Equal(t, correct, got.LastValid.Correct)
			require.Equal(t, 2-correct, got.LastValid.Incorrect)
			require.Equal(t, int64(3), got.LastValid.Sequence)
			require.False(t, got.Actionable(in.FinishedAt))
		}
	}
	var obs Evidence
	for i := int64(1); i <= 3; i++ {
		in := evidenceFixture(i, EvidenceScheduled, 0)
		in.GroupID = 0
		obs = EvaluateEvidence(obs, in, in.FinishedAt)
		require.Equal(t, "observation_only", obs.Reason)
		require.Equal(t, i, obs.LastValid.Sequence)
		require.Zero(t, obs.Streak)
		require.False(t, obs.Actionable(in.FinishedAt))
	}
}

func TestCandyEvidenceBadCycleRetainsPriorTrustedScore(t *testing.T) {
	previous := evidenceSequence(2, EvidenceScheduled, 0)
	cases := []struct {
		name, reason string
		change       func(*EvidenceInput, *Round)
	}{
		{"skipped", "skipped", func(in *EvidenceInput, _ *Round) { in.Report = nil }},
		{"timeout", "failed", func(_ *EvidenceInput, r *Round) { r.Status, r.ErrorCode = "failed", "timeout" }},
		{"format", "ungradable", func(_ *EvidenceInput, r *Round) { r.Status = "ungradable" }},
		{"cancelled", "cancelled", func(in *EvidenceInput, _ *Round) { in.Report.Status = "cancelled" }},
		{"cancelled round", "cancelled", func(_ *EvidenceInput, r *Round) { r.Status = "cancelled" }},
		{"only one", "incomplete", func(in *EvidenceInput, _ *Round) { in.Report.Rounds = in.Report.Rounds[:1] }},
		{"missing", "incomplete", func(in *EvidenceInput, _ *Round) { in.Report.Rounds = nil }},
		{"partial", "incomplete", func(in *EvidenceInput, _ *Round) { in.Report.Status = "expired" }},
		{"extra", "invalid_rounds", func(in *EvidenceInput, r *Round) { in.Report.Rounds = append(in.Report.Rounds, *r) }},
		{"wrong account", "report_mismatch", func(in *EvidenceInput, _ *Round) { in.Report.AccountID++ }},
		{"malformed ID", "report_mismatch", func(in *EvidenceInput, _ *Round) { in.Report.ID = "private explanation" }},
		{"credential error", "invalid_rounds", func(_ *EvidenceInput, r *Round) { r.ErrorCode = "private explanation" }},
		{"no dispatch", "incomplete", func(_ *EvidenceInput, r *Round) { r.Called = false }},
		{"contradictory dispatch", "dispatch_uncertain", func(_ *EvidenceInput, r *Round) { r.DispatchUncertain = true }},
		{"uncertain", "dispatch_uncertain", func(_ *EvidenceInput, r *Round) { r.DispatchUncertain, r.Called = true, false }},
		{"request model", "config_mismatch", func(in *EvidenceInput, _ *Round) { in.Report.Model = "gpt-5.3" }},
		{"mapping", "config_mismatch", func(in *EvidenceInput, _ *Round) { in.Report.UpstreamModel = in.Model }},
		{"requested effort", "config_mismatch", func(in *EvidenceInput, _ *Round) { in.Report.Effort = "low" }},
		{"no echo", "unverified_model", func(_ *EvidenceInput, r *Round) { r.Model = "" }},
		{"foreign echo", "unverified_model", func(in *EvidenceInput, r *Round) { r.Model = in.Model }},
		{"no effort", "unverified_effort", func(_ *EvidenceInput, r *Round) { r.Effort = "" }},
		{"wrong effort", "unverified_effort", func(_ *EvidenceInput, r *Round) { r.Effort = "low" }},
		{"two snapshots", "unverified_model", func(_ *EvidenceInput, r *Round) { r.Model = "gpt-5.5-2026-10-02" }},
		{"base and snapshot", "unverified_model", func(in *EvidenceInput, r *Round) { r.Model = in.UpstreamModel }},
		{"invalid snapshot", "unverified_model", func(in *EvidenceInput, r *Round) {
			r.Model = "gpt-5.5-2026-02-30"
			in.Report.Rounds[0].Model = r.Model
		}},
		{"fixed", "invalid_rounds", func(_ *EvidenceInput, r *Round) { r.Kind = "fixed" }},
		{"fixed table", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Numbers = Fixed() }},
		{"reordered", "invalid_rounds", func(_ *EvidenceInput, r *Round) { r.Number = 1 }},
		{"version", "invalid_rounds", func(_ *EvidenceInput, r *Round) { r.Version = "candy-v2" }},
		{"same table", "duplicate_table", func(in *EvidenceInput, r *Round) { *r = in.Report.Rounds[0]; r.Number = 2 }},
		{"cell too small", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Numbers[0] = 2 }},
		{"cell too large", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Numbers[0] = 15 }},
		{"prompt", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Prompt += "x" }},
		{"solution", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Expected++ }},
		{"allocation", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Stars++ }},
		{"malformed answer", "invalid_result", func(_ *EvidenceInput, r *Round) { *r.Answer = "00" }},
		{"missing answer", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Answer = nil }},
		{"forged verdict", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Status = "correct" }},
		{"output", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Output = "FINAL_ANSWER: 1" }},
		{"oversize", "invalid_result", func(_ *EvidenceInput, r *Round) { r.Output = strings.Repeat("x", maxOutputBytes) + r.Output }},
		{"completed outside window", "outside_window", func(in *EvidenceInput, _ *Round) { in.FinishedAt = in.WindowEnd }},
		{"too early", "outside_window", func(in *EvidenceInput, _ *Round) { in.Report.CreatedAt = in.ScheduledFor.Add(-1) }},
		{"future report", "outside_window", func(in *EvidenceInput, _ *Round) { in.Report.UpdatedAt = in.FinishedAt.Add(1) }},
		{"overlapping windows", "outside_window", func(in *EvidenceInput, _ *Round) { in.WindowEnd = in.ScheduledFor.Add(in.Interval + 1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := evidenceFixture(3, EvidenceScheduled, 0)
			tc.change(&in, &in.Report.Rounds[1])
			e := EvaluateEvidence(previous, in, in.FinishedAt)
			require.Equal(t, tc.reason, e.Reason)
			require.Equal(t, int64(3), e.LastAttempt.Sequence)
			require.Equal(t, previous.LastValid, e.LastValid)
			require.False(t, e.LastValid.ExpiresAt.After(in.FinishedAt))
			require.Zero(t, e.Streak)
			require.Empty(t, e.Chain)
			require.False(t, e.Actionable(in.FinishedAt))
			if tc.name == "timeout" {
				require.Equal(t, 1, e.LastAttempt.Failed)
				require.Equal(t, 2, e.LastAttempt.Completed)
				require.Equal(t, 1, e.LastAttempt.Incorrect)
				require.Equal(t, 1, e.LastAttempt.Scored)
				require.Equal(t, 2, e.LastAttempt.Calls)
			}
			data, err := json.Marshal(e)
			require.NoError(t, err)
			require.NotContains(t, string(data), "private explanation")
			next := evidenceFixture(4, EvidenceScheduled, 0)
			got := EvaluateEvidence(e, next, next.FinishedAt)
			require.Equal(t, 1, got.Streak)
		})
	}
}

func TestCandyEvidenceStrictIdentityAndContinuity(t *testing.T) {
	cases := []struct {
		name   string
		change func(*EvidenceInput)
	}{
		{"account", func(in *EvidenceInput) { in.AccountID++; in.Report.AccountID++ }},
		{"group", func(in *EvidenceInput) { in.GroupID++ }},
		{"policy", func(in *EvidenceInput) { in.PolicyID++ }},
		{"revision", func(in *EvidenceInput) { in.Revision++ }},
		{"capability or authorization", func(in *EvidenceInput) { in.ConfigHash = "config-b" }},
		{"sequence", func(in *EvidenceInput) { in.Sequence++ }},
		{"later slot", func(in *EvidenceInput) {
			in.ScheduledFor = in.ScheduledFor.Add(time.Second)
			in.WindowEnd = in.WindowEnd.Add(time.Second)
		}},
		{"window", func(in *EvidenceInput) { in.WindowEnd = in.WindowEnd.Add(time.Minute) }},
		{"requested model", func(in *EvidenceInput) { in.Model = "gpt-5.5"; in.Report.Model = in.Model }},
		{"effective model", func(in *EvidenceInput) {
			in.UpstreamModel = "gpt-5.4"
			in.Report.UpstreamModel = in.UpstreamModel
			for i := range in.Report.Rounds {
				in.Report.Rounds[i].Model = in.UpstreamModel
			}
		}},
		{"snapshot", func(in *EvidenceInput) {
			for i := range in.Report.Rounds {
				in.Report.Rounds[i].Model = "gpt-5.5-2026-11-03"
			}
		}},
		{"effort", func(in *EvidenceInput) {
			in.Effort, in.Report.Effort = "medium", "medium"
			for i := range in.Report.Rounds {
				in.Report.Rounds[i].Effort = "medium"
			}
		}},
	}
	for _, origin := range []string{EvidenceScheduled, EvidenceRetest} {
		score := 0
		if origin == EvidenceRetest {
			score = 2
		}
		previous := evidenceSequence(2, origin, score)
		for _, tc := range cases {
			t.Run(origin+"/"+tc.name, func(t *testing.T) {
				in := evidenceFixture(3, origin, score)
				tc.change(&in)
				got := EvaluateEvidence(previous, in, in.FinishedAt)
				require.Equal(t, DecisionNone, got.Decision)
				require.Equal(t, 1, got.Streak)
				require.Equal(t, in.Sequence, got.LastValid.Sequence)
				require.False(t, got.Actionable(in.FinishedAt))
			})
		}
	}
}

func TestCandyEvidenceAuthorityAndActionScope(t *testing.T) {
	removed := evidenceSequence(3, EvidenceScheduled, 0)
	in := evidenceFixture(4, EvidenceRetest, 2)
	retest := EvaluateEvidence(removed, in, in.FinishedAt)
	require.Equal(t, "original-removal", retest.Scope.ActionID)
	require.Equal(t, 1, retest.Streak)
	require.Equal(t, DecisionNone, retest.Decision)
	in = evidenceFixture(5, EvidenceRetest, 2)
	in.ActionID = "another-removal"
	retest = EvaluateEvidence(retest, in, in.FinishedAt)
	require.Equal(t, 1, retest.Streak)
	require.Equal(t, "another-removal", retest.Scope.ActionID)

	for _, origin := range []string{EvidenceScheduled, EvidenceRetest} {
		for _, interval := range []time.Duration{time.Hour, 6*time.Hour - time.Nanosecond, 24 * time.Hour} {
			var e Evidence
			for i := int64(1); i <= 3; i++ {
				in := evidenceFixture(i, origin, 0)
				in.Interval = interval
				e = EvaluateEvidence(e, in, in.FinishedAt)
				require.Equal(t, "observation_only", e.Reason)
				require.Zero(t, e.Streak)
				require.NotNil(t, e.LastValid)
				require.False(t, e.Actionable(in.FinishedAt))
			}
		}
	}

	for name, change := range map[string]func(*EvidenceInput){
		"no action":      func(in *EvidenceInput) { in.ActionID = "" },
		"no group":       func(in *EvidenceInput) { in.GroupID = 0 },
		"wrong origin":   func(in *EvidenceInput) { in.Origin = EvidenceScheduled },
		"no fingerprint": func(in *EvidenceInput) { in.ConfigHash = "" },
		"no revision":    func(in *EvidenceInput) { in.Revision = 0 },
		"bad effort":     func(in *EvidenceInput) { in.Effort = "ultra" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := evidenceFixture(1, EvidenceRetest, 2)
			change(&bad)
			got := EvaluateEvidence(Evidence{}, bad, bad.FinishedAt)
			require.Equal(t, "invalid_scope", got.Reason)
			require.Zero(t, got.Streak)
			require.Nil(t, got.LastValid)
			require.False(t, got.Actionable(bad.FinishedAt))
		})
	}

	cancel := evidenceFixture(3, EvidenceScheduled, 0)
	cancel.Invalidated = true
	revoked := EvaluateEvidence(removed, cancel, cancel.FinishedAt)
	require.Equal(t, "invalidated", revoked.Reason)
	require.Nil(t, revoked.LastValid)
	require.Zero(t, revoked.Streak)
	require.False(t, revoked.Actionable(cancel.FinishedAt))
	cancel.Invalidated = false
	require.Equal(t, revoked, EvaluateEvidence(revoked, cancel, cancel.FinishedAt))
}

func TestCandyEvidenceExcludesOtherSourcesAndReplays(t *testing.T) {
	e := evidenceSequence(2, EvidenceScheduled, 0)
	for name, change := range map[string]func(*EvidenceInput){
		"reused run":         func(in *EvidenceInput) { in.RunID = e.LastAttempt.RunID },
		"manual":             func(in *EvidenceInput) { in.Origin = "manual" },
		"observe":            func(in *EvidenceInput) { in.Origin = "observe_once" },
		"fixed":              func(in *EvidenceInput) { in.Report.Mode = "fixed" },
		"mixed":              func(in *EvidenceInput) { in.Report.Mode = "mixed" },
		"one round":          func(in *EvidenceInput) { in.Report.Planned = 1 },
		"duplicate":          func(in *EvidenceInput) { in.Sequence = 2 },
		"same id":            func(in *EvidenceInput) { in.Report.ID = e.LastAttempt.ReportID },
		"duplicate schedule": func(in *EvidenceInput) { in.ScheduledFor = e.LastAttempt.ScheduledFor },
		"older rev":          func(in *EvidenceInput) { in.Revision-- },
		"old sequence":       func(in *EvidenceInput) { in.Sequence = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			in := evidenceFixture(3, EvidenceScheduled, 0)
			change(&in)
			got := EvaluateEvidence(e, in, in.FinishedAt)
			require.Equal(t, e, got)
		})
	}
}

func TestCandyEvidenceNoTableReuseOrSharedChain(t *testing.T) {
	prev := evidenceSequence(2, EvidenceScheduled, 0)
	for _, n := range []int64{1, 2} {
		in := evidenceFixture(3, EvidenceScheduled, 0)
		in.Report.Rounds[1] = evidenceFixture(n, EvidenceScheduled, 0).Report.Rounds[0]
		in.Report.Rounds[1].Number = 2
		got := EvaluateEvidence(prev, in, in.FinishedAt)
		require.Equal(t, "duplicate_table", got.Reason)
		require.Zero(t, got.Streak)
		require.False(t, got.Actionable(in.FinishedAt))
	}
	in := evidenceFixture(3, EvidenceScheduled, 0)
	e := EvaluateEvidence(prev, in, in.FinishedAt)
	e.Chain[0].Sequence++
	require.Equal(t, int64(1), prev.Chain[0].Sequence)
	in.Report.Rounds[0].Model = ""
	require.NotEmpty(t, e.LastValid.Model)
}

func TestCandyEvidenceRejectsDamagedPersistedChain(t *testing.T) {
	for name, damage := range map[string]func(*Evidence){
		"reused run":       func(e *Evidence) { e.Chain[0].RunID = e.Chain[1].RunID },
		"forged counter":   func(e *Evidence) { e.Chain = e.Chain[:1] },
		"reused report":    func(e *Evidence) { e.Chain[0].ReportID = e.Chain[1].ReportID },
		"reused digest":    func(e *Evidence) { e.Chain[0].Tables[0] = e.Chain[2].Tables[1] },
		"gap":              func(e *Evidence) { e.Chain[0].Sequence++ },
		"stale version":    func(e *Evidence) { e.Chain[0].Version = "candy-old" },
		"unknown model":    func(e *Evidence) { e.Chain[1].Model = "" },
		"missed call":      func(e *Evidence) { e.Chain[1].Calls-- },
		"wrong decision":   func(e *Evidence) { e.Decision = DecisionSuggestRestore },
		"invalid deadline": func(e *Evidence) { e.ActionUntil = e.LastValid.ExpiresAt },
		"missing latest":   func(e *Evidence) { e.LastAttempt = nil },
		"expired result":   func(e *Evidence) { e.Chain[0].ExpiresAt = e.Chain[0].WindowEnd },
	} {
		t.Run(name, func(t *testing.T) {
			e := evidenceSequence(3, EvidenceScheduled, 0)
			at := e.LastValid.FinishedAt
			damage(&e)
			require.False(t, e.Actionable(at))
		})
	}
}

func TestCandyEvidenceDelayedWorkerCannotExtendDecision(t *testing.T) {
	var e Evidence
	for i := int64(1); i <= 3; i++ {
		in := evidenceFixture(i, EvidenceScheduled, 0)
		in.WindowEnd = in.ScheduledFor.Add(time.Hour)
		in.FinishedAt = in.Report.UpdatedAt.Add(15 * time.Minute)
		e = EvaluateEvidence(e, in, in.FinishedAt)
	}
	require.Equal(t, DecisionSuggestRemoval, e.Decision)
	require.Equal(t, e.LastValid.ResultAt.Add(10*time.Minute), e.ActionUntil)
	require.False(t, e.Actionable(e.LastValid.FinishedAt))
}

func TestCandyEvidenceDatedOutboundIdentity(t *testing.T) {
	in := evidenceFixture(1, EvidenceScheduled, 0)
	in.UpstreamModel = in.Report.Rounds[0].Model
	in.Report.UpstreamModel = in.UpstreamModel
	verified := EvaluateEvidence(Evidence{}, in, in.FinishedAt)
	require.Equal(t, 1, verified.Streak)
	for i := range in.Report.Rounds {
		in.Report.Rounds[i].Model += "-2026-12-01"
	}
	invalid := EvaluateEvidence(Evidence{}, in, in.FinishedAt)
	require.Equal(t, "unverified_model", invalid.Reason)
	require.Nil(t, invalid.LastValid)
}
