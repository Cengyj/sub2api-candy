package candy

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"time"
)

const (
	EvidenceScheduled = "scheduled"
	EvidenceRetest    = "retest"

	DecisionNone           = "none"
	DecisionSuggestRemoval = "suggest_removal"
	DecisionSuggestRestore = "suggest_restore"

	evidenceCycles   = 3
	evidenceInterval = 6 * time.Hour
)

// EvidenceInput describes a terminal monitor run. Origin, policy identity,
// schedule and the authorization/configuration fingerprint come from the
// monitor ledger. Report is a fully loaded, owner-checked report, nil on a skip.
// Never accept this input from the panel or use it to authorize a dispatch.
type EvidenceInput struct {
	AccountID, GroupID, PolicyID, Revision, Sequence, RunID int64
	Origin, ConfigHash, ActionID                            string
	Model, UpstreamModel, Effort                            string
	ScheduledFor, WindowEnd, FinishedAt                     time.Time
	Interval                                                time.Duration
	Invalidated                                             bool
	Report                                                  *Report `json:"-"`
}

// EvidenceScope pins one comparable series. ConfigHash must also cover the
// owner's authorization, routing, capabilities and membership versions.
// Retests reference one outstanding removal and start a separate series.
type EvidenceScope struct {
	AccountID     int64         `json:"account_id"`
	GroupID       int64         `json:"group_id"`
	PolicyID      int64         `json:"policy_id"`
	Revision      int64         `json:"revision"`
	Origin        string        `json:"origin"`
	ConfigHash    string        `json:"config_hash"`
	ActionID      string        `json:"action_id,omitempty"`
	Model         string        `json:"model"`
	UpstreamModel string        `json:"upstream_model"`
	Effort        string        `json:"effort"`
	Version       string        `json:"version"`
	Interval      time.Duration `json:"interval_ns"`
}

