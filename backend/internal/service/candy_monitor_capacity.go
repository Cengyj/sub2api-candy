package service

import (
	"context"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// CandyMonitorCapacitySource returns aggregates only. The snapshot includes
// other bindings of the accounts. Group zero asks about the entire site, as
// required when the scheduler can ignore bindings in simple mode.
type CandyMonitorCapacitySource interface {
	CandyMonitorCapacitySnapshot(ctx context.Context, groupID int64, accountIDs []int64) (CandyMonitorCapacitySnapshot, error)
}

type CandyMonitorCapacitySnapshot struct {
	AsOf                                 time.Time
	AccountGenerations, GroupGenerations map[int64]int64
	OAuthRowVersions                     map[int64]string `json:"-"`
	DependenciesClear                    bool
	Dedicated                            bool
	HistoryComplete                      bool
	OtherGroupsIdle                      bool
	PeakSlots                            int
	RecentHealthy                        bool
}

// CandyMonitorCapacityResult is a short-lived preflight, never an authorization.
// The writer must recheck all versions, IDs, assignments and scope under lock.
// No upstream identifier, authentication material or raw error escapes.
type CandyMonitorCapacityResult struct {
	Allowed                                            bool
	OpsEnabled                                         bool
	RequireOtherGroupsIdle                             bool `json:"-"`
	Reason                                             string
	CheckedAt                                          time.Time
	AccountGenerations, GroupGenerations               map[int64]int64
	OAuthRowVersions                                   map[int64]string `json:"-"`
	GroupIDs, AccountIDs, RemainingGroupIDs            []int64
	UpstreamModel                                      string
	ModelCount, Alternatives, FreeSlots, RequiredSlots int
}

type CandyMonitorCapacityGuard struct {
	accounts   AccountRepository
	groups     GroupRepository
	tests      *AccountTestService
	slots      *ConcurrencyService
	cfg        *config.Config
	source     CandyMonitorCapacitySource
	planOwners []string
}

// Planning on a stopped site must not publish readiness or start the
// scheduler. Keep all roster, workload, quota and local probe checks. Actual
// claims and dispatches always use the original guard with live readiness.
func (g *CandyMonitorCapacityGuard) availableSlots(ctx context.Context, id int64, limit int) (int, bool) {
	if g.planOwners != nil {
		if p := g.tests.candyMonitorProbes; p == nil || !p.idleForPlan(id) {
			return 0, false
		}
	}
	return g.slots.monitorCapacity(ctx, id, limit, g.planOwners)
}

func NewCandyMonitorCapacityGuard(accounts AccountRepository, groups GroupRepository, tests *AccountTestService, slots *ConcurrencyService, cfg *config.Config, source CandyMonitorCapacitySource) *CandyMonitorCapacityGuard {
	return &CandyMonitorCapacityGuard{accounts: accounts, groups: groups, tests: tests, slots: slots, cfg: cfg, source: source}
}

const (
	candyCapacityMaxAge     = 3 * time.Second
	candyCapacityMaxMembers = 64
	candyCapacityReserve    = 1
)

// Check is called before a probe takes a slot or before an action's database
// transaction. The monitor still has to acquire the ordinary slot atomically.
func (g *CandyMonitorCapacityGuard) Check(ctx context.Context, groupID, accountID int64, model, effort, purpose string) CandyMonitorCapacityResult {
	return g.checkCapacity(ctx, groupID, accountID, model, effort, purpose, false)
}

// CheckHeld refreshes the entire preflight after the caller has reserved
// one ordinary target slot. The caller must still own that reservation.
// All other accounts are assessed at their current, unadjusted load.
func (g *CandyMonitorCapacityGuard) CheckHeld(ctx context.Context, groupID, accountID int64, model, effort, purpose string) CandyMonitorCapacityResult {
	return g.checkCapacity(ctx, groupID, accountID, model, effort, purpose, true)
}

func (g *CandyMonitorCapacityGuard) checkCapacity(ctx context.Context, groupID, accountID int64, model, effort, purpose string, held bool) CandyMonitorCapacityResult {
	result := CandyMonitorCapacityResult{CheckedAt: time.Now().UTC()}
	if ctx == nil || ctx.Err() != nil || g == nil || (g.planOwners != nil && (held || purpose != "observe")) || g.accounts == nil || g.groups == nil || g.cfg == nil || g.tests == nil || g.slots == nil || g.source == nil || groupID < 0 || accountID <= 0 {
		result.Reason = "guard_unavailable"
		return result
	}
	result.OpsEnabled = g.cfg.Ops.Enabled
	check, cancel := context.WithTimeout(ctx, candyCapacityMaxAge)
	defer cancel()
	result.Reason = g.assess(check, groupID, accountID, model, effort, purpose, held, &result)
	if check.Err() != nil || time.Since(result.CheckedAt) > candyCapacityMaxAge {
		result.Reason = "guard_unavailable"
	}
	result.Allowed = result.Reason == ""
	return result
}

func (g *CandyMonitorCapacityGuard) assess(ctx context.Context, gid, id int64, model, effort, purpose string, held bool, out *CandyMonitorCapacityResult) string {
	attached := purpose == "observe" || purpose == "remove"
	if !attached && purpose != "retest" && purpose != "restore" {
		return "guard_unavailable"
	}
	if g.cfg.RunMode != config.RunModeStandard && (g.cfg.RunMode != config.RunModeSimple || purpose != "observe") {
		return "unsupported_mode"
	}
	if gid == 0 && purpose != "observe" {
		return "group_required"
	}

	// An account-only observation can use a uniquely determined direct
	// group to prove spare capacity. Never infer a source for mutations.
	if gid == 0 && !g.cfg.UsesSharedSimpleModePool() {
		a, err := g.accounts.GetByID(ctx, id)
		if err != nil || a == nil || a.ID != id {
			return "guard_unavailable"
		}
		if len(a.GroupIDs) == 1 {
			gid = a.GroupIDs[0]
			if gid <= 0 {
				return "membership_changed"
			}
		}
	}

	// ListByGroup silently skips inactive members. Get the complete relationship
	// set first, then require a matching hydrated account for every ID.
	var group *Group
	ids := []int64{id}
	if gid > 0 {
		members, err := g.groups.GetAccountIDsByGroupIDs(ctx, []int64{gid})
		if err != nil {
			return "guard_unavailable"
		}
		if slices.Contains(members, id) != attached {
			return "membership_changed"
		}
		ids = slices.Clone(members)
		if !attached {
			ids = append(ids, id)
		}
	}
	if len(ids) > candyCapacityMaxMembers {
		return "capacity_unverified"
	}
	slices.Sort(ids)
	if ids[0] <= 0 || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		return "membership_changed"
	}
	out.AccountIDs = ids
	// Capture all generations in the same statement as the traffic and
	// dependency evidence, before interpreting hydrated configuration.
	scope := gid
	if g.cfg.UsesSharedSimpleModePool() {
		scope = 0
	}
	snapshot, err := g.source.CandyMonitorCapacitySnapshot(ctx, scope, ids)
	age := time.Since(snapshot.AsOf)
	if err != nil || snapshot.AsOf.IsZero() || age > candyCapacityMaxAge || age < -time.Second {
		return "guard_unavailable"
	}
	if !candyCapacityGenerationsMatch(ids, snapshot.AccountGenerations) {
		return "membership_changed"
	}
	if gid > 0 {
		members, err := g.groups.GetAccountIDsByGroupIDs(ctx, []int64{gid})
		if err != nil {
			return "guard_unavailable"
		}
		roster := slices.Clone(members)
		if !attached {
			roster = append(roster, id)
		}
		slices.Sort(roster)
		if !slices.Equal(roster, ids) {
			return "membership_changed"
		}
		group, err = g.groups.GetByIDLite(ctx, gid)
		if err != nil || group == nil || group.ID != gid || !group.IsActive() || !group.Hydrated {
			return "guard_unavailable"
		}
	}
	accounts, err := g.accounts.GetByIDs(ctx, ids)
	if err != nil || len(accounts) != len(ids) {
		return "guard_unavailable"
	}
	members := make(map[int64]*Account, len(ids))
	if gid > 0 {
		out.GroupIDs = []int64{gid}
	}
	oauthCount := 0
	for _, a := range accounts {
		if a == nil || members[a.ID] != nil || !slices.Contains(ids, a.ID) || (gid > 0 && a.matchesSchedulingGroup(&gid) != (a.ID != id || attached)) {
			return "membership_changed"
		}
		if a.IsOpenAIOAuth() {
			if snapshot.OAuthRowVersions[a.ID] == "" {
				return "membership_changed"
			}
			oauthCount++
		}
		// Account model helpers cache parsed mappings on the receiver.
		local := *a
		members[a.ID] = &local
		out.GroupIDs = append(out.GroupIDs, a.GroupIDs...)
	}
	slices.Sort(out.GroupIDs)
	out.GroupIDs = slices.Compact(out.GroupIDs)
	if oauthCount != len(snapshot.OAuthRowVersions) || !candyCapacityGenerationsMatch(out.GroupIDs, snapshot.GroupGenerations) {
		return "membership_changed"
	}
	out.OAuthRowVersions = snapshot.OAuthRowVersions
	out.AccountGenerations = snapshot.AccountGenerations
	out.GroupGenerations = snapshot.GroupGenerations
	target := members[id]
	for _, other := range target.GroupIDs {
		if other != gid {
			out.RemainingGroupIDs = append(out.RemainingGroupIDs, other)
		}
	}
	slices.Sort(out.RemainingGroupIDs)
	out.RequireOtherGroupsIdle = purpose == "retest" || purpose == "observe" && len(out.RemainingGroupIDs) > 0
	if purpose != "observe" && len(out.RemainingGroupIDs) == 0 {
		return "last_group"
	}

	// The gateway enforces this client restriction after selection. A
	// direct monitor request must not bypass it, even on a dedicated pool.
	if target.IsCodexCLIOnlyEnabled() {
		return "unsupported_dependency"
	}
	// This is the read-only candy evaluator. Calling the production selector
	// here could change rate-limit state, sessions or scheduling thresholds.
	opts := g.tests.CandyOptions(ctx, target)
	if opts.UnavailableReason != "" {
		return "account_unavailable"
	}
	if reason := opts.Check(model, effort); reason != "" {
		return reason
	}
	for _, m := range opts.Models {
		if m.ID == model {
			out.UpstreamModel = m.UpstreamModel
			break
		}
	}
	if out.UpstreamModel == "" {
		return "unsupported_model"
	}
	if target.Concurrency <= candyCapacityReserve {
		return "account_busy"
	}
	free, healthy := g.availableSlots(ctx, id, target.Concurrency)
	if !healthy || free < 1 || free > target.Concurrency {
		return "account_busy"
	}
	if held {
		// Require both the user's spare slot and a visible occupancy.
		// Credit just our own slot, without changing Redis or the limit.
		if free == target.Concurrency {
			return "account_busy"
		}
		free++
	}
	if candyCapacityAvailable(target, free) <= 0 {
		return "account_busy"
	}

	if !snapshot.DependenciesClear {
		return "unsupported_dependency"
	}
	if !snapshot.RecentHealthy || snapshot.PeakSlots < 0 || snapshot.PeakSlots > 1<<30 || (snapshot.Dedicated && snapshot.PeakSlots != 0) {
		return "capacity_unverified"
	}
	if purpose == "observe" && snapshot.Dedicated {
		return ""
	}
	if group == nil || scope == 0 || !candyCapacityDirectGroup(group, target) {
		return "unsupported_dependency"
	}
	if !candyCapacityRetained(target, model) {
		return "last_group"
	}
	if !snapshot.Dedicated && (!out.OpsEnabled || !snapshot.HistoryComplete) {
		return "capacity_unverified"
	}
	// For a shared target its other groups could be diverted as well. Until
	// each pool has its own proof, their bindings must have neither business keys nor recent traffic.
	if !snapshot.Dedicated && !snapshot.OtherGroupsIdle && out.RequireOtherGroupsIdle {
		return "capacity_unverified"
	}
	if !group.ModelAllowlist.Allows(model) {
		return "unsupported_model"
	}
	profile, ok := g.candyCapacityProfile(ctx, target, group, opts)
	if !ok {
		return "unsupported_dependency"
	}
	out.ModelCount = len(profile.models)
	if purpose == "restore" || purpose == "retest" {
		// Reinsertion consumes no replacement capacity. The caller must still
		// match the exact action, original binding and unchanged intent.
		return ""
	}
	// A probe temporarily occupies one slot, not the whole account. Even
	// so, require other accounts alone to meet the entire peak plus reserve.
	minimum := 2
	if purpose == "observe" {
		minimum = 1
	}
	return g.replacements(ctx, target, group, profile, members, snapshot, minimum, out)
}

