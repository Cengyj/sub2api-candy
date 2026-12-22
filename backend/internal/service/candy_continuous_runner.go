package service

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// CandyContinuousCheckSource verifies a single live target (or its exact
// outstanding action), without expanding the policy to a fixed account list.
// Both claim and dispatch revalidate these generations transactionally.
type CandyContinuousCheckSource interface {
	ContinuousCheck(context.Context, CandyMonitorJob) (CandyMonitorCheck, error)
}

type candyScanCadence struct {
	next, fastUntil, period, floor time.Time
}

func (c *candyScanCadence) due(now time.Time) bool {
	if !c.period.IsZero() && !now.Before(c.period) {
		c.period, c.next = time.Time{}, time.Time{}
	}
	if now.Before(c.fastUntil) {
		return true
	}
	// Ignore small scheduler jitter on the quarter-second clock.
	if now.Add(time.Second / 8).Before(c.next) {
		return false
	}
	c.next = now.Add(time.Second)
	return true
}

func (c *candyScanCadence) observe(now time.Time, jobs []CandyMonitorJob) {
	for _, j := range jobs {
		if j.Config.IntervalSeconds == 1 {
			c.fastUntil = now.Add(2 * time.Second)
			return
		}
	}
}

const candyScanTick = time.Second / 4

// A tick without a scan can align the existing timer to the next known
// period. In the slower lane this avoids waiting a whole extra second.
func (c *candyScanCadence) nextTick(now time.Time) time.Duration {
	if now.Before(c.period) {
		return min(candyScanTick, c.period.Sub(now))
	}
	return candyScanTick
}

// Align a tick to the next known deadline instead of accumulating timer
// jitter across rounds. Without a deadline the ordinary cadence applies.
// Keep at most one tick of slack. Even adversarial staggered deadlines
// cannot turn this into a loop of arbitrarily short scans.
func (c *candyScanCadence) nextScan(began time.Time) time.Time {
	regular := began.Add(candyScanTick)
	c.floor = c.floor.Add(candyScanTick)
	if c.floor.Before(began) {
		c.floor = began
	}
	if c.period.After(began) && c.period.Before(regular) {
		if c.period.Before(c.floor) {
			return c.floor
		}
		return c.period
	}
	return regular
}

// The time difference is on the database clock. Start the relative delay
// after the response so a preceding row-lock wait cannot wake us early.
// Only the next database read can authorize a due period.
func (c *candyScanCadence) observeBatch(now time.Time, batch CandyMonitorBatch) {
	c.observe(now, batch.Jobs)
	c.period = time.Time{}
	if batch.NextDue.After(batch.AsOf) {
		c.period = now.Add(batch.NextDue.Sub(batch.AsOf))
	}
}

type continuousPhase uint8

const (
	continuousClaim continuousPhase = iota
	continuousHeld
	continuousDecide
)

func continuousPausedRetest(j CandyMonitorJob) bool {
	return j.Config.Continuous() && j.ActionID > 0 && j.Origin == candy.EvidenceRetest && j.Config.FailureAction == "pause"
}

// ValidContinuous validates a periodic job identity before model binding.
func (j CandyMonitorJob) ValidContinuous() bool {
	return j.ID > 0 && j.Sequence > 0 && j.Version > 0 && j.PolicyID > 0 && j.AdminID > 0 && j.AccountID > 0 &&
		j.Config.ValidContinuous() && j.Config.GroupID == j.GroupID &&
		(j.GroupID > 0 || slices.Contains(j.Config.AccountIDs, j.AccountID)) &&
		(j.ActionID == 0 && j.Origin == candy.EvidenceScheduled ||
			j.ActionID > 0 && j.Origin == candy.EvidenceRetest && j.Config.FailureAction != "none")
}

func continuousSnapshotMatches(j CandyMonitorJob, c CandyMonitorCheck) bool {
	capacity := c.Capacity
	if c.AccountID != j.AccountID || c.RunMode != j.RunMode ||
		!slices.Equal(capacity.AccountIDs, []int64{j.AccountID}) ||
		!candyCapacityGenerationsMatch(capacity.AccountIDs, capacity.AccountGenerations) ||
		c.AccountGeneration != capacity.AccountGenerations[j.AccountID] {
		return false
	}
	if j.GroupID == 0 {
		return len(capacity.GroupIDs) == 0 && len(capacity.GroupGenerations) == 0
	}
	moved := j.ActionID > 0 && j.Config.FailureAction == "move"
	groups := []int64{j.GroupID}
	if j.Config.TargetGroupID > 0 {
		groups = append(groups, j.Config.TargetGroupID)
		slices.Sort(groups)
	}
	return c.Bound != moved && slices.Equal(capacity.GroupIDs, groups) &&
		candyCapacityGenerationsMatch(groups, capacity.GroupGenerations) &&
		c.GroupGeneration == capacity.GroupGenerations[j.GroupID]
}

