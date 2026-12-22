//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

type candyGuardFakeStore struct {
	CandyMonitorGuardStore
	admission func(context.Context, int64, int64) error
	control   func(context.Context, int64, int64, bool) error
	unknown   func(context.Context, int64) (bool, error)
	register  func(CandyGuardInstance) error
	removed   atomic.Int64
	ready     bool
	readyErr  error
}

func (f *candyGuardFakeStore) AdmitGuardedAccount(ctx context.Context, groupID, accountID int64) error {
	return f.admission(ctx, groupID, accountID)
}
func (f *candyGuardFakeStore) AdmitControlAccount(ctx context.Context, groupID, accountID int64, stale bool) error {
	if f.control != nil {
		return f.control(ctx, groupID, accountID, stale)
	}
	if allowed, err := f.UnmanagedGuardAllowed(ctx, groupID); !allowed || err != nil {
		return ErrOpenAIAdmissionDenied
	}
	return nil
}
func (f *candyGuardFakeStore) RegisterGuard(_ context.Context, i CandyGuardInstance) error {
	return f.register(i)
}
func (f *candyGuardFakeStore) RemoveGuard(context.Context, string) error {
	f.removed.Add(1)
	return nil
}
func (f *candyGuardFakeStore) FleetReady(context.Context) (bool, error) { return f.ready, f.readyErr }
func (f *candyGuardFakeStore) UnmanagedGuardAllowed(ctx context.Context, id int64) (bool, error) {
	return f.unknown(ctx, id)
}
func (f *candyGuardFakeStore) GuardReady(context.Context, int64) (bool, error) {
	return f.ready, f.readyErr
}
func (f *candyGuardFakeStore) ClaimGuardSync(context.Context, string) (*CandyGuardSync, error) {
	return nil, nil
}

func TestCandyMonitorGuardDeployment(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeStandard}
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "")
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "")
	deployment, err := candyGuardConfig(cfg)
	require.NoError(t, err)
	require.Empty(t, deployment.GroupIDs)
	require.False(t, deployment.Attested)
	require.Zero(t, deployment.Replicas)
	require.NotEmpty(t, deployment.ID)
	for _, raw := range []string{"0", "-1", "1,", "1,,3", "1,1", "1x", "01", "+1", "9223372036854775808"} {
		t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", raw)
		_, err = candyGuardConfig(cfg)
		require.ErrorIs(t, err, errCandyGuardConfig, raw)
	}
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", " 9, 3 ")
	_, err = candyGuardConfig(&config.Config{RunMode: config.RunModeSimple})
	require.ErrorIs(t, err, errCandyGuardConfig)
	for _, raw := range []string{"0", "-1", "1.1", "257", "2x"} {
		t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", raw)
		_, err = candyGuardConfig(cfg)
		require.ErrorIs(t, err, errCandyGuardConfig)
	}
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "2")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "yes")
	_, err = candyGuardConfig(cfg)
	require.ErrorIs(t, err, errCandyGuardConfig)
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "true")
	deployment, err = candyGuardConfig(cfg)
	require.NoError(t, err)
	require.Equal(t, []int64{3, 9}, deployment.GroupIDs)
	require.True(t, deployment.Attested)
	require.Equal(t, 2, deployment.Replicas)
}

