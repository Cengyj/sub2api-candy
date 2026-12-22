package service

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// Deployment settings come exclusively from the startup environment. An operator
// must confirm that every traffic-bearing replica runs this admission protocol,
// including old persistent connections. A heartbeat cannot discover old binaries.
type CandyGuardInstance struct {
	ID       string
	RunMode  string
	GroupIDs []int64
	Replicas int
	Attested bool

	// Populated per heartbeat. The store must publish the new local filter
	// before acknowledging enrollment in the fleet transaction.
	ControlEpoch    int64
	PublishControls func(epoch int64, ids, affected []int64) bool
	ControlSyncDue  func()
}

type candyControlSet struct {
	epoch int64
	ids   []int64
}

type CandyGuardSync struct {
	ActionID, Revision, AccountID, GroupID int64
	Attempt                                int
	Affected                               []int64
	Control                                bool
	AccountGeneration                      int64
}

type CandyMonitorGuardStore interface {
	RegisterGuard(context.Context, CandyGuardInstance) error
	RemoveGuard(context.Context, string) error
	FleetReady(context.Context) (bool, error)
	GuardReady(context.Context, int64) (bool, error)
	UnmanagedGuardAllowed(context.Context, int64) (bool, error)
	AdmitGuardedAccount(context.Context, int64, int64) error
	AdmitControlAccount(context.Context, int64, int64, bool) error
	ClaimGuardSync(context.Context, string) (*CandyGuardSync, error)
	FinishGuardSync(context.Context, string, CandyGuardSync, bool) error
	ClaimControlSync(context.Context, string) (*CandyGuardSync, error)
	FinishControlSync(context.Context, string, CandyGuardSync, bool) error
}

type CandyMonitorGuard struct {
	deployment   CandyGuardInstance
	store        CandyMonitorGuardStore
	snapshot     *SchedulerSnapshotService
	gateway      *GatewayService
	openAI       *OpenAIGatewayService
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	once         sync.Once
	trustedUntil atomic.Pointer[time.Time]
	controls     atomic.Pointer[candyControlSet]
	refreshWake  chan struct{}
	repairWake   chan struct{}
}

var errCandyGuardConfig = errors.New("invalid candy monitor admission deployment")

const (
	candyGuardHeartbeat       = 5 * time.Second
	candyGuardRefreshInterval = 250 * time.Millisecond
)

func candyGuardConfig(cfg *config.Config) (CandyGuardInstance, error) {
	out := CandyGuardInstance{ID: RequestIDPrefix(), GroupIDs: []int64{}, RunMode: config.RunModeStandard}
	switch {
	case cfg.UsesSharedSimpleModePool():
		out.RunMode = "simple_shared"
	case cfg.SimpleModeGroupIsolationEnabled():
		out.RunMode = "simple_isolated"
	case cfg != nil && cfg.RunMode != "" && cfg.RunMode != config.RunModeStandard:
		return out, errCandyGuardConfig
	}
	raw := strings.TrimSpace(os.Getenv("CANDY_MONITOR_GUARDED_GROUP_IDS"))
	if raw != "" {
		if len(raw) > 8192 || cfg == nil || cfg.RunMode != config.RunModeStandard {
			return out, errCandyGuardConfig
		}
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 || strconv.FormatInt(id, 10) != part || len(out.GroupIDs) >= 256 {
				return out, errCandyGuardConfig
			}
			out.GroupIDs = append(out.GroupIDs, id)
		}
		slices.Sort(out.GroupIDs)
		if len(slices.Compact(slices.Clone(out.GroupIDs))) != len(out.GroupIDs) {
			return out, errCandyGuardConfig
		}
	}
	if v := os.Getenv("CANDY_MONITOR_EXPECTED_REPLICAS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 256 || strconv.Itoa(n) != v {
			return out, errCandyGuardConfig
		}
		out.Replicas = n
	}
	switch os.Getenv("CANDY_MONITOR_FLEET_ATTESTED") {
	case "true":
		out.Attested = true
	case "", "false":
	default:
		return out, errCandyGuardConfig
	}
	return out, nil
}