// An explicit selection is a direct account check. A live group policy
// continues to use the source group's model restrictions even on retests
// after a move. Unrelated groups need no idle pool or replacement account.
func (s *CandyMonitorService) continuousSource(ctx context.Context, j CandyMonitorJob, a *Account) string {
	if j.Config.AccountType != "" && a.Type != j.Config.AccountType {
		return "membership_changed"
	}
	if a.IsCodexCLIOnlyEnabled() {
		return "unsupported_dependency"
	}
	if j.GroupID == 0 {
		return ""
	}
	moved := j.ActionID > 0 && j.Config.FailureAction == "move"
	if a.matchesSchedulingGroup(&j.GroupID) == moved ||
		(moved && !a.matchesSchedulingGroup(&j.Config.TargetGroupID)) {
		return "membership_changed"
	}
	source, target, err := s.continuousGroups(ctx, j.Config)
	if err != nil {
		return "guard_unavailable"
	}
	return continuousGroupReason(source, target, a, j.Config.Model)
}

// Load each endpoint once for the preview page and again at each execution
// gate. Never infer a destination from the account's existing memberships.
func (s *CandyMonitorService) continuousGroups(ctx context.Context, cfg candy.MonitorConfig) (*Group, *Group, error) {
	if cfg.GroupID == 0 {
		return nil, nil, nil
	}
	if s.capacity == nil || s.capacity.groups == nil {
		return nil, nil, candy.ErrConflict
	}
	load := func(id int64) (*Group, error) {
		g, err := s.capacity.groups.GetByIDLite(ctx, id)
		if err != nil {
			return nil, err
		}
		if g == nil || !g.Hydrated || g.ID != id || !g.IsActive() || g.Platform != PlatformOpenAI {
			return nil, candy.ErrConflict
		}
		return g, nil
	}
	source, err := load(cfg.GroupID)
	if err != nil || cfg.FailureAction != "move" {
		return source, nil, err
	}
	target, err := load(cfg.TargetGroupID)
	return source, target, err
}

func continuousGroupReason(source, target *Group, a *Account, model string) string {
	if source.RequireOAuthOnly && !a.IsOpenAIOAuth() || source.RequirePrivacySet && !a.IsPrivacySet() {
		return "unsupported_account"
	}
	if !source.ModelAllowlist.Allows(model) {
		return "unsupported_model"
	}
	// Destination admission concerns the account. The patrol always tests
	// the source model, even if the destination serves different models.
	if target != nil {
		if target.RequireOAuthOnly && !a.IsOpenAIOAuth() {
			return "target_requires_oauth"
		}
		if target.RequirePrivacySet && !a.IsPrivacySet() {
			return "target_requires_privacy"
		}
	}
	return ""
}