func TestCandyMonitorGuardAdmission(t *testing.T) {
	ctx := t.Context()
	g, h := int64(17), int64(18)
	store := &candyGuardFakeStore{register: func(CandyGuardInstance) error { return nil }}
	s := &CandyMonitorGuard{deployment: CandyGuardInstance{GroupIDs: []int64{g}}, store: store}
	require.True(t, s.renew(ctx))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, nil, 1))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &h, 1))
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(ctx, &g, 0), ErrOpenAIAdmissionDenied)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(stopped, &g, 1), ErrOpenAIAdmissionDenied)
	calls := 0
	store.admission = func(ctx context.Context, group, account int64) error {
		calls++
		require.Equal(t, g, group)
		require.EqualValues(t, 1, account)
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), 750*time.Millisecond)
		if calls == 1 {
			return nil
		}
		return errors.New("private database details")
	}
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &g, 1))
	require.Equal(t, ErrOpenAIAdmissionDenied, s.CheckCandyMonitorAdmission(ctx, &g, 1))
	require.Equal(t, 2, calls)
	ready := func(groupID int64, want bool, reason string) {
		t.Helper()
		ok, got := s.Ready(ctx, groupID)
		require.Equal(t, want, ok)
		require.Equal(t, reason, got)
	}
	ready(h, false, "group_not_guarded")
	ready(g, false, "fleet_unconfirmed")
	s.deployment.Attested = true
	ready(0, false, "fleet_unconfirmed")
	s.deployment.Replicas = 1
	ready(g, false, "fleet_unconfirmed")
	store.ready = true
	ready(g, true, "")
	store.readyErr = errors.New("internal")
	ready(g, false, "guard_unavailable")
}

func TestCandyMonitorGuardInstalledBeforeRegistration(t *testing.T) {
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "42")
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "1")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "true")
	cfg := &config.Config{RunMode: config.RunModeStandard}
	snapshot := &SchedulerSnapshotService{cache: &candyGuardFakeCache{}, accountRepo: &candyGuardFakeAccounts{}, cfg: cfg}
	g := int64(42)
	openAI := &OpenAIGatewayService{}
	store := &candyGuardFakeStore{admission: func(context.Context, int64, int64) error { return errors.New("unavailable") }}
	var beforeRegistration atomic.Bool
	store.register = func(i CandyGuardInstance) error {
		beforeRegistration.Store(errors.Is(openAI.checkOpenAIAdmission(context.Background(), &g, 4), ErrOpenAIAdmissionDenied))
		return nil
	}
	s, err := NewCandyMonitorGuard(store, snapshot, &GatewayService{}, openAI, cfg)
	require.NoError(t, err)
	t.Cleanup(s.Stop)
	require.True(t, beforeRegistration.Load())
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "")
	require.ErrorIs(t, openAI.checkOpenAIAdmission(t.Context(), &g, 4), ErrOpenAIAdmissionDenied)
	s.Stop()
	s.Stop()
	require.EqualValues(t, 1, store.removed.Load())
	store.register = func(CandyGuardInstance) error { return errors.New("private database details") }
	_, err = NewCandyMonitorGuard(store, snapshot, &GatewayService{}, openAI, cfg)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
}

func TestCandyMonitorGuardDynamicAdmission(t *testing.T) {
	ctx := t.Context()
	group, other := int64(20), int64(21)
	store := &candyGuardFakeStore{}
	s := &CandyMonitorGuard{store: store, deployment: CandyGuardInstance{GroupIDs: []int64{group}}}
	registration := 0
	store.register = func(i CandyGuardInstance) error {
		registration++
		require.EqualValues(t, registration-1, i.ControlEpoch)
		ids := []int64{10}
		if registration > 1 {
			ids = append(ids, 11)
		}
		require.True(t, i.PublishControls(int64(registration), ids, nil))
		ids[0] = 999 // The store cannot mutate the published filter.
		return nil
	}
	var calls []int64
	stale := false
	deny := true
	store.control = func(ctx context.Context, g, a int64, expired bool) error {
		require.Equal(t, stale, expired)
		require.NotEqual(t, group, g)
		end, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(end), 750*time.Millisecond)
		calls = append(calls, a)
		if deny {
			return errors.New("sensitive database detail")
		}
		return nil
	}
	store.admission = func(_ context.Context, g, a int64) error {
		require.Equal(t, group, g)
		require.EqualValues(t, 10, a)
		return nil
	}
	require.True(t, s.renew(ctx))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, nil, 11))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &other, 11))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &group, 10), "static guard is authoritative")
	require.Empty(t, calls)
	require.Equal(t, ErrOpenAIAdmissionDenied, s.CheckCandyMonitorAdmission(ctx, nil, 10))
	require.Equal(t, ErrOpenAIAdmissionDenied, s.CheckCandyMonitorAdmission(ctx, &other, 10))
	require.True(t, s.renew(ctx))
	require.Equal(t, ErrOpenAIAdmissionDenied, s.CheckCandyMonitorAdmission(ctx, nil, 11))
	deny = false
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &other, 10))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(canceled, nil, 11), ErrOpenAIAdmissionDenied)
	require.Equal(t, []int64{10, 10, 11, 10}, calls)
	stale, deny = true, true
	s.trustedUntil.Store(nil)
	require.Equal(t, ErrOpenAIAdmissionDenied, s.CheckCandyMonitorAdmission(ctx, nil, 12))
	require.Equal(t, []int64{10, 10, 11, 10, 12}, calls)
	require.False(t, s.publishControls(1, []int64{10}, nil))
	require.False(t, s.publishControls(3, []int64{11, 10}, nil))
}

