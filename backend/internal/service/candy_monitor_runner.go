package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

func monitorFailure(ctx context.Context, op string, err error) {
	if err != nil && ctx.Err() == nil && !errors.Is(err, candy.ErrConflict) && !errors.Is(err, candy.ErrNotFound) {
		// Do not log SQL values, responses, credentials or operation IDs.
		slog.Warn("candy monitor operation unavailable", "operation", op)
	}
}

func (s *CandyMonitorService) start(ctx context.Context) {
	// Do not couple readiness publication to a slow model, a slow maintenance
	// cycle, or even an individual capacity preflight.
	loop := func(interval time.Duration, wake <-chan struct{}, step func(context.Context)) {
		s.wg.Go(func() {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for ctx.Err() == nil {
				step(ctx)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-wake:
				}
			}
		})
	}
	s.scanWake = make(chan bool, 1)
	s.controlWake = make(chan struct{}, 1)
	loop(5*time.Second, s.controlWake, func(parent context.Context) {
		check, done := context.WithTimeout(parent, 2*time.Second)
		defer done()
		site, err := s.store.Settings(check, false)
		active := err == nil && site.Enabled && check.Err() == nil && s.guard.FleetReady(check)
		s.probes.SetEnabled(active)
		s.enabled.Store(active)
	})
	loop(time.Minute, nil, func(parent context.Context) {
		work, done := context.WithTimeout(parent, 10*time.Second)
		defer done()
		monitorFailure(parent, "maintenance", s.store.Maintain(work))
	})
	loop(10*time.Second, nil, func(parent context.Context) {
		work, done := context.WithTimeout(parent, 5*time.Second)
		defer done()
		monitorFailure(parent, "recovery", s.store.Recover(work))
	})
	s.wg.Go(func() { s.schedule(ctx) })
}

func (s *CandyMonitorService) precheck(ctx context.Context, j CandyMonitorJob) (CandyMonitorCheck, string) {
	c := CandyMonitorCheck{AccountID: j.AccountID, RunMode: s.mode}
	if j.Reason != "" && j.Reason != "budget_exhausted" && j.Reason != "cluster_busy" {
		return c, j.Reason
	}
	if j.RunMode != s.mode {
		return c, "config_changed"
	}
	if j.Config.Continuous() {
		return s.continuousCheck(ctx, j, continuousClaim)
	}
	if !s.enabled.Load() || !s.probes.Ready(ctx, j.AccountID) {
		return c, "account_busy"
	}
	purpose := "observe"
	if j.Origin == candy.EvidenceRetest {
		purpose = "retest"
	}
	c.Capacity = s.capacity.Check(ctx, j.GroupID, j.AccountID, j.Config.Model, j.Config.Effort, purpose)
	if !c.Capacity.Allowed {
		return c, c.Capacity.Reason
	}
	if c.Capacity.UpstreamModel != j.UpstreamModel {
		return c, "config_changed"
	}
	c.AccountGeneration = c.Capacity.AccountGenerations[j.AccountID]
	c.GroupGeneration = c.Capacity.GroupGenerations[j.GroupID]
	return c, ""
}

