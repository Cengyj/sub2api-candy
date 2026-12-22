//go:build unit

package candy

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCandyContinuousScopeAndRecoveryModes(t *testing.T) {
	const group = 9
	for _, scope := range []struct {
		action            string
		groupID, targetID int64
		accounts          []int64
	}{
		{"none", group, 0, []int64{}},
		{"pause", group, 0, []int64{}},
		{"move", group, 10, []int64{}},
		{"none", 0, 0, []int64{7}},
		{"pause", 0, 0, []int64{7}},
	} {
		for _, accountType := range []string{"", "oauth", "apikey", "all", "api_key", "OAuth"} {
			for _, recovery := range []struct {
				mode      string
				threshold int
				valid     bool
			}{
				{"", 3, true}, {"three_passes", 3, true}, {"next_pass", 1, true}, {"manual", 0, true},
				{"after_2_passes", 2, true}, {"after_4_passes", 4, true}, {"after_100_passes", 100, true},
				{"unknown", 0, false}, {"NEXT_PASS", 0, false}, {" next_pass", 0, false},
			} {
				cfg := MonitorConfig{
					Name: "patrol", Model: "gpt-6.1-sol", Effort: "medium", Mode: "random", Rounds: 1,
					IntervalSeconds: 120, Timezone: "UTC", AcceptUnknownCost: true, FailureThreshold: 3,
					FailureAction: scope.action, GroupID: scope.groupID, AccountIDs: scope.accounts,
					TargetGroupID: scope.targetID, AccountType: accountType, RecoveryMode: recovery.mode,
				}
				validType := accountType == "" || scope.groupID == group && (accountType == "oauth" || accountType == "apikey")
				validRecovery := recovery.valid && (scope.action != "none" || recovery.mode == "")
				require.Equal(t, validType && validRecovery, cfg.ValidContinuous(), "%+v", cfg)
				if scope.action != "none" {
					require.Equal(t, recovery.threshold, cfg.RecoveryThreshold(), "mode %q", recovery.mode)
				}
			}
		}
	}
}

func TestCandyContinuousQuestionModes(t *testing.T) {
	cfg := MonitorConfig{
		Name: "patrol", Model: ContinuousDefaultModel, Effort: "medium", Rounds: 1,
		IntervalSeconds: 120, Timezone: "UTC", AcceptUnknownCost: true, FailureThreshold: 1,
		FailureAction: "pause", AccountIDs: []int64{7},
	}
	for _, mode := range []string{"random", "fixed", "mixed", "FIXED", "fixed ", "unknown", ""} {
		cfg.Mode = mode
		require.Equal(t, mode == "random" || mode == "fixed", cfg.ValidContinuous(), "mode %q", mode)
	}
	cfg.Mode, cfg.Rounds = "fixed", 2
	require.False(t, cfg.ValidContinuous())
	cfg.Rounds = 1
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		cfg.Effort = effort
		require.True(t, cfg.ValidContinuous(), "effort %q", effort)
	}
	for _, effort := range []string{"", "none", "minimal", "ultra", "High", " high", "high "} {
		cfg.Effort = effort
		require.False(t, cfg.ValidContinuous(), "effort %q", effort)
	}
}

func TestCandyContinuousFixedQuestionEvidence(t *testing.T) {
	const upstream = "gpt-5.4"
	answer := "21"
	r := Round{
		Number: 1, Kind: "fixed", Version: Version, Numbers: Fixed(), Prompt: Prompt(Fixed()),
		Expected: 21, Circles: 9, Stars: 12, Called: true, Status: "correct",
		Output: "FINAL_ANSWER: 21", Answer: &answer, Model: upstream + "-2026-11-02", Effort: "medium",
	}
	digest := VerifiedContinuousTable(r, upstream, "medium")
	require.Len(t, digest, 64)
	require.Empty(t, verifiedTable(r), "legacy random evidence must not accept the fixed question")
	wrong, other := r, "20"
	wrong.Status, wrong.Answer, wrong.Output = "incorrect", &other, "FINAL_ANSWER: 20"
	require.Equal(t, digest, VerifiedContinuousTable(wrong, upstream, "medium"))
	for name, change := range map[string]func(*Round){
		"random label":   func(q *Round) { q.Kind = "random" },
		"mixed label":    func(q *Round) { q.Kind = "mixed" },
		"wrong prompt":   func(q *Round) { q.Prompt += "!" },
		"wrong solution": func(q *Round) { q.Stars++ },
		"wrong expected": func(q *Round) { q.Expected++ },
		"wrong answer":   func(q *Round) { q.Answer = &other },
		"wrong verdict":  func(q *Round) { q.Status = "incorrect" },
		"wrong marker":   func(q *Round) { q.Output = answer },
		"wrong model":    func(q *Round) { q.Model = "other" },
		"wrong effort":   func(q *Round) { q.Effort = "high" },
		"not called":     func(q *Round) { q.Called = false },
		"uncertain":      func(q *Round) { q.DispatchUncertain = true },
		"wrong version":  func(q *Round) { q.Version = "other" },
		"extra round":    func(q *Round) { q.Number = 2 },
		"upstream error": func(q *Round) { q.ErrorCode = "timeout" },
	} {
		changed := r
		change(&changed)
		require.Empty(t, VerifiedContinuousTable(changed, upstream, "medium"), name)
	}
	// A fully consistent random round cannot be relabelled as fixed.
	random := evidenceFixture(1, EvidenceScheduled, 1).Report.Rounds[0]
	random.Effort = "medium"
	require.NotEmpty(t, VerifiedContinuousTable(random, "gpt-5.5", "medium"))
	random.Kind = "fixed"
	require.Empty(t, VerifiedContinuousTable(random, "gpt-5.5", "medium"))
}