func TestCandyMonitorGuardControlInvalidatesUngroupedAndSharedCatalogs(t *testing.T) {
	gateway := &GatewayService{modelsListCache: gocache.New(time.Minute, 0), modelsListCacheTTL: time.Minute}
	s := &CandyMonitorGuard{gateway: gateway, openAI: &OpenAIGatewayService{}}
	group, untouched := int64(20), int64(21)
	for _, g := range []*int64{nil, &group, &untouched} {
		require.True(t, gateway.storeModelCatalogEntry(modelsListCacheKey(g, PlatformOpenAI), 1, gateway.modelsListCacheGen.Load()))
	}
	video := &s.openAI.openaiVideoOptInCache
	keys := []openAIVideoOptInCacheKey{{}, {sharedPool: true}, {hasGroup: true, groupID: group}}
	for _, key := range keys {
		require.True(t, video.getOrLoad(key, func() (bool, bool) { return true, true }))
	}
	require.True(t, s.publishControls(2, []int64{10}, []int64{0, group}))
	for _, key := range keys {
		_, hit := video.get(key, time.Now())
		require.False(t, hit)
	}
	for _, g := range []*int64{nil, &group, &untouched} {
		_, hit := gateway.modelsListCache.Get(modelsListCacheKey(g, PlatformOpenAI))
		require.Equal(t, g == &untouched, hit)
	}
}

type candyGuardFakeAccounts struct {
	AccountRepository
	account    Account
	candidates map[int64][]Account
}

func (r *candyGuardFakeAccounts) GetByID(context.Context, int64) (*Account, error) {
	return &r.account, nil
}
func (r *candyGuardFakeAccounts) ListModelAvailabilityCandidates(_ context.Context, g *int64, _ []string, _ bool) ([]Account, error) {
	return r.candidates[derefGroupID(g)], nil
}

type candyGuardFakeCache struct {
	SchedulerCache
	buckets                                               map[SchedulerBucket][]Account
	account                                               *Account
	busy, retired, stale, miss, wrongBucket, wrongAccount bool
}

func (c *candyGuardFakeCache) ConfigureCandyMonitorProjectionGuard(AccountRepository, func() bool) {}
func (c *candyGuardFakeCache) CandyMonitorProjectionEnabled() bool                                 { return true }
func (c *candyGuardFakeCache) FenceCandyMonitorAccount(context.Context, int64) (*Account, error) {
	return c.account, nil
}
func (c *candyGuardFakeCache) ConfirmCandyMonitorEmptyBucket(_ context.Context, token SchedulerBucketWriteToken) error {
	if list, exists := c.buckets[token.Bucket]; !exists || c.miss || len(list) != 0 {
		return ErrSchedulerBucketWriteFenced
	}
	return nil
}
func (c *candyGuardFakeCache) FenceCandyMonitorBucket(_ context.Context, b SchedulerBucket) (SchedulerBucketWriteToken, error) {
	if c.retired {
		return SchedulerBucketWriteToken{}, ErrSchedulerBucketRetired
	}
	return SchedulerBucketWriteToken{Bucket: b, Epoch: 2}, nil
}

