package service

import (
	"context"
	"slices"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// A preview is a bounded local estimate. Its scope is the live group or
// explicit IDs, never just the members that happened to fit on this page.
type CandyContinuousPreviewSource interface {
	ContinuousScope(context.Context, int64, candy.MonitorCommand) (CandyMonitorSnapshot, error)
}

// Share only the two site settings for this preview, including a failed read.
// Load lazily so unavailable or manually overridden targets need no settings.
func candyPreviewOptions(ctx context.Context, caller candyCaller, model string) func(*Account) candy.Options {
	s, ok := caller.(*AccountTestService)
	if !ok {
		return func(a *Account) candy.Options { return caller.CandyOptions(ctx, a) }
	}
	quota := sync.OnceValue(func() *candyQuotaSettings { return s.readCandyQuotaSettings(ctx) })
	return func(a *Account) candy.Options {
		opts, _ := s.candyPreflightWithQuota(ctx, a, model, quota)
		return opts
	}
}

func (s *CandyMonitorService) continuousScope(ctx context.Context, admin int64, cmd candy.MonitorCommand) (CandyMonitorSnapshot, error) {
	cfg := cmd.Config
	source, ok := s.store.(CandyContinuousPreviewSource)
	if !ok || !cfg.ValidContinuous() || cmd.ID < 0 || cmd.Version < 0 || (cmd.ID == 0) != (cmd.Version == 0) ||
		(cfg.FailureAction == "move" && s.mode != "standard") || !slices.IsSorted(cfg.AccountIDs) {
		return CandyMonitorSnapshot{}, candy.ErrInvalid
	}
	return source.ContinuousScope(ctx, admin, cmd)
}

func (s *CandyMonitorService) previewContinuous(ctx context.Context, admin int64, cmd candy.MonitorCommand) (CandyMonitorPlan, error) {
	cfg := cmd.Config
	p := CandyMonitorPlan{Mode: s.mode, Start: cmd.Start, PolicyID: cmd.ID, Version: cmd.Version, Config: cfg}
	snap, err := s.continuousScope(ctx, admin, cmd)
	if err != nil {
		return p, err
	}
	p.Checks, p.SiteVersion = snap.Checks, snap.Site.Version
	every := cfg.IntervalSeconds
	// Paused members are already included. A moved account still receives
	// retests even when the source group has no remaining members.
	total := snap.Members + snap.RetestsOutsideScope
	out := &candy.MonitorPreview{Config: cfg, Targets: []candy.MonitorTarget{}, Members: snap.Members, SiteVersion: snap.Site.Version,
		RetestTargets: snap.RetestTargets, RetestsOutsideScope: snap.RetestsOutsideScope,
		Planned24h: ((86400 + every - 1) / every) * total, Estimated7d: ((604800 + every - 1) / every) * total,
		Warnings: []string{"unknown_cost"}}
	p.Preview = out
	if !s.guard.FleetReady(ctx) {
		out.Warnings = append(out.Warnings, "fleet_unconfirmed")
	}
	err = s.inspectContinuousSample(ctx, cmd, snap, func(t candy.MonitorTarget, _ []string) {
		if t.Reason == "" {
			t.Eligible = true
			out.Eligible++
			if p.Start {
				t.NextDue = &snap.Site.AsOf
			}
		}
		out.Targets = append(out.Targets, t)
	})
	if err != nil {
		return p, err
	}
	// This is only a ceiling for the eligible sample. No worker, slot,
	// credit or future member is reserved by a preview.
	out.Available24h = ((86400 + every - 1) / every) * out.Eligible
	return p, nil
}

// Preview and the read-only effort hints inspect the same bounded sample.
// Only a preview binds the selected effort and can later authorize a save.
func (s *CandyMonitorService) inspectContinuousSample(ctx context.Context, cmd candy.MonitorCommand, snap CandyMonitorSnapshot, visit func(candy.MonitorTarget, []string)) error {
	cfg := cmd.Config
	group, target, err := s.continuousGroups(ctx, cfg)
	if err != nil {
		return err
	}
	if len(snap.Checks) == 0 {
		return nil
	}
	ids := make([]int64, len(snap.Checks))
	for i, c := range snap.Checks {
		ids[i] = c.AccountID
	}
	accounts, err := s.eval.accounts.GetByIDs(ctx, ids)
	if err != nil {
		return err
	}
	byID := make(map[int64]*Account, len(accounts))
	for _, a := range accounts {
		if a != nil {
			byID[a.ID] = a
		}
	}
	options := candyPreviewOptions(ctx, s.eval.caller, cfg.Model)
	for _, id := range ids {
		t := candy.MonitorTarget{AccountID: id, Decision: "none", RemainingGroupIDs: []int64{}, Reason: "account_unavailable"}
		var efforts []string
		account := byID[id]
		if account != nil {
			t.Name = account.Name
		}
		paused := cmd.ID > 0 && cfg.FailureAction == "pause" && slices.Contains(snap.PausedRetestIDs, id)
		if slices.Contains(snap.ManualOverrideIDs, id) {
			t.Reason = "manual_override"
		} else if account != nil && (cfg.AccountType != "" && cfg.AccountType != account.Type ||
			cfg.GroupID > 0 && !account.matchesSchedulingGroup(&cfg.GroupID) || paused && account.Schedulable) {
			// Membership can change between the scope snapshot and GetByIDs.
			// Out-of-group retests are counted separately from this sample.
			t.Reason = "membership_changed"
		} else if account != nil {
			if paused {
				// Mirror continuousCheck only for this policy's own pause.
				local := *account
				local.Schedulable = true
				account = &local
			}
			opts := options(account)
			effort := cfg.Effort
			for _, m := range opts.Models {
				if m.ID == cfg.Model {
					t.UpstreamModel, efforts = m.UpstreamModel, m.Efforts
					if cmd.Op == "options" {
						if i := slices.IndexFunc(efforts, candy.ValidEffort); i >= 0 {
							effort = efforts[i]
						}
					}
					break
				}
			}
			t.Reason = opts.Check(cfg.Model, effort)
			if t.Reason == "" && t.UpstreamModel == "" {
				t.Reason = "unsupported_model"
			}
			if t.Reason == "" && account.IsCodexCLIOnlyEnabled() {
				t.Reason = "unsupported_dependency"
			}
			if t.Reason == "" && group != nil {
				t.Reason = continuousGroupReason(group, target, account, cfg.Model)
			}
			if t.Reason == "" && min(account.Concurrency, account.EffectiveLoadFactor()) < 2 {
				t.Reason = "insufficient_concurrency"
			}
		}
		visit(t, efforts)
	}
	return nil
}
