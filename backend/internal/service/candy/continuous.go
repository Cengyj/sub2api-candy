package candy

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// IntervalSeconds distinguishes live membership from the finite, versioned
// account snapshot that legacy policies were authorized to inspect.
func (c MonitorConfig) Continuous() bool { return c.IntervalSeconds > 0 }

const (
	ContinuousMaxInterval      = 7 * 24 * 60 * 60
	ContinuousMaxThreshold     = 100
	ContinuousRestoreThreshold = 3
	ContinuousDefaultModel     = "gpt-6.1-sol"
	ContinuousDefaultSeconds   = 120
	ContinuousDefaultThreshold = 1
)

type ContinuousEvidence struct {
	RunIDs            []int64   `json:"run_ids"`
	LastSequence      int64     `json:"last_sequence"`
	Streak            int       `json:"streak"`
	Decision          string    `json:"decision"`
	AccountGeneration int64     `json:"account_generation"`
	GroupGeneration   int64     `json:"group_generation"`
	Version           int64     `json:"version"`
	AccountID         int64     `json:"account_id"`
	PolicyID          int64     `json:"policy_id"`
	GroupID           int64     `json:"group_id"`
	ActionID          int64     `json:"action_id"`
	UpstreamModel     string    `json:"upstream_model"`
	ObservedModel     string    `json:"observed_model"`
	ExpiresAt         time.Time `json:"expires_at"`
	ScheduledFor      time.Time `json:"scheduled_for"`
}

var continuousModelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// Keep a single spelling for each signed recovery mode. Approvals issued
// before the field existed retain their three-pass rule.
func parseRecoveryMode(mode string) (int, bool) {
	switch mode {
	case "", "three_passes":
		return ContinuousRestoreThreshold, true
	case "next_pass":
		return 1, true
	case "manual":
		return 0, true
	}
	rest, hasPrefix := strings.CutPrefix(mode, "after_")
	digits, hasSuffix := strings.CutSuffix(rest, "_passes")
	if !hasPrefix || !hasSuffix {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 2 || n == ContinuousRestoreThreshold || n > ContinuousMaxThreshold || strconv.Itoa(n) != digits {
		return 0, false
	}
	return n, true
}

// RecoveryThreshold returns zero for manual or unknown modes so neither
// can authorize an automatic restoration.
func (c MonitorConfig) RecoveryThreshold() int {
	n, _ := parseRecoveryMode(c.RecoveryMode)
	return n
}

// A dynamic source never silently expands an explicit account list. Neither
// mode accepts a destination for a policy that cannot move accounts.
func (c MonitorConfig) ValidContinuous() bool {
	const maxID int64 = 1<<53 - 1
	if c.AccountType != "" && (c.GroupID == 0 || c.AccountType != "oauth" && c.AccountType != "apikey") {
		return false
	}
	if _, ok := parseRecoveryMode(c.RecoveryMode); !ok || c.FailureAction == "none" && c.RecoveryMode != "" {
		return false
	}
	if !c.Continuous() || c.IntervalSeconds > ContinuousMaxInterval ||
		c.FailureThreshold < 1 || c.FailureThreshold > ContinuousMaxThreshold ||
		c.GroupID < 0 || c.GroupID > maxID || c.TargetGroupID < 0 || c.TargetGroupID > maxID ||
		(c.GroupID == 0) == (len(c.AccountIDs) == 0) || c.AccountIDs == nil || len(c.AccountIDs) > 100 ||
		!continuousModelPattern.MatchString(c.Model) || !ValidEffort(c.Effort) ||
		(c.Mode != "random" && c.Mode != "fixed") || c.Rounds != 1 ||
		c.IntervalMinutes != 0 || c.WindowMinutes != 0 || c.StartHour != 0 || c.EndHour != 0 ||
		c.DurationDays != 0 || c.DailyBudget != 0 || c.Timezone != "UTC" ||
		!c.AcceptUnknownCost || strings.TrimSpace(c.Name) == "" || utf8.RuneCountInString(c.Name) > 64 ||
		strings.IndexFunc(c.Name, unicode.IsControl) >= 0 {
		return false
	}
	seen := make(map[int64]bool, len(c.AccountIDs))
	for _, id := range c.AccountIDs {
		if id < 1 || id > maxID || seen[id] {
			return false
		}
		seen[id] = true
	}
	switch c.FailureAction {
	case "none", "pause":
		return c.TargetGroupID == 0
	case "move":
		return c.GroupID > 0 && c.TargetGroupID > 0 && c.GroupID != c.TargetGroupID
	default:
		return false
	}
}

// VerifiedContinuousTable checks the question and both policy-bound echoes.
// The caller also binds the round kind to the report and the policy.
func VerifiedContinuousTable(r Round, upstreamModel, expectedEffort string) string {
	if r.Number != 1 || r.Version != Version || !ValidEffort(expectedEffort) ||
		r.Effort != expectedEffort || !MatchesObservedModel(upstreamModel, r.Model) ||
		!r.Called || r.DispatchUncertain || r.ErrorCode != "" {
		return ""
	}
	if r.Kind == "fixed" {
		if r.Numbers != Fixed() {
			return ""
		}
		return verifiedAnswerDigest(r)
	}
	return verifiedTable(r)
}