func (c *candyGuardFakeCache) CaptureBucketWriteToken(context.Context, SchedulerBucket) (SchedulerBucketWriteToken, error) {
	if c.retired {
		return SchedulerBucketWriteToken{}, ErrSchedulerBucketRetired
	}
	return SchedulerBucketWriteToken{}, nil
}
func (c *candyGuardFakeCache) TryLockBucket(context.Context, SchedulerBucket, time.Duration) (bool, error) {
	return !c.busy, nil
}
func (c *candyGuardFakeCache) UnlockBucket(context.Context, SchedulerBucket) error { return nil }
func (c *candyGuardFakeCache) SetSnapshot(_ context.Context, b SchedulerBucket, _ SchedulerBucketWriteToken, a []Account) error {
	if c.stale {
		return ErrSchedulerBucketWriteFenced
	}
	c.buckets[b] = a
	return nil
}
func (c *candyGuardFakeCache) GetSnapshot(_ context.Context, b SchedulerBucket) ([]*Account, bool, error) {
	if c.miss {
		return nil, false, nil
	}
	if c.wrongBucket && b.Mode == SchedulerModeForced {
		return []*Account{c.account}, true, nil
	}
	var actual []*Account
	for _, a := range c.buckets[b] {
		actual = append(actual, &a)
	}
	return actual, true, nil
}
func (c *candyGuardFakeCache) SetAccount(_ context.Context, account *Account) error {
	c.account = account
	return nil
}
func (c *candyGuardFakeCache) GetAccount(context.Context, int64) (*Account, error) {
	if c.wrongAccount {
		old := *c.account
		old.GroupIDs = []int64{3, 9}
		return &old, nil
	}
	return c.account, nil
}

func TestCandyMonitorGuardReconcile(t *testing.T) {
	g, h := int64(3), int64(9)
	a, b := Account{ID: 1, GroupIDs: []int64{h}}, Account{ID: 2, GroupIDs: []int64{g}}
	repo := &candyGuardFakeAccounts{account: a, candidates: map[int64][]Account{g: {b}, h: {a}}}
	job := CandyGuardSync{ActionID: 1, Revision: 11, AccountID: 1, GroupID: g, Affected: []int64{g, h}}
	for _, tc := range []struct {
		name string
		fail func(*candyGuardFakeCache)
	}{
		{"ok", nil},
		{"lock busy", func(c *candyGuardFakeCache) { c.busy = true }},
		{"retired bucket", func(c *candyGuardFakeCache) { c.retired = true }},
		{"fenced writer", func(c *candyGuardFakeCache) { c.stale = true }},
		{"no snapshot", func(c *candyGuardFakeCache) { c.miss = true }},
		{"forced bucket outdated", func(c *candyGuardFakeCache) { c.wrongBucket = true }},
		{"account outdated", func(c *candyGuardFakeCache) { c.wrongAccount = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &candyGuardFakeCache{buckets: map[SchedulerBucket][]Account{}, account: &a}
			if tc.fail != nil {
				tc.fail(cache)
			}
			s := &CandyMonitorGuard{snapshot: &SchedulerSnapshotService{cache: cache, accountRepo: repo}, gateway: &GatewayService{}, openAI: &OpenAIGatewayService{}}
			err := s.reconcile(t.Context(), job)
			if tc.fail != nil {
				require.ErrorIs(t, err, errCandyGuardSnapshot)
				return
			}
			require.NoError(t, err)
			require.Len(t, cache.buckets, 4)
			for _, mode := range []string{SchedulerModeSingle, SchedulerModeForced} {
				require.Equal(t, []Account{b}, cache.buckets[SchedulerBucket{GroupID: g, Platform: PlatformOpenAI, Mode: mode}])
				require.Equal(t, []Account{a}, cache.buckets[SchedulerBucket{GroupID: h, Platform: PlatformOpenAI, Mode: mode}])
			}
		})
	}
}