func TestCandyContinuousEvidenceEffortMustMatchPolicy(t *testing.T) {
	levels := []string{"low", "medium", "high", "xhigh", "max", "", "ultra", "High", "medium "}
	for _, correct := range []int{0, 1} {
		in := evidenceFixture(1, EvidenceScheduled, correct)
		q := in.Report.Rounds[0]
		for _, expected := range levels {
			for _, echo := range levels {
				q.Effort = echo
				want := expected == echo && (echo == "low" || echo == "medium" || echo == "high" || echo == "xhigh" || echo == "max")
				require.Equal(t, want, VerifiedContinuousTable(q, in.UpstreamModel, expected) != "",
					"expected %q, echoed %q, verdict %s", expected, echo, q.Status)
			}
		}
	}
}

func TestCandyContinuousRecoveryThresholdEncoding(t *testing.T) {
	cfg := MonitorConfig{
		Name: "patrol", Model: "gpt-6.1-sol", Effort: "medium", Mode: "random", Rounds: 1,
		IntervalSeconds: 120, Timezone: "UTC", AcceptUnknownCost: true, FailureThreshold: 3,
		FailureAction: "pause", AccountIDs: []int64{7},
	}
	for n := 1; n <= 100; n++ {
		switch n {
		case 1:
			cfg.RecoveryMode = "next_pass"
		case 3:
			cfg.RecoveryMode = "three_passes"
		default:
			cfg.RecoveryMode = fmt.Sprintf("after_%d_passes", n)
		}
		require.True(t, cfg.ValidContinuous(), "mode %q", cfg.RecoveryMode)
		require.Equal(t, n, cfg.RecoveryThreshold(), "mode %q", cfg.RecoveryMode)
	}
	for _, mode := range []string{
		"after_0_passes", "after_1_passes", "after_3_passes", "after_101_passes",
		"after_02_passes", "after_+2_passes", "after_-2_passes", "after_2.0_passes",
		"after_２_passes", "after__passes", "after_18446744073709551616_passes",
		"after_2_pass", "2_passes", "after_2", " after_2_passes", "after_2_passes\n",
	} {
		cfg.RecoveryMode = mode
		require.False(t, cfg.ValidContinuous(), "mode %q", mode)
		require.Zero(t, cfg.RecoveryThreshold(), "mode %q", mode)
	}
}

func TestCandyContinuousOldApprovalRoundTrip(t *testing.T) {
	// The operation and preview digests both include the marshalled config.
	// A pre-existing approval must keep its exact bytes and its three-pass rule.
	const old = `{"interval_seconds":120,"failure_action":"pause","failure_threshold":3,` +
		`"name":"patrol","account_ids":[],"group_id":9,"model":"gpt-6.1-sol","effort":"medium",` +
		`"mode":"random","rounds":1,"interval_minutes":0,"window_minutes":0,"timezone":"UTC",` +
		`"start_hour":0,"end_hour":0,"daily_budget":0,"duration_days":0,"accept_unknown_cost":true}`
	var cfg MonitorConfig
	require.NoError(t, json.Unmarshal([]byte(old), &cfg))
	require.True(t, cfg.ValidContinuous())
	require.Empty(t, cfg.AccountType)
	require.Empty(t, cfg.RecoveryMode)
	require.Equal(t, 3, cfg.RecoveryThreshold())
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.Equal(t, old, string(data))

	cfg.AccountType, cfg.RecoveryMode = "oauth", "three_passes"
	data, err = json.Marshal(cfg)
	require.NoError(t, err)
	require.Contains(t, string(data), `"account_type":"oauth"`)
	require.Contains(t, string(data), `"recovery_mode":"three_passes"`)
	var explicit MonitorConfig
	require.NoError(t, json.Unmarshal(data, &explicit))
	require.Equal(t, cfg, explicit)
}

func TestCandyLegacyScheduleRejectsContinuousScope(t *testing.T) {
	for _, change := range []func(*MonitorConfig){
		func(c *MonitorConfig) { c.AccountType = "oauth" },
		func(c *MonitorConfig) { c.RecoveryMode = "three_passes" },
		func(c *MonitorConfig) { c.RecoveryMode = "manual" },
		func(c *MonitorConfig) { c.RecoveryMode = "after_2_passes" },
	} {
		cfg := scheduleConfig()
		change(&cfg)
		_, err := NewSchedule(cfg)
		require.ErrorIs(t, err, ErrInvalid, "%+v", cfg)
	}
}
