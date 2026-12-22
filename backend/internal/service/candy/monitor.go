package candy

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var ErrPolicyInUse = errors.New("monitor policy still has unresolved actions")

// MonitorConfig is the confirmed scope of a revision. Legacy previews freeze
// their account list. A seconds-based group policy follows live membership.
type MonitorConfig struct {
	AccountType       string  `json:"account_type,omitempty"`
	RecoveryMode      string  `json:"recovery_mode,omitempty"`
	IntervalSeconds   int     `json:"interval_seconds,omitempty"`
	FailureAction     string  `json:"failure_action,omitempty"`
	FailureThreshold  int     `json:"failure_threshold,omitempty"`
	TargetGroupID     int64   `json:"target_group_id,omitempty"`
	Name              string  `json:"name"`
	AccountIDs        []int64 `json:"account_ids"`
	GroupID           int64   `json:"group_id"`
	Model             string  `json:"model"`
	Effort            string  `json:"effort"`
	Mode              string  `json:"mode"`
	Rounds            int     `json:"rounds"`
	IntervalMinutes   int     `json:"interval_minutes"`
	WindowMinutes     int     `json:"window_minutes"`
	Timezone          string  `json:"timezone"`
	StartHour         int     `json:"start_hour"`
	EndHour           int     `json:"end_hour"`
	DailyBudget       int     `json:"daily_budget"`
	DurationDays      int     `json:"duration_days"`
	AcceptUnknownCost bool    `json:"accept_unknown_cost"`
}

type MonitorSettings struct {
	// Only administrator-facing reads populate these counts. A nil field
	// stays out of the JSON representation used by command digests.
	VisiblePolicies     *int      `json:"visible_policies,omitempty"`
	EnabledPolicies     *int      `json:"enabled_policies,omitempty"`
	ContinuousUsed      int       `json:"continuous_used,omitempty"`
	ContinuousReserved  int       `json:"continuous_reserved,omitempty"`
	ContinuousUncertain int       `json:"continuous_uncertain,omitempty"`
	Version             int64     `json:"version"`
	Enabled             bool      `json:"enabled"`
	AllowRemoval        bool      `json:"allow_removal"`
	AllowAutoRestore    bool      `json:"allow_auto_restore"`
	DailyBudget         int       `json:"daily_budget"`
	AccountBudget       int       `json:"account_budget"`
	Concurrency         int       `json:"concurrency"`
	Used                int       `json:"used"`
	Reserved            int       `json:"reserved"`
	Uncertain           int       `json:"uncertain"`
	Running             int       `json:"running"`
	Unresolved          int       `json:"unresolved"`
	Mode                string    `json:"mode"`
	FleetReady          bool      `json:"fleet_ready"`
	GuardReady          bool      `json:"guard_ready"`
	GuardReason         string    `json:"guard_reason"`
	AsOf                time.Time `json:"as_of"`
}

type MonitorCommand struct {
	// The second continuous-policy schema can intentionally clear a type
	// filter or a recovery preference. V1 clients omit both fields on edit.
	PolicySchema int `json:",omitempty"`
	// Explicit consent to start a disabled site with one existing legacy
	// policy. Omission preserves the operation digest of older clients.
	StartSiteVersion int64 `json:",omitempty"`
	// Read-only filters must not change persisted operation digests.
	AccountName                  string `json:"-"`
	GroupName                    string `json:"-"`
	PolicyName                   string `json:"-"`
	SummaryView                  string `json:",omitempty"`
	Start                        bool   `json:",omitempty"`
	Op                           string
	ID                           int64
	AccountIDs                   []int64
	AccountID, GroupID, PolicyID int64
	Status                       string
	Page, PageSize               int
	OperationID, PreviewID       string
	Version                      int64
	Config                       MonitorConfig
	Settings                     MonitorSettings
}

func (c MonitorCommand) ValidStartSiteVersion() bool {
	if c.StartSiteVersion == 0 {
		return true
	}
	const maxID = 1<<53 - 1
	return (c.Op == "preview" || c.Op == "enable") && !c.Start && c.PolicySchema == 0 &&
		c.Config.IntervalSeconds == 0 && c.ID > 0 && c.ID <= maxID && c.Version > 0 && c.Version <= maxID &&
		c.StartSiteVersion > 0 && c.StartSiteVersion <= maxID
}

// A name is a literal substring. Numeric names are distinct from IDs, and
// neither filter may silently take precedence over the other.
func (c MonitorCommand) ValidNameFilters() bool {
	valid := func(name string, id int64, max int) bool {
		return name == "" || (id == 0 && utf8.ValidString(name) && strings.TrimSpace(name) != "" &&
			utf8.RuneCountInString(name) <= max && strings.IndexFunc(name, unicode.IsControl) < 0)
	}
	return valid(c.AccountName, c.AccountID, 100) && valid(c.GroupName, c.GroupID, 100) && valid(c.PolicyName, c.PolicyID, 64)
}