func TestCandyMonitorGuardControlProjectionActivation(t *testing.T) {
	s := &CandyMonitorGuard{}
	require.True(t, s.guardProjectionWrites(), "no fresh registration")
	until := time.Now().Add(time.Minute)
	s.trustedUntil.Store(&until)
	require.False(t, s.guardProjectionWrites(), "an ordinary deployment keeps its original writer")
	s.deployment.Attested = true
	require.False(t, s.guardProjectionWrites())
	s.deployment.Replicas = 1
	require.True(t, s.guardProjectionWrites(), "must cover a pipeline queued before first enrollment")
	s.deployment = CandyGuardInstance{GroupIDs: []int64{8}}
	require.True(t, s.guardProjectionWrites())
	s.deployment = CandyGuardInstance{}
	require.True(t, s.publishControls(1, []int64{10}, nil))
	require.True(t, s.guardProjectionWrites(), "a historical account remains fenced")
}

type candyControlRepairStore struct {
	*candyGuardFakeStore
	jobs    chan CandyGuardSync
	results chan bool
}

func (f *candyControlRepairStore) ClaimControlSync(context.Context, string) (*CandyGuardSync, error) {
	select {
	case job := <-f.jobs:
		return &job, nil
	default:
		return nil, nil
	}
}

func (f *candyControlRepairStore) FinishControlSync(_ context.Context, _ string, _ CandyGuardSync, ok bool) error {
	f.results <- ok
	return nil
}

func TestCandyMonitorGuardControlRefreshPublishesBeforeRepair(t *testing.T) {
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "")
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "1")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "true")
	synctest.Test(t, func(t *testing.T) {
		store := &candyControlRepairStore{candyGuardFakeStore: &candyGuardFakeStore{}, jobs: make(chan CandyGuardSync, 1), results: make(chan bool, 2)}
		var epochs []int64
		store.register = func(i CandyGuardInstance) error {
			epochs = append(epochs, i.ControlEpoch)
			if len(epochs) == 2 {
				if !i.PublishControls(2, []int64{10}, []int64{0}) {
					return errCandyGuardSnapshot
				}
				i.ControlSyncDue()
			}
			return nil
		}
		cfg := &config.Config{RunMode: config.RunModeStandard}
		a := Account{ID: 10, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: false}
		cache := &candyGuardFakeCache{account: &a, buckets: make(map[SchedulerBucket][]Account)}
		snapshot := &SchedulerSnapshotService{cfg: cfg, cache: cache, accountRepo: &candyGuardFakeAccounts{}}
		s, err := NewCandyMonitorGuard(store, snapshot, &GatewayService{}, &OpenAIGatewayService{}, cfg)
		require.NoError(t, err)
		defer s.Stop()
		synctest.Wait()

		job := CandyGuardSync{ActionID: 6, AccountID: 10, Revision: 2, Control: true, Affected: []int64{0}}
		store.jobs <- job
		s.wakeControlRefresh()
		synctest.Wait()
		require.Equal(t, []int64{0, 0}, epochs, "a decision need not wait for the periodic heartbeat")
		require.Len(t, store.results, 1)
		require.True(t, <-store.results)
		require.Len(t, cache.buckets, 2)

		// A notification alone cannot start a repair without the store's
		// post-commit ControlSyncDue callback.
		store.jobs <- job
		s.wakeControlRefresh()
		time.Sleep(candyGuardRefreshInterval)
		synctest.Wait()
		require.Equal(t, []int64{0, 0, 2}, epochs)
		require.Len(t, store.jobs, 1)
		require.Empty(t, store.results)
	})
}