// Install the immutable filter before this replica can be counted as ready.
// Even replicas with no configured groups register to detect mixed deployments.
func NewCandyMonitorGuard(store CandyMonitorGuardStore, snapshot *SchedulerSnapshotService, gateway *GatewayService, openAI *OpenAIGatewayService, cfg *config.Config) (*CandyMonitorGuard, error) {
	deployment, err := candyGuardConfig(cfg)
	if err != nil || store == nil || openAI == nil || gateway == nil || snapshot == nil {
		return nil, errCandyGuardConfig
	}
	if len(deployment.GroupIDs) > 0 && (snapshot.cache == nil || snapshot.accountRepo == nil) {
		return nil, errCandyGuardConfig
	}
	root, cancel := context.WithCancel(context.Background())
	s := &CandyMonitorGuard{
		deployment: deployment, store: store, snapshot: snapshot, gateway: gateway, openAI: openAI, cancel: cancel,
		refreshWake: make(chan struct{}, 1), repairWake: make(chan struct{}, 1),
	}
	if guarded, ok := snapshot.cache.(candyMonitorProjectionCache); ok && snapshot.accountRepo != nil {
		guarded.ConfigureCandyMonitorProjectionGuard(snapshot.accountRepo, s.guardProjectionWrites)
	} else if len(deployment.GroupIDs) > 0 {
		cancel()
		return nil, errCandyGuardConfig
	}
	openAI.SetCandyMonitorAdmissionGuard(s)
	s.invalidateLocalCatalogs(deployment.GroupIDs)
	ctx, done := context.WithTimeout(root, 5*time.Second)
	defer done()
	if !s.renew(ctx) {
		cancel()
		return nil, errors.New("candy monitor admission registration failed")
	}
	s.wg.Add(2)
	go s.heartbeat(root)
	go s.repairControls(root)
	if len(deployment.GroupIDs) > 0 {
		s.wg.Add(1)
		go s.synchronize(root)
	}
	return s, nil
}

func (s *CandyMonitorGuard) Stop() {
	if s == nil || s.cancel == nil {
		return
	}
	s.once.Do(func() {
		s.cancel()
		s.wg.Wait()
		s.trustedUntil.Store(nil)
		ctx, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = s.store.RemoveGuard(ctx, s.deployment.ID)
	})
}

// The database grants 15 seconds. Measure 10 seconds from BEFORE the write,
// never from its reply. A suspended process must recheck an unknown group
// even when its heartbeat goroutine has not yet run since waking up.
func (s *CandyMonitorGuard) renew(ctx context.Context) bool {
	until := time.Now().Add(2 * candyGuardHeartbeat)
	instance := s.deployment
	if current := s.controls.Load(); current != nil {
		instance.ControlEpoch = current.epoch
	}
	instance.PublishControls = s.publishControls
	instance.ControlSyncDue = s.wakeControlRepair
	if s.store.RegisterGuard(ctx, instance) != nil || ctx.Err() != nil {
		s.trustedUntil.Store(nil)
		return false
	}
	s.trustedUntil.Store(&until)
	return true
}

// Enrollment is monotone. Publishing before commit is safe even if a renewal
// subsequently fails, because a larger filter only requires more live reads.
func (s *CandyMonitorGuard) publishControls(epoch int64, ids, affected []int64) bool {
	if epoch < 0 || !slices.IsSorted(ids) || (len(ids) > 0 && ids[0] <= 0) {
		return false
	}
	if current := s.controls.Load(); current != nil && epoch < current.epoch {
		return false
	}
	s.controls.Store(&candyControlSet{epoch: epoch, ids: slices.Clone(ids)})
	if s.snapshot != nil && len(affected) > 0 {
		for _, bucket := range s.snapshot.bucketsForPlatform(PlatformOpenAI, s.controlGroups(affected), nil) {
			s.snapshot.fallbackLoads.Forget(bucket.String())
		}
	}
	s.invalidateLocalCatalogs(affected)
	return true
}

// Enable the atomic writer before a process can acknowledge its first
// control. A pipeline prepared earlier can be delivered long after enrollment.
func (s *CandyMonitorGuard) guardProjectionWrites() bool {
	if len(s.deployment.GroupIDs) > 0 || (s.deployment.Attested && s.deployment.Replicas > 0) || !s.freshRegistration() {
		return true
	}
	set := s.controls.Load()
	return set != nil && len(set.ids) > 0
}

func (s *CandyMonitorGuard) freshRegistration() bool {
	until := s.trustedUntil.Load()
	if until == nil {
		return false
	}
	now := time.Now()
	// The monotonic clock can pause during sleep on some systems.
	return now.Before(*until) && now.UnixNano() < until.UnixNano()
}

// A committed decision can advance the control epoch. Ask the sole heartbeat
// writer to publish it before the existing worker tries to claim a repair.
// A notification grants no authority and never blocks a monitor worker.
func (s *CandyMonitorGuard) wakeControlRefresh() {
	// An early repair attempt before the other replicas enroll can consume
	// a retry and delay convergence. Preserve the fleet's existing heartbeat
	// and repair cadence until all peers can be notified together.
	if s == nil || s.deployment.Replicas != 1 {
		return
	}
	select {
	case s.refreshWake <- struct{}{}:
	default:
	}
}