// executeJob reports whether Complete confirmed release of this job's lease.
func (s *CandyMonitorService) executeJob(parent context.Context, j CandyMonitorJob) bool {
	ctx, cancel := context.WithDeadline(candy.WithMonitorRun(parent, j.ID), j.WindowEnd)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pulse, stop := context.WithTimeout(ctx, 3*time.Second)
				err := s.store.Heartbeat(pulse, j, true)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	reason := s.runRounds(ctx, j)
	cancel()
	<-done
	// Keep final accounting independent of the client and shutdown signal.
	finish, end := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	decide, err := s.store.Complete(finish, j, reason)
	end()
	if err != nil {
		if parent.Err() == nil && errors.Is(err, candy.ErrConflict) {
			// This is an accounting failure, not a routine lost claim.
			slog.Warn("candy monitor settlement awaiting lease recovery")
		} else {
			monitorFailure(parent, "complete", err)
		}
		return false
	}
	if !decide || parent.Err() != nil || !s.enabled.Load() {
		return true
	}
	act, stop := context.WithTimeout(parent, 6*time.Second)
	defer stop()
	if j.Config.Continuous() {
		ready := s.guard.FleetReady(act)
		c := CandyMonitorCheck{AccountID: j.AccountID, RunMode: s.mode}
		if ready {
			c, _ = s.continuousCheck(act, j, continuousDecide)
		}
		c.GuardReady = ready
		err = s.store.Decide(act, j, c)
		monitorFailure(parent, "decision", err)
		if err == nil && ready && c.Capacity.Allowed && j.Config.FailureAction != "none" {
			s.guard.wakeControlRefresh()
		}
		return true
	}
	purpose := "remove"
	if j.Origin == candy.EvidenceRetest {
		purpose = "restore"
	}
	ready, _ := s.guard.Ready(act, j.GroupID)
	c := CandyMonitorCheck{AccountID: j.AccountID, RunMode: s.mode, GuardReady: ready}
	if ready && s.probes.Ready(act, j.AccountID) {
		c.Capacity = s.capacity.Check(act, j.GroupID, j.AccountID, j.Config.Model, j.Config.Effort, purpose)
		c.AccountGeneration = c.Capacity.AccountGenerations[j.AccountID]
		c.GroupGeneration = c.Capacity.GroupGenerations[j.GroupID]
	}
	monitorFailure(parent, "decision", s.store.Decide(act, j, c))
	return true
}

func (s *CandyMonitorService) runRounds(ctx context.Context, j CandyMonitorJob) string {
	key := candy.Key{ID: j.ReportID, AccountID: j.AccountID, AdminID: j.AdminID}
	for n := 1; n <= j.Config.Rounds; n++ {
		if ctx.Err() != nil {
			return "interrupted"
		}
		if n > 1 {
			if _, why := s.precheck(ctx, j); why != "" {
				return why
			}
		}
		account, err := s.eval.account(ctx, j.AccountID, j.AdminID, j.Config.Continuous())
		if err != nil {
			return "account_unavailable"
		}
		permit := monitorPermit{token: j.Token, held: func(c context.Context) CandyMonitorCapacityResult {
			if j.Config.Continuous() {
				check, _ := s.continuousCheck(c, j, continuousHeld)
				return check.Capacity
			}
			purpose := "observe"
			if j.Origin == candy.EvidenceRetest {
				purpose = "retest"
			}
			return s.capacity.CheckHeld(c, j.GroupID, j.AccountID, j.Config.Model, j.Config.Effort, purpose)
		}, ready: func(c context.Context) bool {
			if !s.enabled.Load() || !s.probes.Ready(c, j.AccountID) {
				return false
			}
			free, healthy := s.slots.CandyMonitorCapacity(c, j.AccountID, account.Concurrency)
			if !healthy || free < 1 || account.Concurrency-free >= min(account.Concurrency, account.EffectiveLoadFactor()) {
				return false
			}
			// Only the last pre-send check carries a verified held slot.
			// Ordinary demand may have grown while arming. Reapply the
			// admission reserve using this same Redis sample.
			if j.Config.Continuous() && CandyMonitorDispatchCapacity(c).Allowed && candyCapacityAvailable(account, free+1) < 1 {
				return false
			}
			return s.store.Heartbeat(c, j, false) == nil
		}}
		if j.Config.Continuous() {
			permit.continuousMode, permit.continuousEffort = j.Config.Mode, j.Config.Effort
		}
		work := context.WithValue(ctx, monitorPermitKey{}, permit)
		if continuousPausedRetest(j) {
			work = withCandyPauseRetest(work, j)
		}
		report, err := s.eval.RunRound(work, key, n)
		if err != nil || report == nil || len(report.Rounds) != n {
			return "interrupted"
		}
		r := report.Rounds[n-1]
		if r.DispatchUncertain {
			return "dispatch_uncertain"
		}
		if !r.Called || r.Status == "failed" || r.Status == "cancelled" || r.Status == "running" {
			if r.ErrorCode == "concurrency_unavailable" {
				return "account_busy"
			}
			return "failed"
		}
	}
	return ""
}