func TestCandyMonitorGuardControlRefreshCoalescesAndKeepsHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &candyGuardFakeStore{}
		s := &CandyMonitorGuard{store: store, deployment: CandyGuardInstance{Replicas: 1}, refreshWake: make(chan struct{}, 1)}
		var calls atomic.Int32
		store.register = func(CandyGuardInstance) error {
			switch calls.Add(1) {
			case 2:
				// These commits can be newer than the query already in flight.
				for range 100 {
					s.wakeControlRefresh()
				}
			case 3:
				return errors.New("registration failed")
			}
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		require.True(t, s.renew(ctx))
		s.wg.Add(1)
		go s.heartbeat(ctx)
		synctest.Wait()
		s.wakeControlRefresh()
		synctest.Wait()
		require.Equal(t, int32(2), calls.Load())
		for range 100 {
			s.wakeControlRefresh()
		}
		time.Sleep(candyGuardRefreshInterval)
		synctest.Wait()
		require.Equal(t, int32(3), calls.Load(), "one trailing registration includes all pending commits")
		require.False(t, s.freshRegistration())
		time.Sleep(candyGuardHeartbeat - candyGuardRefreshInterval)
		synctest.Wait()
		require.Equal(t, int32(4), calls.Load(), "failure must not postpone the original heartbeat")
		require.True(t, s.freshRegistration())
		s.wakeControlRefresh()
		synctest.Wait()
		cancel()
		s.wg.Wait()
		require.Equal(t, int32(4), calls.Load(), "cancellation interrupts a pending refresh")
	})
}

func TestCandyMonitorGuardRepairWakesWithoutStaticGroups(t *testing.T) {
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "")
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "")
	store := &candyControlRepairStore{candyGuardFakeStore: &candyGuardFakeStore{}, jobs: make(chan CandyGuardSync, 1), results: make(chan bool, 2)}
	store.register = func(i CandyGuardInstance) error {
		if i.ControlEpoch == 0 {
			i.PublishControls(2, []int64{10}, []int64{0})
			i.ControlSyncDue()
		}
		return nil
	}
	job := CandyGuardSync{ActionID: 6, AccountID: 10, Revision: 2, Control: true, Affected: []int64{0}}
	store.jobs <- job
	a := Account{ID: 10, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true}
	cache := &candyGuardFakeCache{account: &a, busy: true, buckets: make(map[SchedulerBucket][]Account)}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	snapshot := &SchedulerSnapshotService{cfg: cfg, cache: cache, accountRepo: &candyGuardFakeAccounts{candidates: map[int64][]Account{0: {a}}}}
	s, err := NewCandyMonitorGuard(store, snapshot, &GatewayService{}, &OpenAIGatewayService{}, cfg)
	require.NoError(t, err)
	t.Cleanup(s.Stop)
	result := func(want bool) {
		t.Helper()
		select {
		case ok := <-store.results:
			require.Equal(t, want, ok)
		case <-time.After(2 * time.Second):
			t.Fatal("control repair did not run")
		}
	}
	result(false)
	cache.busy = false
	store.jobs <- job
	s.wakeControlRepair()
	result(true)
	require.Len(t, cache.buckets, 2)
}

func TestCandyMonitorGuardControlProjectionModes(t *testing.T) {
	a := Account{ID: 10, Schedulable: true, Platform: PlatformOpenAI, Status: StatusActive}
	b := Account{ID: 11, Schedulable: true, Platform: PlatformOpenAI, Status: StatusActive, GroupIDs: []int64{20}}
	for _, tc := range []struct {
		name, mode string
		isolated   bool
	}{
		{"standard", config.RunModeStandard, false},
		{"shared", config.RunModeSimple, false},
		{"isolated", config.RunModeSimple, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: tc.mode, SimpleMode: config.SimpleModeConfig{GroupIsolation: tc.isolated}}
			cache := &candyGuardFakeCache{buckets: map[SchedulerBucket][]Account{}, account: &a}
			repo := &candyGuardFakeAccounts{account: a, candidates: map[int64][]Account{0: {a}, 20: {b}}}
			shared := cfg.UsesSharedSimpleModePool()
			if shared {
				repo.candidates[0] = []Account{a, b}
			}
			s := &CandyMonitorGuard{snapshot: &SchedulerSnapshotService{cache: cache, accountRepo: repo, cfg: cfg},
				gateway: &GatewayService{}, openAI: &OpenAIGatewayService{}}
			job := CandyGuardSync{ActionID: 1, Revision: 3, AccountID: 10, Control: true, Affected: []int64{0, 20}}
			cache.busy = true
			require.ErrorIs(t, s.reconcile(t.Context(), job), errCandyGuardSnapshot)
			cache.busy, cache.stale = false, true
			require.ErrorIs(t, s.reconcile(t.Context(), job), errCandyGuardSnapshot)
			cache.stale = false
			require.NoError(t, s.reconcile(t.Context(), job))
			for _, mode := range []string{SchedulerModeSingle, SchedulerModeForced} {
				require.Equal(t, repo.candidates[0], cache.buckets[SchedulerBucket{Platform: PlatformOpenAI, Mode: mode}])
				_, exists := cache.buckets[SchedulerBucket{GroupID: 20, Platform: PlatformOpenAI, Mode: mode}]
				require.Equal(t, !shared, exists)
			}
			paused := a
			paused.Schedulable = false
			cache.account = &paused
			repo.candidates[0] = nil
			cache.miss = true
			require.ErrorIs(t, s.reconcile(t.Context(), job), errCandyGuardSnapshot, "an unverified miss is not an empty snapshot")
			cache.miss = false
			require.NoError(t, s.reconcile(t.Context(), job))
			cache.account = &a
			repo.candidates[0] = []Account{a}
			require.NoError(t, s.reconcile(t.Context(), job), "an ungrouped restoration must repopulate both buckets")
			for _, mode := range []string{SchedulerModeSingle, SchedulerModeForced} {
				require.Equal(t, []Account{a}, cache.buckets[SchedulerBucket{Platform: PlatformOpenAI, Mode: mode}])
			}
		})
	}
}

