package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

type CandyMonitorService struct {
	store       CandyMonitorStore
	guard       *CandyMonitorGuard
	probes      *CandyMonitorProbes
	eval        *CandyEvaluationService
	slots       *ConcurrencyService
	capacity    *CandyMonitorCapacityGuard
	mode        string
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	enabled     atomic.Bool
	scanWake    chan bool
	controlWake chan struct{}
}

func NewCandyMonitorService(store CandyMonitorStore, guard *CandyMonitorGuard, probes *CandyMonitorProbes, evaluation *CandyEvaluationService, tests *AccountTestService, slots *ConcurrencyService, groups GroupRepository, cfg *config.Config) *CandyMonitorService {
	mode := config.RunModeStandard
	if cfg.UsesSharedSimpleModePool() {
		mode = "shared"
	} else if cfg.SimpleModeGroupIsolationEnabled() {
		mode = "isolated"
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &CandyMonitorService{store: store, guard: guard, probes: probes, eval: evaluation, slots: slots, mode: mode, cancel: cancel,
		capacity: NewCandyMonitorCapacityGuard(evaluation.accounts, groups, tests, slots, cfg, store)}
	tests.SetCandyMonitorProbes(probes)
	s.start(ctx)
	return s
}

func (s *CandyMonitorService) Stop() {
	if s == nil || s.cancel == nil {
		return
	}
	s.cancel()
	s.wg.Wait()
}

func (s *CandyMonitorService) Execute(ctx context.Context, admin int64, cmd candy.MonitorCommand) (any, error) {
	if admin <= 0 || candy.MonitorRunID(ctx) != 0 {
		return nil, candy.ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !cmd.ValidStartSiteVersion() {
		return nil, candy.ErrInvalid
	}
	switch cmd.Op {
	case "settings", "capabilities":
		return s.settings(ctx, admin)
	case "summaries", "policies", "policy", "runs", "run", "actions", "action":
		return s.store.Read(ctx, admin, cmd)
	case "options":
		return s.continuousOptions(ctx, admin, cmd)
	case "preview", "preview-action":
		plan, err := s.plan(ctx, admin, cmd)
		if err != nil {
			return nil, err
		}
		id, expires, err := s.store.Preview(ctx, admin, plan)
		if err != nil {
			return nil, err
		}
		if plan.Action != nil {
			return &candy.MonitorActionPreview{PreviewID: id, ExpiresAt: expires, Action: *plan.Action}, nil
		}
		if plan.Preview == nil {
			return nil, candy.ErrInvalid
		}
		plan.Preview.PreviewID, plan.Preview.ExpiresAt = id, expires
		return plan.Preview, nil
	}
	if cmd.OperationID == "" {
		return nil, candy.ErrInvalid
	}
	id, found, err := s.store.Replay(ctx, admin, cmd)
	if err != nil {
		return nil, err
	}
	if !found {
		plan, planErr := s.plan(ctx, admin, cmd)
		if planErr == nil {
			id, err = s.store.Apply(ctx, admin, cmd, plan)
			if err == nil && plan.Start && plan.Config.Continuous() {
				// A new observation can run now. Controls may still need the
				// guard heartbeat, so give them the next regular timer tick.
				// The durable DB queue makes coalescing notifications safe.
				select {
				case s.scanWake <- plan.Config.FailureAction == "none":
				default:
				}
				if plan.Config.FailureAction != "none" {
					// The first dispatch still requires all replicas to publish
					// their view of the committed control epoch.
					s.guard.wakeControlRefresh()
				}
			}
			if err == nil && (cmd.StartSiteVersion > 0 || cmd.Start && !s.enabled.Load()) {
				// Re-read the committed site state on the existing control loop.
				// A later emergency stop always wins over this notification.
				select {
				case s.controlWake <- struct{}{}:
				default:
				}
			}
		} else {
			err = planErr
		}
		// A concurrent identical operation may already have consumed the preview
		// or advanced a revision. Resolve only its identity, never repeat a write.
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var replayErr error
			id, found, replayErr = s.store.Replay(ctx, admin, cmd)
			if replayErr != nil || !found {
				return nil, err
			}
		}
	}
	takeover := cmd.Op == "take-over"
	switch cmd.Op {
	case "update-settings", "emergency-stop":
		return s.settings(ctx, admin)
	case "cancel":
		cmd.Op = "run"
	case "delete":
		if id != cmd.ID || id <= 0 || cmd.Version <= 0 || cmd.Version >= 1<<53-1 {
			return nil, candy.ErrConflict
		}
		return &candy.MonitorDeletion{ID: id, Version: cmd.Version + 1, Deleted: true}, nil
	case "save-policy", "enable", "pause", "observe-once", "arm-removal", "disarm-removal":
		cmd.Op = "policy"
	default:
		cmd.Op = "action"
	}
	data, err := s.store.Read(ctx, admin, candy.MonitorCommand{ID: id, Op: cmd.Op})
	if takeover && errors.Is(err, candy.ErrNotFound) {
		return &candy.MonitorAction{ID: id, State: "taken_over", Decision: "none"}, nil
	}
	return data, err
}

func (s *CandyMonitorService) settings(ctx context.Context, admin int64) (*candy.MonitorSettings, error) {
	m, err := s.store.AdminSettings(ctx, admin)
	if err != nil {
		return nil, err
	}
	m.Mode = s.mode
	m.FleetReady = s.guard.FleetReady(ctx)
	if m.Mode != "standard" {
		m.GuardReason = "unsupported_mode"
	} else {
		m.GuardReady, m.GuardReason = s.guard.Ready(ctx, 0)
	}
	return &m, nil
}
func (s *CandyMonitorService) plan(ctx context.Context, admin int64, cmd candy.MonitorCommand) (CandyMonitorPlan, error) {
	p := CandyMonitorPlan{Mode: s.mode}
	if !cmd.ValidStartSiteVersion() {
		return p, candy.ErrInvalid
	}
	switch cmd.Op {
	case "preview", "save-policy":
		if cmd.Config.Continuous() {
			return s.previewContinuous(ctx, admin, cmd)
		}
		if cmd.Start {
			return p, candy.ErrInvalid
		}
		return s.preview(ctx, admin, cmd.Config, cmd.ID, cmd.Version, cmd.StartSiteVersion)
	case "enable", "arm-removal":
		data, err := s.store.Read(ctx, admin, candy.MonitorCommand{Op: "policy", ID: cmd.ID})
		if err != nil {
			return p, err
		}
		policy, ok := data.(*candy.MonitorPolicy)
		if !ok || policy.Version != cmd.Version || policy.Config.Continuous() {
			return p, candy.ErrConflict
		}
		return s.preview(ctx, admin, policy.Config, cmd.ID, cmd.Version, cmd.StartSiteVersion)
	case "preview-action", "authorize-retest", "authorize-restore", "restore", "take-over":
		return s.previewAction(ctx, admin, cmd)
	case "update-settings":
		if cmd.Settings.AllowRemoval {
			ready, _ := s.guard.Ready(ctx, 0)
			p.Checks = []CandyMonitorCheck{{GuardReady: ready}}
		}
	case "delete":
		if cmd.ID <= 0 || cmd.ID > 1<<53-1 || cmd.Version <= 0 || cmd.Version >= 1<<53-1 || cmd.PreviewID != "" {
			return p, candy.ErrInvalid
		}
	case "emergency-stop", "cancel", "pause", "observe-once", "disarm-removal", "revoke-retest", "revoke-restore", "retry-sync":
	default:
		return p, candy.ErrInvalid
	}
	return p, nil
}

func (s *CandyMonitorService) previewAction(ctx context.Context, admin int64, cmd candy.MonitorCommand) (CandyMonitorPlan, error) {
	p := CandyMonitorPlan{Mode: s.mode}
	raw, err := s.store.Read(ctx, admin, candy.MonitorCommand{Op: "action", ID: cmd.ID})
	if err != nil {
		return p, err
	}
	a, ok := raw.(*candy.MonitorAction)
	if !ok || a.ID != cmd.ID || a.AccountID <= 0 || a.GroupID < 0 || a.GroupID == 0 && a.ControlKind != "pause" || cmd.Op != "preview-action" && cmd.Version != a.Version {
		return p, candy.ErrConflict
	}
	snap, err := s.store.Snapshot(ctx, a.GroupID, []int64{a.AccountID}, a.PolicyID)
	if err != nil {
		return p, err
	}
	if len(snap.Checks) != 1 {
		return p, candy.ErrConflict
	}
	p.Action, p.Checks, p.SiteVersion = a, snap.Checks, snap.Site.Version
	c := &p.Checks[0]
	c.RunMode = s.mode
	// A takeover must remain possible after owner loss or dependency failure.
	// Only the private policy owner can obtain a capacity-based authorization.
	if cmd.Op == "preview-action" || cmd.Op == "take-over" {
		return p, nil
	}
	if a.ControlKind != "" {
		return p, candy.ErrConflict
	}
	raw, err = s.store.Read(ctx, admin, candy.MonitorCommand{Op: "policy", ID: a.PolicyID})
	if err != nil {
		return p, err
	}
	policy, ok := raw.(*candy.MonitorPolicy)
	if !ok || policy.Config.GroupID != a.GroupID || !slices.Equal(policy.Config.AccountIDs, []int64{a.AccountID}) {
		return p, candy.ErrConflict
	}
	c.GuardReady, _ = s.guard.Ready(ctx, a.GroupID)
	purpose := "restore"
	if cmd.Op == "authorize-retest" {
		purpose = "retest"
	}
	c.Capacity = s.capacity.Check(ctx, a.GroupID, a.AccountID, policy.Config.Model, policy.Config.Effort, purpose)
	return p, nil
}

func (s *CandyMonitorService) preview(ctx context.Context, admin int64, cfg candy.MonitorConfig, policyID, version, startSiteVersion int64) (CandyMonitorPlan, error) {
	p := CandyMonitorPlan{Mode: s.mode, PolicyID: policyID, Version: version}
	if policyID != 0 {
		raw, err := s.store.Read(ctx, admin, candy.MonitorCommand{Op: "policy", ID: policyID})
		if err != nil {
			return p, err
		}
		policy, ok := raw.(*candy.MonitorPolicy)
		if !ok || policy.Version != version || policy.Config.Continuous() {
			return p, candy.ErrConflict
		}
	} else if version != 0 {
		return p, candy.ErrInvalid
	}
	schedule, err := candy.NewSchedule(cfg)
	if err != nil {
		return p, err
	}
	ids := slices.Clone(cfg.AccountIDs)
	slices.Sort(ids)
	if len(ids) != len(slices.Compact(slices.Clone(ids))) {
		return p, candy.ErrInvalid
	}
	snap, err := s.store.Snapshot(ctx, cfg.GroupID, ids, policyID)
	if err != nil {
		return p, err
	}
	p.Checks, p.SiteVersion = snap.Checks, snap.Site.Version
	if startSiteVersion != 0 {
		// Bind consent to the same snapshot used for eligibility and budgets.
		// An intervening stop or start requires a new administrator decision.
		if snap.Site.Enabled || snap.Site.Version != startSiteVersion {
			return p, candy.ErrConflict
		}
		p.Start = true
	}
	cfg.AccountIDs = make([]int64, len(snap.Checks))
	for i, c := range p.Checks {
		if c.AccountID <= 0 || !c.Bound {
			return p, candy.ErrConflict
		}
		cfg.AccountIDs[i] = c.AccountID
	}
	p.Config = cfg
	simulation, err := schedule.Preview(snap.Site.AsOf, cfg.AccountIDs, snap.Limits)
	if err != nil {
		return p, err
	}
	out := &candy.MonitorPreview{
		Config: cfg, SiteVersion: p.SiteVersion, Planned24h: simulation.Planned24h,
		Available24h: simulation.Available24h, Estimated7d: simulation.Estimated7d, Warnings: []string{"unknown_cost"},
	}
	p.Preview = out
	fleetReady := s.guard.FleetReady(ctx)
	if !fleetReady {
		out.Warnings = append(out.Warnings, "fleet_unconfirmed")
	}
	observe := s.capacity
	if !snap.Site.Enabled {
		out.Warnings = append(out.Warnings, "disabled")
		if fleetReady && observe != nil && s.probes != nil {
			// A private copy for this request only. Enabling authorizes
			// future observations, never immediate dispatch or removal.
			if source, ok := s.probes.store.(interface {
				MonitorPlanOwners(context.Context) []string
			}); ok {
				plan := *observe
				plan.planOwners = source.MonitorPlanOwners(ctx)
				if len(plan.planOwners) == 0 {
					return p, candy.ErrConflict
				}
				observe = &plan
			}
		}
	}
	if simulation.Available24h < simulation.Planned24h {
		out.Warnings = append(out.Warnings, "budget_exhausted")
	}
	ready, why := s.guard.Ready(ctx, cfg.GroupID)
	switch {
	case cfg.GroupID == 0:
		out.RemovalBlock = "group_required"
	case s.mode != "standard":
		out.RemovalBlock = "unsupported_mode"
	case len(cfg.AccountIDs) != 1:
		out.RemovalBlock = "single_target_required"
	case cfg.Mode != "random" || cfg.Rounds != 2 || cfg.IntervalMinutes != 360:
		out.RemovalBlock = "observation_only"
	case simulation.EarliestDecision.IsZero():
		out.RemovalBlock = "window_closed"
	case !cfg.AcceptUnknownCost:
		out.RemovalBlock = "unknown_cost"
	case !snap.Site.Enabled || !snap.Site.AllowRemoval:
		out.RemovalBlock = "disabled"
	case !ready:
		out.RemovalBlock = why
	}
	if !simulation.EarliestDecision.IsZero() {
		out.EarliestDecision = &simulation.EarliestDecision
	}
	accounts, err := s.eval.accounts.GetByIDs(ctx, cfg.AccountIDs)
	if err != nil {
		return p, err
	}
	byID := make(map[int64]*Account, len(accounts))
	for _, a := range accounts {
		if a != nil {
			byID[a.ID] = a
		}
	}
	for i := range p.Checks {
		c := &p.Checks[i]
		id := c.AccountID
		a := byID[id]
		if a == nil {
			return p, candy.ErrNotFound
		}
		c.RunMode, c.GuardReady = s.mode, ready
		opts := s.eval.caller.CandyOptions(ctx, a)
		due := simulation.NextDue[id]
		t := candy.MonitorTarget{AccountID: id, Name: a.Name, Reason: opts.Check(cfg.Model, cfg.Effort), Decision: "none", RemainingGroupIDs: []int64{}, NextDue: &due}
		for _, m := range opts.Models {
			if m.ID == cfg.Model {
				t.UpstreamModel = m.UpstreamModel
				break
			}
		}
		if t.Reason == "" && t.UpstreamModel == "" {
			t.Reason = "unsupported_model"
		}
		if t.Reason == "" {
			c.Capacity = observe.Check(ctx, cfg.GroupID, id, cfg.Model, cfg.Effort, "observe")
			if !c.Capacity.Allowed {
				t.Reason = c.Capacity.Reason
			} else if c.Capacity.UpstreamModel != t.UpstreamModel {
				t.Reason = "config_changed"
			}
		}
		if t.Reason == "" && simulation.FirstStart[id].IsZero() {
			t.Reason = "window_closed"
		}
		t.Eligible = t.Reason == ""
		if t.Eligible {
			out.Eligible++
		}
		if out.RemovalBlock == "" {
			if !t.Eligible {
				out.RemovalBlock = t.Reason
			} else {
				c.Capacity = s.capacity.Check(ctx, cfg.GroupID, id, cfg.Model, cfg.Effort, "remove")
				if !c.Capacity.Allowed {
					out.RemovalBlock = c.Capacity.Reason
				} else if len(c.Capacity.GroupIDs) > 256 {
					out.RemovalBlock = "unsupported_dependency"
				}
			}
		}
		t.RemovalBlock = out.RemovalBlock
		t.RemainingGroupIDs = append(t.RemainingGroupIDs, c.Capacity.RemainingGroupIDs...)
		t.Alternatives = c.Capacity.Alternatives
		if !snap.Site.Enabled {
			// This estimate is never a live claim or a removal authorization.
			c.Capacity = CandyMonitorCapacityResult{}
		}
		out.Targets = append(out.Targets, t)
	}
	return p, nil
}