type MonitorResult struct {
	RateLimit         *RateLimit `json:"rate_limit,omitempty"`
	Status            string     `json:"status"`
	Reason            string     `json:"reason"`
	At                time.Time  `json:"at"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	Model             string     `json:"model"`
	UpstreamModel     string     `json:"upstream_model"`
	Effort            string     `json:"effort"`
	Planned           int        `json:"planned"`
	Calls             int        `json:"calls"`
	Scored            int        `json:"scored"`
	Correct           int        `json:"correct"`
	Incorrect         int        `json:"incorrect"`
	Failed            int        `json:"failed"`
	Ungradable        int        `json:"ungradable"`
	Cancelled         int        `json:"cancelled"`
	DispatchUncertain int        `json:"dispatch_uncertain"`
	Mode              string     `json:"mode"`
	ReportID          string     `json:"report_id,omitempty"`
	RunID             int64      `json:"run_id,omitempty"`
}

// MonitorTrendPage is a read-only, bounded projection for the accounts table.
// No report contents, policy names or per-round metadata leave this view.
type MonitorTrendPage struct {
	AsOf    time.Time      `json:"as_of"`
	Enabled bool           `json:"enabled"`
	Items   []MonitorTrend `json:"items"`
}

type MonitorTrend struct {
	AccountID      int64    `json:"account_id"`
	RecentRounds   []string `json:"recent_rounds"`
	ManualBusy     bool     `json:"manual_busy"`
	ControlVersion string   `json:"control_version"`
}

type MonitorSummary struct {
	PolicyState   string         `json:"policy_state,omitempty"`
	OnceAttempt   *MonitorResult `json:"once_attempt,omitempty"`
	ControlKind   string         `json:"control_kind,omitempty"`
	TargetGroupID int64          `json:"target_group_id,omitempty"`
	AccountID     int64          `json:"account_id"`
	ManualAttempt *MonitorResult `json:"manual_attempt,omitempty"`
	ManualValid   *MonitorResult `json:"manual_valid,omitempty"`
	LastAttempt   *MonitorResult `json:"last_attempt,omitempty"`
	LastValid     *MonitorResult `json:"last_valid,omitempty"`
	PolicyID      int64          `json:"policy_id,omitempty"`
	GroupID       int64          `json:"group_id,omitempty"`
	PolicyName    string         `json:"policy_name,omitempty"`
	PolicyCount   int            `json:"policy_count"`
	NextDue       *time.Time     `json:"next_due,omitempty"`
	Decision      string         `json:"decision"`
	Streak        int            `json:"streak"`
	Membership    string         `json:"membership"`
	Sync          string         `json:"sync"`
	Reason        string         `json:"reason"`
}

type MonitorSummaries struct {
	AsOf    time.Time        `json:"as_of"`
	Enabled bool             `json:"enabled"`
	Items   []MonitorSummary `json:"items"`
}

type MonitorTarget struct {
	WaitUntil         *time.Time     `json:"wait_until,omitempty"`
	ActionID          int64          `json:"action_id,omitempty"`
	LastAttemptOrigin string         `json:"last_attempt_origin,omitempty"`
	ControlKind       string         `json:"control_kind,omitempty"`
	TargetGroupID     int64          `json:"target_group_id,omitempty"`
	AccountID         int64          `json:"account_id"`
	Name              string         `json:"name"`
	UpstreamModel     string         `json:"upstream_model"`
	Eligible          bool           `json:"eligible"`
	Reason            string         `json:"reason"`
	RemovalBlock      string         `json:"removal_block"`
	RemainingGroupIDs []int64        `json:"remaining_group_ids"`
	Alternatives      int            `json:"alternatives"`
	NextDue           *time.Time     `json:"next_due,omitempty"`
	LastAttempt       *MonitorResult `json:"last_attempt,omitempty"`
	LastValid         *MonitorResult `json:"last_valid,omitempty"`
	Decision          string         `json:"decision"`
	Streak            int            `json:"streak"`
	Membership        string         `json:"membership"`
	Sync              string         `json:"sync"`
}

type MonitorPreview struct {
	SiteVersion         int64           `json:"site_version,omitempty"`
	Members             int             `json:"members"`
	RetestTargets       int             `json:"retest_targets,omitempty"`
	RetestsOutsideScope int             `json:"retests_outside_scope,omitempty"`
	PreviewID           string          `json:"preview_id"`
	ExpiresAt           time.Time       `json:"expires_at"`
	Config              MonitorConfig   `json:"config"`
	Targets             []MonitorTarget `json:"targets"`
	Eligible            int             `json:"eligible"`
	Planned24h          int             `json:"planned_24h"`
	Available24h        int             `json:"available_24h"`
	Estimated7d         int             `json:"estimated_7d"`
	EarliestDecision    *time.Time      `json:"earliest_decision,omitempty"`
	RemovalBlock        string          `json:"removal_block"`
	Warnings            []string        `json:"warnings"`
}

type MonitorPolicy struct {
	GroupName       string          `json:"group_name,omitempty"`
	TargetGroupName string          `json:"target_group_name,omitempty"`
	ID              int64           `json:"id"`
	Version         int64           `json:"version"`
	State           string          `json:"state"`
	Config          MonitorConfig   `json:"config"`
	ExpiresAt       *time.Time      `json:"expires_at,omitempty"`
	RemovalUntil    *time.Time      `json:"removal_until,omitempty"`
	Targets         []MonitorTarget `json:"targets"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type MonitorDeletion struct {
	ID      int64 `json:"id"`
	Version int64 `json:"version"`
	Deleted bool  `json:"deleted"`
}

type MonitorRun struct {
	PolicyDeleted bool   `json:"policy_deleted,omitempty"`
	RecoveryMode  string `json:"recovery_mode,omitempty"`
	AccountName   string `json:"account_name,omitempty"`
	GroupName     string `json:"group_name,omitempty"`
	PolicyVersion int64  `json:"policy_version,omitempty"`

	// Current disposition, only when the original run has a unique owner link.
	ActionID          int64  `json:"action_id,omitempty"`
	ActionState       string `json:"action_state,omitempty"`
	ActionControlKind string `json:"action_control_kind,omitempty"`
	ActionSync        string `json:"action_sync,omitempty"`

	IntervalSeconds  int            `json:"interval_seconds,omitempty"`
	FailureThreshold int            `json:"failure_threshold,omitempty"`
	ID               int64          `json:"id"`
	PolicyID         int64          `json:"policy_id"`
	PolicyName       string         `json:"policy_name"`
	AccountID        int64          `json:"account_id"`
	GroupID          int64          `json:"group_id"`
	Origin           string         `json:"origin"`
	ScheduledFor     time.Time      `json:"scheduled_for"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty"`
	Status           string         `json:"status"`
	Reason           string         `json:"reason"`
	Result           *MonitorResult `json:"result,omitempty"`
	Decision         string         `json:"decision"`
	Streak           int            `json:"streak"`
	RecordedDecision string         `json:"recorded_decision"`
	RecordedStreak   int            `json:"recorded_streak"`
	Report           *Report        `json:"report,omitempty"`
}

type MonitorAction struct {
	PolicyDeleted bool   `json:"policy_deleted,omitempty"`
	RecoveryMode  string `json:"recovery_mode,omitempty"`
	// A continuous disposition with no verifiable revision must not be
	// displayed as a legacy policy with the implicit three-pass threshold.
	RecoveryUnverified bool `json:"recovery_unverified,omitempty"`
	// Only the owner can see that a stored trigger link was withheld.
	TriggerEvidenceIncomplete bool `json:"trigger_evidence_incomplete,omitempty"`

	AccountName       string         `json:"account_name,omitempty"`
	GroupName         string         `json:"group_name,omitempty"`
	TargetGroupName   string         `json:"target_group_name,omitempty"`
	PolicyState       string         `json:"policy_state,omitempty"`
	TargetAdded       *bool          `json:"target_added,omitempty"`
	RecoveryRunIDs    []int64        `json:"recovery_run_ids,omitempty"`
	Projection        string         `json:"projection,omitempty"`
	ControlKind       string         `json:"control_kind,omitempty"`
	TargetGroupID     int64          `json:"target_group_id,omitempty"`
	ID                int64          `json:"id"`
	PolicyID          int64          `json:"policy_id"`
	PolicyName        string         `json:"policy_name"`
	AccountID         int64          `json:"account_id"`
	GroupID           int64          `json:"group_id"`
	Version           int64          `json:"version"`
	State             string         `json:"state"`
	Sync              string         `json:"sync"`
	Reason            string         `json:"reason"`
	OriginalPriority  int            `json:"original_priority"`
	OriginalCreatedAt time.Time      `json:"original_created_at"`
	RemovedAt         time.Time      `json:"removed_at"`
	RestoredAt        *time.Time     `json:"restored_at,omitempty"`
	RetestUntil       *time.Time     `json:"retest_until,omitempty"`
	AutoRestoreUntil  *time.Time     `json:"auto_restore_until,omitempty"`
	StreakExpiresAt   *time.Time     `json:"streak_expires_at,omitempty"`
	Decision          string         `json:"decision"`
	Streak            int            `json:"streak"`
	EvidenceRunIDs    []int64        `json:"evidence_run_ids"`
	RetainedGroupIDs  []int64        `json:"retained_group_ids"`
	CurrentGroupIDs   []int64        `json:"current_group_ids"`
	CanRestore        bool           `json:"can_restore"`
	Events            []MonitorEvent `json:"events,omitempty"`
}

type MonitorActionPreview struct {
	PreviewID string        `json:"preview_id"`
	ExpiresAt time.Time     `json:"expires_at"`
	Action    MonitorAction `json:"action"`
}
type MonitorEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Reason string    `json:"reason"`
}
type MonitorPage[T any] struct {
	Items    []T `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"page_size"`
}