func TestCandyMonitorGuardCacheInvalidationFencesLateLoads(t *testing.T) {
	g, h := int64(7), int64(8)
	gateway := &GatewayService{modelsListCache: gocache.New(time.Minute, 0), modelsListCacheTTL: time.Minute}
	s := &CandyMonitorGuard{gateway: gateway, openAI: &OpenAIGatewayService{}}
	gen := gateway.modelsListCacheGen.Load()
	catalog := modelsListCacheKey(&g, PlatformOpenAI)
	composite := compositeModelOwnershipCacheKey(g, "model")
	other := modelsListCacheKey(&h, PlatformOpenAI)
	for _, k := range []string{catalog, composite, other} {
		require.True(t, gateway.storeModelCatalogEntry(k, 1, gen))
	}
	video := &s.openAI.openaiVideoOptInCache
	key := openAIVideoOptInCacheKey{groupID: g, hasGroup: true}
	diag := &s.openAI.modelAvailabilityDiagCache
	dk := modelAvailabilityDiagnosisCacheKey{groupID: g, model: "model"}
	gateway.modelAvailabilityDiagCache.set(dk, ModelAvailabilityDiagnosis{}, time.Now())
	// Two reads start before the change and complete only after newer reads.
	started := make(chan struct{}, 2)
	resume := make(chan struct{})
	done := make(chan struct{}, 2)
	go func() {
		video.getOrLoad(key, func() (bool, bool) { started <- struct{}{}; <-resume; return true, true })
		done <- struct{}{}
	}()
	go func() {
		diag.getOrLoad(dk, func() (ModelAvailabilityDiagnosis, bool) {
			started <- struct{}{}
			<-resume
			return ModelAvailabilityDiagnosis{HasModelSupport: true}, true
		})
		done <- struct{}{}
	}()
	<-started
	<-started
	s.invalidateLocalCatalogs([]int64{g})
	for _, k := range []string{catalog, composite} {
		_, ok := gateway.modelsListCache.Get(k)
		require.False(t, ok)
		require.False(t, gateway.storeModelCatalogEntry(k, 1, gen))
	}
	_, ok := gateway.modelsListCache.Get(other)
	require.True(t, ok)
	_, ok = gateway.modelAvailabilityDiagCache.get(dk, time.Now())
	require.False(t, ok)
	require.False(t, video.getOrLoad(key, func() (bool, bool) { return false, true }))
	require.False(t, diag.getOrLoad(dk, func() (ModelAvailabilityDiagnosis, bool) { return ModelAvailabilityDiagnosis{}, true }).HasModelSupport)
	close(resume)
	<-done
	<-done
	enabled, hit := video.get(key, time.Now())
	require.True(t, hit)
	require.False(t, enabled)
	diagnosis, hit := diag.get(dk, time.Now())
	require.True(t, hit)
	require.False(t, diagnosis.HasModelSupport)
}

