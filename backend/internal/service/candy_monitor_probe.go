package service

import (
	"context"
	"strconv"
	"sync"
	"time"
)

const (
	candyProbeDeadline  = 100 * time.Millisecond
	candyProbeMaxActive = 256
)

// CandyProbeStore persists a process's busy account markers. Publish is
// synchronous and must not retain the caller's map. An empty owner marks
// only the provided probes and cannot refresh the process-wide lease.
type CandyProbeStore interface {
	Publish(ctx context.Context, owner string, members map[string]int64) bool
	Release(ctx context.Context, accountID int64, member string) error
	Withdraw(ctx context.Context, owner string, uncertain bool) error
	Ready(ctx context.Context, owner string, accountID int64) bool
}

// CandyMonitorProbes tracks the lifetime of ordinary connectivity checks.
// With monitoring off, only the in-process registry is maintained. There is
// no new timer, worker, network round trip or change to ordinary test results.
type CandyMonitorProbes struct {
	store  CandyProbeStore
	owner  string
	runCtx context.Context
	cancel context.CancelFunc

	mu                        sync.Mutex
	active                    map[string]int64
	overflow                  int
	next                      uint64
	enabled, healthy, stopped bool
	quarantinePending         bool
	warmUntil                 time.Time
}

func NewCandyMonitorProbes(store CandyProbeStore) *CandyMonitorProbes {
	ctx, cancel := context.WithCancel(context.Background())
	return &CandyMonitorProbes{store: store, owner: RequestIDPrefix(), active: make(map[string]int64), runCtx: ctx, cancel: cancel}
}

func (s *AccountTestService) SetCandyMonitorProbes(p *CandyMonitorProbes) {
	if s != nil {
		s.candyMonitorProbes = p
	}
}

type candyProbeScope struct {
	probes    *CandyMonitorProbes
	accountID int64
}

// BeginCandyProbe covers result persistence and any normal recovery in the
// outer handler or runner. The shared test method is also safe to call alone.
func (s *AccountTestService) BeginCandyProbe(ctx context.Context, accountID int64) (context.Context, func()) {
	if s == nil || s.candyMonitorProbes == nil || s.candyMonitorProbes.runCtx == nil || accountID <= 0 {
		return ctx, func() {}
	}
	p := s.candyMonitorProbes
	scope := candyProbeScope{p, accountID}
	if ctx.Value(scope) != nil {
		return ctx, func() {}
	}
	return context.WithValue(ctx, scope, true), p.begin(accountID)
}

func (p *CandyMonitorProbes) begin(id int64) func() {
	p.mu.Lock()
	if p.stopped || p.runCtx.Err() != nil {
		p.mu.Unlock()
		return func() {}
	}
	if len(p.active) >= candyProbeMaxActive {
		// Bounded bookkeeping must never become a cap on ordinary tests.
		// No instance can trust this owner again until every untracked probe
		// has returned and one complete heartbeat has been published.
		p.overflow++
		if p.enabled && p.healthy {
			p.withdraw(true)
		}
		p.mu.Unlock()
		return sync.OnceFunc(func() {
			p.mu.Lock()
			p.overflow--
			p.mu.Unlock()
		})
	}
	p.next++
	member := p.owner + ":" + strconv.FormatUint(p.next, 36)
	p.active[member] = id
	enabled := p.enabled
	p.mu.Unlock()
	if enabled {
		ctx, cancel := context.WithTimeout(p.runCtx, candyProbeDeadline)
		if p.store == nil || !p.store.Publish(ctx, "", map[string]int64{member: id}) {
			p.mu.Lock()
			if p.healthy && p.runCtx.Err() == nil {
				p.withdraw(true)
			}
			p.mu.Unlock()
		}
		cancel()
	}
	return sync.OnceFunc(func() {
		p.mu.Lock()
		delete(p.active, member)
		enabled := p.enabled
		p.mu.Unlock()
		if enabled && p.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), candyProbeDeadline)
			defer cancel()
			// Lost releases stay conservative until their short expiration.
			_ = p.store.Release(ctx, id, member)

		}
	})
}