func (s *CandyMonitorGuard) heartbeat(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(candyGuardHeartbeat)
	defer ticker.Stop()
	var nextRefresh time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.refreshWake:
			// Bound extra registrations under bursts without postponing a
			// periodic heartbeat, even after a failed on-demand registration.
			if delay := time.Until(nextRefresh); delay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-time.After(delay):
				}
			}
		}
		// Coalesce commits already visible to this registration. Leave any
		// notification arriving during the database call for the next one.
		select {
		case <-s.refreshWake:
		default:
		}
		if ctx.Err() != nil {
			return
		}
		nextRefresh = time.Now().Add(candyGuardRefreshInterval)
		// A suspended or disconnected replica may have missed a completed
		// change. Fence its outstanding reads before it can rejoin the fleet.
		if !s.freshRegistration() {
			s.invalidateLocalCatalogs(s.deployment.GroupIDs)
		}
		beat, cancel := context.WithTimeout(ctx, 3*time.Second)
		// Failed renewal automatically loses the database-clock lease.
		s.renew(beat)
		cancel()
	}
}

func (s *CandyMonitorGuard) managed(id int64) bool {
	_, ok := slices.BinarySearch(s.deployment.GroupIDs, id)
	return ok
}

// No allocation, database or cache lookup on the ordinary, unmanaged path.
// Read the lease before the filter. A renewal can only extend the lease
// after publishing all newly enrolled accounts, including ungrouped ones.
func (s *CandyMonitorGuard) CheckCandyMonitorAdmission(ctx context.Context, groupID *int64, accountID int64) error {
	if s == nil {
		return ErrOpenAIAdmissionDenied
	}
	group := derefGroupID(groupID)
	managed := group > 0 && s.managed(group)
	fresh := s.freshRegistration()
	if !managed && fresh {
		set := s.controls.Load()
		if set == nil {
			return nil
		}
		if _, controlled := slices.BinarySearch(set.ids, accountID); !controlled {
			return nil
		}
	}
	if ctx == nil || ctx.Err() != nil || accountID <= 0 || s.store == nil {
		return ErrOpenAIAdmissionDenied
	}
	check, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	var err error
	if managed {
		err = s.store.AdmitGuardedAccount(check, group, accountID)
	} else {
		// A suspended process may have missed either enrollment or a
		// replacement deployment protecting this connection's group.
		err = s.store.AdmitControlAccount(check, group, accountID, !fresh)
	}
	if err != nil || check.Err() != nil {
		return ErrOpenAIAdmissionDenied
	}
	return nil
}

// FleetReady checks compatibility for automatic observations, including
// simple mode and installations without any group-removal capability.
func (s *CandyMonitorGuard) FleetReady(ctx context.Context) bool {
	if s == nil || s.store == nil || ctx == nil || ctx.Err() != nil || !s.deployment.Attested || s.deployment.Replicas <= 0 {
		return false
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok, err := s.store.FleetReady(check)
	return err == nil && ok && check.Err() == nil
}

// Ready is advisory for previews. The transaction changing membership must
// check the fleet again. An unset group ID asks about the deployment itself.
func (s *CandyMonitorGuard) Ready(ctx context.Context, groupID int64) (bool, string) {
	if s == nil || len(s.deployment.GroupIDs) == 0 || (groupID != 0 && !s.managed(groupID)) {
		return false, "group_not_guarded"
	}
	if !s.deployment.Attested || s.deployment.Replicas <= 0 {
		return false, "fleet_unconfirmed"
	}
	if ctx == nil || s.store == nil {
		return false, "guard_unavailable"
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ready, err := s.store.GuardReady(check, groupID)
	if err != nil {
		return false, "guard_unavailable"
	}
	if !ready {
		return false, "fleet_unconfirmed"
	}
	return true, ""
}

func (s *CandyMonitorGuard) synchronize(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for range 4 {
				claim, stop := context.WithTimeout(ctx, 2*time.Second)
				job, err := s.store.ClaimGuardSync(claim, s.deployment.ID)
				stop()
				if err != nil || job == nil {
					break
				}
				work, finish := context.WithTimeout(ctx, 8*time.Second)
				ok := s.managed(job.GroupID) && s.reconcile(work, *job) == nil
				finish()
				write, end := context.WithTimeout(ctx, 2*time.Second)
				err = s.store.FinishGuardSync(write, s.deployment.ID, *job, ok)
				end()
				if err != nil || !ok {
					break
				}
			}
		}
	}
}