func TestCandyMonitorGuardObservationFleet(t *testing.T) {
	t.Setenv("CANDY_MONITOR_GUARDED_GROUP_IDS", "")
	t.Setenv("CANDY_MONITOR_EXPECTED_REPLICAS", "2")
	t.Setenv("CANDY_MONITOR_FLEET_ATTESTED", "true")
	for _, tc := range []struct {
		mode     string
		isolated bool
		label    string
	}{
		{config.RunModeStandard, false, "standard"},
		{config.RunModeSimple, false, "simple_shared"},
		{config.RunModeSimple, true, "simple_isolated"},
	} {
		cfg := &config.Config{RunMode: tc.mode, SimpleMode: config.SimpleModeConfig{GroupIsolation: tc.isolated}}
		deployment, err := candyGuardConfig(cfg)
		require.NoError(t, err)
		require.Equal(t, tc.label, deployment.RunMode)
		store := &candyGuardFakeStore{ready: true}
		s := &CandyMonitorGuard{store: store, deployment: deployment}
		require.True(t, s.FleetReady(t.Context()))
		ok, _ := s.Ready(t.Context(), 0)
		require.False(t, ok, "no group-removal capability")
		s.deployment.Attested = false
		require.False(t, s.FleetReady(t.Context()))
		s.deployment.Attested = true
		s.deployment.Replicas = 0
		require.False(t, s.FleetReady(t.Context()))
		s.deployment.Replicas = 2
		store.ready = false
		require.False(t, s.FleetReady(t.Context()))
		store.ready = true
		store.readyErr = errors.New("unknown")
		require.False(t, s.FleetReady(t.Context()))
	}
}

func TestCandyMonitorGuardSuspendedUnmanagedReplica(t *testing.T) {
	ctx := t.Context()
	failed := false
	calls := 0
	g, h := int64(20), int64(21)
	store := &candyGuardFakeStore{
		register: func(CandyGuardInstance) error {
			if failed {
				return errors.New("different deployment")
			}
			return nil
		},
		unknown: func(_ context.Context, id int64) (bool, error) {
			calls++
			return id == h, nil
		},
	}
	s := &CandyMonitorGuard{store: store}
	require.True(t, s.renew(ctx))
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &g, 10))
	require.Zero(t, calls)
	expired := time.Now().Add(-time.Second)
	s.trustedUntil.Store(&expired)
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(ctx, &g, 10), ErrOpenAIAdmissionDenied)
	require.NoError(t, s.CheckCandyMonitorAdmission(ctx, &h, 10))
	require.Equal(t, 2, calls)
	require.True(t, s.renew(ctx))
	failed = true
	require.False(t, s.renew(ctx))
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(ctx, &g, 10), ErrOpenAIAdmissionDenied)
	require.Equal(t, 3, calls)
	store.unknown = func(context.Context, int64) (bool, error) { return true, errors.New("database unavailable") }
	require.ErrorIs(t, s.CheckCandyMonitorAdmission(ctx, &h, 10), ErrOpenAIAdmissionDenied)
}

func TestCandyMonitorGuardDoesNotRacePeerRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &candyGuardFakeStore{}
		s := &CandyMonitorGuard{store: store, deployment: CandyGuardInstance{Replicas: 2}, refreshWake: make(chan struct{}, 1)}
		var calls atomic.Int32
		store.register = func(CandyGuardInstance) error {
			calls.Add(1)
			return nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.wg.Add(1)
		go s.heartbeat(ctx)
		synctest.Wait()
		time.Sleep(candyGuardHeartbeat - 500*time.Millisecond)
		s.wakeControlRefresh()
		synctest.Wait()
		require.Zero(t, calls.Load(), "an early replica must not consume the shared repair attempt")
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load(), "the original heartbeat must still run on time")
		cancel()
		s.wg.Wait()
	})
}