// withdraw requires mu. A timed-out publication leaves its result unknown.
// Use a fresh, bounded deadline so the old lease can be revoked immediately.
// Never remove another owner's lease or any still-active busy members.
func (p *CandyMonitorProbes) withdraw(uncertain bool) {
	p.healthy = false
	p.quarantinePending = p.quarantinePending || uncertain
	if p.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), candyProbeDeadline)
		defer cancel()
		if p.store.Withdraw(ctx, p.owner, p.quarantinePending) == nil {
			p.quarantinePending = false
		}
	}
}

// SetEnabled is called by the monitor's five-second control loop on each
// instance. A stalled loop loses readiness long before any busy member expires.
func (p *CandyMonitorProbes) SetEnabled(enabled bool) {
	if p == nil || p.runCtx == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || p.runCtx.Err() != nil {
		return
	}
	if !enabled {
		if p.enabled {
			p.enabled = false
			p.withdraw(false)
		}
		return
	}
	if !p.enabled {
		// Wait at most one peer control period. Heartbeats must not extend it.
		p.warmUntil = time.Now().Add(5 * time.Second)
	}
	p.enabled = true
	if p.quarantinePending {
		// An outage may have hidden an entire short probe. Republish the
		// hold-off before advertising readiness on a recovered connection.
		p.withdraw(false)
		if p.quarantinePending {
			return
		}
	}
	if p.overflow != 0 {
		p.withdraw(false)
		return
	}
	ctx, cancel := context.WithTimeout(p.runCtx, candyProbeDeadline)
	defer cancel()
	p.healthy = p.store != nil && p.store.Publish(ctx, p.owner, p.active)
	if !p.healthy && p.runCtx.Err() == nil {
		p.withdraw(true)
	}
}

// Ready is advisory. Atomic slot acquisition checks the same owners and busy
// keys, and an acquired monitor rechecks before every new dispatch.
func (p *CandyMonitorProbes) Ready(ctx context.Context, accountID int64) bool {
	if p == nil || p.store == nil || accountID <= 0 || ctx.Err() != nil || !p.locallyReady(accountID) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, candyProbeDeadline)
	defer cancel()
	return p.store.Ready(ctx, p.owner, accountID) && ctx.Err() == nil && p.locallyReady(accountID)
}

// claimReadiness may suggest deferring a claim within its existing window
// during startup. A busy account or a failed probe is never such a hint.
func (p *CandyMonitorProbes) claimReadiness(ctx context.Context, accountID int64) (ready, waiting bool) {
	if p == nil || p.store == nil || accountID <= 0 || ctx.Err() != nil {
		return false, false
	}
	local, until := p.localReadiness(accountID)
	if !local {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, candyProbeDeadline)
	defer cancel()
	if source, ok := p.store.(interface {
		ClaimReadiness(context.Context, string, int64) (bool, bool)
	}); ok && time.Now().Before(until) {
		ready, waiting = source.ClaimReadiness(ctx, p.owner, accountID)
	} else {
		ready = p.store.Ready(ctx, p.owner, accountID)
	}
	if ready == waiting || !p.locallyReady(accountID) || ctx.Err() != nil {
		return false, false
	}
	return ready, waiting && time.Now().Before(until)
}

func (p *CandyMonitorProbes) idleForPlan(accountID int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A failed withdrawal can remain pending while the site is off.
	// Never clear it here. SetEnabled must republish the hold before
	// dispatch readiness, and any existing shared hold blocks planning.
	return !p.stopped && (!p.enabled || (p.healthy && !p.quarantinePending)) && p.idleLocked(accountID)
}

func (p *CandyMonitorProbes) locallyReady(accountID int64) bool {
	ok, _ := p.localReadiness(accountID)
	return ok
}

func (p *CandyMonitorProbes) localReadiness(accountID int64) (bool, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.healthy && p.enabled && !p.stopped && p.idleLocked(accountID), p.warmUntil
}

func (p *CandyMonitorProbes) idleLocked(accountID int64) bool {
	if p.runCtx == nil || p.runCtx.Err() != nil || p.overflow != 0 {
		return false
	}
	for _, id := range p.active {
		if id == accountID {
			return false
		}
	}
	return true
}

func (p *CandyMonitorProbes) Stop() {
	if p == nil || p.cancel == nil {
		return
	}
	p.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	if p.enabled {
		p.enabled = false
		p.withdraw(false)
	}
}