// EvidenceCycle contains a bounded private projection, never prompts, answers,
// output text, headers or upstream error strings. Model and Effort are observed.
type EvidenceCycle struct {
	RunID             int64     `json:"run_id,omitempty"`
	ResultAt          time.Time `json:"result_at,omitzero"`
	Completed         int       `json:"completed"`
	Failed            int       `json:"failed"`
	Cancelled         int       `json:"cancelled"`
	Ungradable        int       `json:"ungradable"`
	ReportID          string    `json:"report_id,omitempty"`
	Sequence          int64     `json:"sequence"`
	ScheduledFor      time.Time `json:"scheduled_for"`
	WindowEnd         time.Time `json:"window_end"`
	FinishedAt        time.Time `json:"finished_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	Planned           int       `json:"planned"`
	Calls             int       `json:"calls"`
	DispatchUncertain int       `json:"dispatch_uncertain"`
	Scored            int       `json:"scored"`
	Correct           int       `json:"correct"`
	Incorrect         int       `json:"incorrect"`
	Model             string    `json:"model,omitempty"`
	Effort            string    `json:"effort,omitempty"`
	Version           string    `json:"version,omitempty"`
	Tables            [2]string `json:"tables"`
}

// Evidence is the private, serializable projection for a single target.
// Chain contains only the latest consecutive candidates (oldest first).
type Evidence struct {
	Scope       EvidenceScope   `json:"scope"`
	LastAttempt *EvidenceCycle  `json:"last_attempt"`
	LastValid   *EvidenceCycle  `json:"last_valid"`
	Chain       []EvidenceCycle `json:"chain"`
	Streak      int             `json:"streak"`
	Decision    string          `json:"decision"`
	Reason      string          `json:"reason"`
	ActionUntil time.Time       `json:"action_until,omitzero"`
}

var (
	evidenceID    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	evidenceToken = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
	tableDigest   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (s EvidenceScope) valid() bool {
	if s.AccountID <= 0 || s.GroupID < 0 || s.PolicyID <= 0 || s.Revision <= 0 ||
		s.Interval <= 0 || s.Version != Version || !evidenceToken.MatchString(s.ConfigHash) ||
		!evidenceToken.MatchString(s.Model) || !evidenceToken.MatchString(s.UpstreamModel) {
		return false
	}
	if !ValidEffort(s.Effort) {
		return false
	}
	return (s.Origin == EvidenceScheduled && s.ActionID == "") ||
		(s.Origin == EvidenceRetest && s.GroupID != 0 && evidenceToken.MatchString(s.ActionID))
}

// EvaluateEvidence applies one event in scheduled order, using the caller's
// database clock. Persistence must condition the write on the same run token
// and revision checked when loading the target. No model or DB access occurs.
func EvaluateEvidence(previous Evidence, in EvidenceInput, now time.Time) Evidence {
	if in.Origin != EvidenceScheduled && in.Origin != EvidenceRetest {
		return previous
	}
	s := EvidenceScope{
		AccountID: in.AccountID, GroupID: in.GroupID, PolicyID: in.PolicyID, Revision: in.Revision,
		Origin: in.Origin, ConfigHash: in.ConfigHash, ActionID: in.ActionID, Model: in.Model,
		UpstreamModel: in.UpstreamModel, Effort: in.Effort, Version: Version, Interval: in.Interval,
	}
	if previous.ignore(s, in) {
		return previous
	}
	next := Evidence{Decision: DecisionNone, Chain: []EvidenceCycle{}}
	if r := in.Report; !in.Invalidated && r != nil && (r.Mode != "random" || r.Planned != 2) {
		// Other observation specifications are displayed separately. They
		// cannot consume a slot or carry a decision to a different scope.
		if previous.Scope == s {
			return previous
		}
		next.Reason = "observation_only"
		return next
	}
	if !s.valid() || in.RunID < 0 || in.Sequence < 1 || in.ScheduledFor.IsZero() {
		next.Reason = "invalid_scope"
		return next
	}
	c := EvidenceCycle{
		RunID: in.RunID, Sequence: in.Sequence, ScheduledFor: in.ScheduledFor.UTC(), WindowEnd: in.WindowEnd.UTC(),
		FinishedAt: in.FinishedAt.UTC(), ExpiresAt: in.ScheduledFor.Add(s.Interval).UTC(), Planned: 2,
	}
	next.Scope, next.LastAttempt = s, &c
	if in.Invalidated {
		next.Reason = "invalidated"
		return next
	}
	if previous.Scope == s && previous.LastValid != nil {
		valid := *previous.LastValid
		next.LastValid = &valid
	}
	if next.Reason = c.inspect(in.Report, s); next.Reason != "" {
		return next
	}
	if !c.inWindow(s.Interval) || now.Before(c.FinishedAt) {
		next.Reason = "outside_window"
		return next
	}
	// A valid score remains visible even when it cannot support an action.
	valid := c
	next.LastValid = &valid
	switch {
	case !now.Before(c.ExpiresAt):
		next.Reason = "expired"
	case s.GroupID == 0 || s.Interval != evidenceInterval:
		next.Reason = "observation_only"
	case !c.candidate(s.Origin):
		next.Reason = "score_reset"
	default:
		next.advance(previous, c)
	}
	return next
}

// A new revision may renumber. Delayed work cannot overwrite the latest
// projection. An explicit revocation may invalidate the current sequence.
func (e Evidence) ignore(s EvidenceScope, in EvidenceInput) bool {
	if e.Scope.PolicyID != s.PolicyID || e.Scope.AccountID != s.AccountID {
		return false
	}
	if e.Scope.Revision != s.Revision {
		return e.Scope.Revision > s.Revision
	}
	last := e.LastAttempt
	if last == nil {
		return false
	}
	if in.Invalidated {
		return in.Sequence < last.Sequence
	}
	return in.Sequence <= last.Sequence || !in.ScheduledFor.After(last.ScheduledFor) ||
		(in.RunID > 0 && last.RunID == in.RunID) ||
		(in.Report != nil && last.ReportID != "" && last.ReportID == in.Report.ID)
}

func (c EvidenceCycle) inWindow(interval time.Duration) bool {
	return c.Sequence > 0 && c.RunID >= 0 && !c.ScheduledFor.IsZero() &&
		!c.ResultAt.Before(c.ScheduledFor) && !c.ResultAt.After(c.FinishedAt) &&
		c.FinishedAt.Before(c.WindowEnd) && !c.WindowEnd.After(c.ExpiresAt) &&
		c.ExpiresAt.Equal(c.ScheduledFor.Add(interval))
}

func (c EvidenceCycle) candidate(origin string) bool {
	return (origin == EvidenceScheduled && c.Incorrect == 2 && c.Correct == 0) ||
		(origin == EvidenceRetest && c.Correct == 2 && c.Incorrect == 0)
}

func (c EvidenceCycle) follows(prev EvidenceCycle) bool {
	return c.Sequence == prev.Sequence+1 && c.ScheduledFor.Equal(prev.ExpiresAt) &&
		c.WindowEnd.Sub(c.ScheduledFor) == prev.WindowEnd.Sub(prev.ScheduledFor) && c.Model == prev.Model
}

func (c EvidenceCycle) overlaps(prev EvidenceCycle) bool {
	return (c.RunID > 0 && c.RunID == prev.RunID) || c.ReportID == prev.ReportID ||
		c.Tables[0] == prev.Tables[0] || c.Tables[0] == prev.Tables[1] ||
		c.Tables[1] == prev.Tables[0] || c.Tables[1] == prev.Tables[1]
}

func (e *Evidence) advance(previous Evidence, c EvidenceCycle) {
	e.Reason = "collecting"
	if previous.Scope == e.Scope && previous.validChain() && c.follows(*previous.LastAttempt) {
		chain := previous.Chain
		if len(chain) == evidenceCycles {
			chain = chain[1:]
		}
		for _, prev := range chain {
			if c.overlaps(prev) {
				e.Reason = "duplicate_table"
				return
			}
		}
		e.Chain = append(e.Chain, chain...)
	}
	e.Chain = append(e.Chain, c)
	e.Streak = len(e.Chain)
	if e.Streak == evidenceCycles {
		e.Decision, e.Reason = e.Scope.suggestion(), "threshold_met"
		e.ActionUntil = c.deadline()
	}
}

func (s EvidenceScope) suggestion() string {
	if s.Origin == EvidenceRetest {
		return DecisionSuggestRestore
	}
	return DecisionSuggestRemoval
}

func (c EvidenceCycle) deadline() time.Time {
	// A delayed worker cannot renew the deadline by replaying finalization.
	limit := c.ResultAt.Add(10 * time.Minute)
	if c.WindowEnd.Before(limit) {
		return c.WindowEnd
	}
	return limit
}

// validChain rechecks persisted evidence before extending it or evaluating a
// recommendation. Neither a streak counter nor a decision string is sufficient.
func (e Evidence) validChain() bool {
	if !e.Scope.valid() || e.Scope.GroupID == 0 || e.Scope.Interval != evidenceInterval ||
		e.Streak < 1 || e.Streak > evidenceCycles ||
		len(e.Chain) != e.Streak || e.LastAttempt == nil || e.LastValid == nil ||
		*e.LastAttempt != *e.LastValid || *e.LastValid != e.Chain[e.Streak-1] {
		return false
	}
	if e.Streak == evidenceCycles {
		if e.Decision != e.Scope.suggestion() || e.Reason != "threshold_met" || !e.ActionUntil.Equal(e.LastValid.deadline()) {
			return false
		}
	} else if e.Decision != DecisionNone || e.Reason != "collecting" || !e.ActionUntil.IsZero() {
		return false
	}
	for i, c := range e.Chain {
		reader := responseReader{model: e.Scope.UpstreamModel}
		if !c.inWindow(e.Scope.Interval) || !evidenceID.MatchString(c.ReportID) ||
			c.Planned != 2 || c.Scored != 2 || c.Calls != 2 || c.Completed != 2 || c.DispatchUncertain != 0 ||
			c.Failed != 0 || c.Cancelled != 0 || c.Ungradable != 0 ||
			!c.candidate(e.Scope.Origin) || !reader.observeModel(c.Model) ||
			c.Version != e.Scope.Version || c.Effort != e.Scope.Effort ||
			!tableDigest.MatchString(c.Tables[0]) || !tableDigest.MatchString(c.Tables[1]) ||
			c.Tables[0] == c.Tables[1] || (i > 0 && !c.follows(e.Chain[i-1])) {
			return false
		}
		for _, prev := range e.Chain[:i] {
			if c.overlaps(prev) {
				return false
			}
		}
	}
	return true
}

// HasCurrentStreak checks whether the count is still safe to display, even
// while gathering evidence. A partial count never authorizes an action.
func (e Evidence) HasCurrentStreak(now time.Time) bool {
	return e.validChain() && !now.Before(e.LastValid.FinishedAt) && now.Before(e.LastValid.ExpiresAt)
}

// Fresh rechecks all three cycles and the current evidence period. A manual
// restore may use this check only for the same authorized retest and action.
func (e Evidence) Fresh(now time.Time) bool {
	return e.Streak == evidenceCycles && e.HasCurrentStreak(now)
}

// Actionable additionally requires the short automatic action window.
// Authorization, membership, capacity, protections and one-time consumption
// are separate checks for both manual and automatic actions.
func (e Evidence) Actionable(now time.Time) bool {
	return e.Fresh(now) && now.Before(e.ActionUntil)
}

// inspect projects the mathematical denominator even on a technical failure.
// Only fully verified pairs may become the latest trusted result.
func (c *EvidenceCycle) inspect(report *Report, s EvidenceScope) string {
	if report == nil {
		return "skipped"
	}
	if report.AccountID != s.AccountID || !evidenceID.MatchString(report.ID) {
		return "report_mismatch"
	}
	c.ReportID, c.ResultAt = report.ID, report.UpdatedAt.UTC()
	if len(report.Rounds) > c.Planned {
		return "invalid_rounds"
	}
	var stats Stats
	for i := range report.Rounds {
		round := report.Rounds[i]
		if round.DispatchUncertain {
			round.Called = false // a contradictory dispatch marker cannot count as confirmed
		}
		stats.add(&round)
	}
	c.Calls, c.DispatchUncertain = stats.Calls, stats.DispatchUncertain
	c.Scored, c.Correct, c.Incorrect = stats.Scored, stats.Correct, stats.Incorrect
	c.Completed, c.Failed, c.Ungradable, c.Cancelled = stats.Completed, stats.Failed, stats.Ungradable, stats.Cancelled
	switch {
	case report.Model != s.Model || report.UpstreamModel != s.UpstreamModel || report.Effort != s.Effort:
		return "config_mismatch"
	case c.DispatchUncertain != 0:
		return "dispatch_uncertain"
	case report.Status == "cancelled" || stats.Cancelled > 0:
		return "cancelled"
	case stats.Failed > 0:
		return "failed"
	case stats.Ungradable > 0:
		return "ungradable"
	case report.Status != "completed" || c.Calls != 2 || c.Scored != 2:
		return "incomplete"
	case report.CreatedAt.Before(c.ScheduledFor) || report.UpdatedAt.Before(report.CreatedAt) || report.UpdatedAt.After(c.FinishedAt):
		return "outside_window"
	}
	var tables [2]string
	for i, round := range report.Rounds {
		if round.Number != i+1 || round.Kind != "random" || round.Version != s.Version || round.ErrorCode != "" {
			return "invalid_rounds"
		}
		reader := responseReader{model: s.UpstreamModel}
		if !reader.observeModel(round.Model) || round.Model != report.Rounds[0].Model {
			return "unverified_model"
		}
		if round.Effort != s.Effort {
			return "unverified_effort"
		}
		if tables[i] = verifiedTable(round); tables[i] == "" {
			return "invalid_result"
		}
	}
	if tables[0] == tables[1] {
		return "duplicate_table"
	}
	c.Model, c.Effort, c.Version, c.Tables = report.Rounds[0].Model, report.Rounds[0].Effort, s.Version, tables
	return ""
}

// Random evidence must never reuse the known fixed question, including on
// legacy paired evaluations.
func verifiedTable(r Round) string {
	if r.Kind != "random" || r.Numbers == Fixed() {
		return ""
	}
	return verifiedAnswerDigest(r)
}

// Recompute the grade from the stored answer, never from aggregate percentages.
// A digest identifies a table without persisting a second copy of the question.
func verifiedAnswerDigest(r Round) string {
	if r.Answer == nil || len(r.Output) > maxOutputBytes {
		return ""
	}
	var cells [6]byte
	for i, n := range r.Numbers {
		if n < 3 || n > 14 {
			return ""
		}
		cells[i] = byte(n)
	}
	expected, circles, stars := Solve(r.Numbers)
	if r.Expected != expected || r.Circles != circles || r.Stars != stars || r.Prompt != Prompt(r.Numbers) {
		return ""
	}
	verdict, answer := Grade(r.Output, expected)
	if answer == nil || verdict != r.Status || strconv.FormatInt(*answer, 10) != *r.Answer {
		return ""
	}
	sum := sha256.Sum256(cells[:])
	return hex.EncodeToString(sum[:])
}