func (s *CandyMonitorService) continuousCheck(ctx context.Context, j CandyMonitorJob, phase continuousPhase) (CandyMonitorCheck, string) {
	deny := func(reason string) (CandyMonitorCheck, string) {
		return CandyMonitorCheck{AccountID: j.AccountID, RunMode: s.mode,
			Capacity: CandyMonitorCapacityResult{Reason: reason}}, reason
	}
	if !j.ValidContinuous() || phase > continuousDecide ||
		phase != continuousClaim && (j.Token == "" || j.ReportID == "" || j.UpstreamModel == "") ||
		phase == continuousHeld && (candy.MonitorRunID(ctx) != j.ID || CandyMonitorToken(ctx) != j.Token) {
		return deny("invalid_scope")
	}
	if s.mode != j.RunMode || (s.mode != "standard" && s.mode != "shared" && s.mode != "isolated") ||
		(s.mode != "standard" && j.Config.FailureAction == "move") {
		return deny("unsupported_mode")
	}
	source, ok := s.store.(CandyContinuousCheckSource)
	if !ok || s.eval == nil || s.eval.caller == nil || !s.enabled.Load() {
		return deny("guard_unavailable")
	}
	check, stop := context.WithTimeout(ctx, candyCapacityMaxAge)
	defer stop()
	if phase == continuousClaim && s.guard != nil && s.guard.deployment.Replicas > 1 {
		if ready, waiting := s.probes.claimReadiness(check, j.AccountID); !ready {
			c, reason := deny("account_busy")
			c.waitForPeers = waiting
			return c, reason
		}
	} else if !s.probes.Ready(check, j.AccountID) {
		return deny("account_busy")
	}
	c, err := source.ContinuousCheck(check, j)
	if err != nil {
		if errors.Is(err, candy.ErrConflict) {
			return deny("membership_changed")
		}
		return deny("guard_unavailable")
	}
	if !continuousSnapshotMatches(j, c) {
		return deny("membership_changed")
	}
	account, err := s.eval.account(check, j.AccountID, j.AdminID, true)
	if err != nil || account.Schedulable == continuousPausedRetest(j) {
		return deny("account_unavailable")
	}
	if why := s.continuousSource(check, j, account); why != "" {
		return deny(why)
	}
	if account.Concurrency < 2 {
		return deny("insufficient_concurrency")
	}
	capacity := &c.Capacity
	free, healthy := s.slots.CandyMonitorCapacity(check, account.ID, account.Concurrency)
	if !healthy || free < 1 || phase == continuousHeld && free == account.Concurrency {
		return deny("account_busy")
	}
	capacity.FreeSlots = free
	if phase == continuousHeld {
		// Credit only our already-reserved slot for this local calculation.
		free++
	}
	if candyCapacityAvailable(account, free) < 1 {
		return deny("account_busy")
	}
	// Capabilities are local. The actual send additionally needs a bound
	// report, an ordinary slot and a fresh dispatch authorization.
	local := *account
	if continuousPausedRetest(j) {
		local.Schedulable = true
	}
	options := candyOptionsForModel(check, s.eval.caller, &local, j.Config.Model)
	if reason := options.Check(j.Config.Model, j.Config.Effort); reason != "" {
		return deny(reason)
	}
	var upstream string
	for _, model := range options.Models {
		if model.ID == j.Config.Model {
			upstream = model.UpstreamModel
			break
		}
	}
	if upstream == "" || phase != continuousClaim && upstream != j.UpstreamModel {
		return deny("config_changed")
	}
	if age := time.Since(capacity.CheckedAt); check.Err() != nil || age > candyCapacityMaxAge || age < -time.Second || !s.enabled.Load() {
		return deny("guard_unavailable")
	}
	capacity.Allowed, capacity.Reason, capacity.UpstreamModel = true, "", upstream
	return c, ""
}

type candyPauseRetestKey struct{}

type candyPauseRetest struct {
	run, action int64
	report      candy.Key
	token       string
}

func withCandyPauseRetest(ctx context.Context, j CandyMonitorJob) context.Context {
	if !continuousPausedRetest(j) || !j.ValidContinuous() || j.ReportID == "" || j.Token == "" ||
		candy.MonitorRunID(ctx) != j.ID || CandyMonitorToken(ctx) != j.Token {
		return ctx
	}
	return context.WithValue(ctx, candyPauseRetestKey{}, candyPauseRetest{
		run: j.ID, action: j.ActionID, token: j.Token,
		report: candy.Key{ID: j.ReportID, AccountID: j.AccountID, AdminID: j.AdminID},
	})
}

// This is used only while preparing and rechecking the same round. Neither
// the public options API nor the scheduling repository sees a changed flag.
func (s *CandyEvaluationService) evaluationAccount(ctx context.Context, key candy.Key) (*Account, error) {
	permit, _ := ctx.Value(monitorPermitKey{}).(monitorPermit)
	a, err := s.account(ctx, key.AccountID, key.AdminID, permit.continuousMode != "")
	p, paused := ctx.Value(candyPauseRetestKey{}).(candyPauseRetest)
	if err != nil || !paused {
		return a, err
	}
	if a.Schedulable || p.action <= 0 || p.report != key || p.run != candy.MonitorRunID(ctx) ||
		p.token == "" || p.token != CandyMonitorToken(ctx) {
		return nil, candy.ErrUnavailable
	}
	local := *a
	local.Schedulable = true
	return &local, nil
}