func candyCapacityGenerationsMatch(ids []int64, baseline map[int64]int64) bool {
	if baseline == nil || len(baseline) != len(ids) {
		return false
	}
	for _, id := range ids {
		if generation, ok := baseline[id]; !ok || generation < 0 || id <= 0 {
			return false
		}
	}
	return true
}

func candyCapacityAvailable(a *Account, free int) int {
	limit := min(a.EffectiveLoadFactor(), a.Concurrency)
	if limit <= candyCapacityReserve || free < 0 || free > a.Concurrency || a.Concurrency-free > limit/2 {
		return 0
	}
	return max(0, limit-(a.Concurrency-free)-candyCapacityReserve)
}

func candyCapacityDirectGroup(group *Group, a *Account) bool {
	return group != nil && group.Hydrated && group.ID > 0 && group.IsActive() &&
		group.Platform == PlatformOpenAI && group.SubscriptionType == SubscriptionTypeStandard &&
		!group.ProfitControlEnabled && !group.ClaudeCodeOnly &&
		group.FallbackGroupID == nil && group.FallbackGroupIDOnInvalidRequest == nil &&
		!group.ModelRoutingEnabled && len(group.ModelRouting) == 0 &&
		!group.CodexModelsManifestConfig.Enabled && len(group.CodexModelsManifestConfig.AccountIDs) == 0 &&
		!group.AllowLive && !group.AllowImageGeneration && !group.AllowBatchImageGeneration &&
		(!group.RequireOAuthOnly || a.IsOpenAIOAuth()) && (!group.RequirePrivacySet || a.IsPrivacySet())
}

// Require hydrated, unambiguous bindings, including the surviving H. A stale
// ID after soft deletion cannot be used as proof of a valid retained group.
func candyCapacityRetained(a *Account, model string) bool {
	if len(a.AccountGroups) != len(a.GroupIDs) {
		return false
	}
	seen := make(map[int64]bool, len(a.GroupIDs))
	for _, binding := range a.AccountGroups {
		if binding.AccountID != a.ID || seen[binding.GroupID] || !slices.Contains(a.GroupIDs, binding.GroupID) ||
			binding.Group == nil || binding.Group.ID != binding.GroupID || !candyCapacityDirectGroup(binding.Group, a) || !binding.Group.ModelAllowlist.Allows(model) {
			return false
		}
		seen[binding.GroupID] = true
	}
	return true
}
