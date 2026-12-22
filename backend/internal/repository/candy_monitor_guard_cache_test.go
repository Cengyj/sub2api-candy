//go:build unit || integration

package repository

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type candyGuardProjectionFixture struct {
	service.AccountRepository
	current     atomic.Pointer[service.Account]
	alternative service.Account
	first       atomic.Bool
	read        chan struct{}
	resume      chan struct{}
	lookups     atomic.Int64
}

func (r *candyGuardProjectionFixture) GetByID(context.Context, int64) (*service.Account, error) {
	r.lookups.Add(1)
	if r.current.Load() == nil {
		return nil, service.ErrAccountNotFound
	}
	return r.current.Load(), nil
}

func (r *candyGuardProjectionFixture) ListModelAvailabilityCandidates(ctx context.Context, _ *int64, _ []string, _ bool) ([]service.Account, error) {
	old := *r.current.Load()
	if !r.first.Swap(true) {
		close(r.read)
		select {
		case <-r.resume:
			return []service.Account{old, r.alternative}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []service.Account{r.alternative}, nil
}

func TestCandyMonitorGuardProjectionInterleaving(t *testing.T) {
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	exerciseCandyMonitorProjectionInterleaving(t, rdb)
}

func TestCandyMonitorGuardPauseProjectionAndEmptyBucket(t *testing.T) {
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	exerciseCandyPauseProjection(t, rdb)
}

func exerciseCandyPauseProjection(t *testing.T, rdb *redis.Client) {
	t.Helper()
	ctx := t.Context()
	cache := NewSchedulerCache(rdb).(*schedulerCache)
	repo := &candyGuardProjectionFixture{}
	cache.ConfigureCandyMonitorProjectionGuard(repo, func() bool { return true })
	a := service.Account{ID: 17, Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true}
	paused := a
	paused.Schedulable = false
	repo.current.Store(&a)
	require.Equal(t, "/", candyProjectionBinding(&a), "keep the legacy encoding for schedulable accounts")
	require.NotEqual(t, candyProjectionBinding(&a), candyProjectionBinding(&paused))
	require.NoError(t, cache.SetAccount(ctx, &a))
	require.Zero(t, repo.lookups.Load(), "an unmarked account must not require another database read")
	// This pipeline predates enrollment. It cannot overwrite a pause
	// even though neither projection has a group membership to compare.
	full, meta, err := marshalSchedulerCacheAccount(a)
	require.NoError(t, err)
	pipe := rdb.Pipeline()
	delayed := cache.queueCandyProjection(ctx, pipe, &a, schedulerAccountCacheWrite{keyID: "17", fullPayload: full, metaPayload: meta},
		schedulerAccountCacheChange{fullChanged: true, metaChanged: true})
	bucket := service.SchedulerBucket{Platform: service.PlatformOpenAI, Mode: service.SchedulerModeSingle}
	before, err := cache.CaptureBucketWriteToken(ctx, bucket)
	require.NoError(t, err)
	require.NoError(t, cache.SetSnapshot(ctx, bucket, before, []service.Account{a}))
	repo.current.Store(&paused)
	fence, err := cache.FenceCandyMonitorBucket(ctx, bucket)
	require.NoError(t, err)
	require.ErrorIs(t, cache.ConfirmCandyMonitorEmptyBucket(ctx, fence), service.ErrSchedulerBucketWriteFenced)
	account, err := cache.FenceCandyMonitorAccount(ctx, a.ID)
	require.NoError(t, err)
	require.NoError(t, cache.SetAccount(ctx, account))
	require.NoError(t, cache.SetSnapshot(ctx, bucket, fence, nil))
	require.NoError(t, cache.ConfirmCandyMonitorEmptyBucket(ctx, fence))
	require.ErrorIs(t, cache.ConfirmCandyMonitorEmptyBucket(ctx, before), service.ErrSchedulerBucketWriteFenced)
	_, err = pipe.Exec(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, cache.confirmCandyProjection(ctx, delayed), service.ErrSchedulerBucketWriteFenced)
	require.ErrorIs(t, cache.SetSnapshot(ctx, bucket, before, []service.Account{a}), service.ErrSchedulerBucketWriteFenced)
	read, err := cache.GetAccount(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, read)
	require.False(t, read.Schedulable)
	repo.current.Store(&a)
	fence, err = cache.FenceCandyMonitorBucket(ctx, bucket)
	require.NoError(t, err)
	account, err = cache.FenceCandyMonitorAccount(ctx, a.ID)
	require.NoError(t, err)
	require.NoError(t, cache.SetAccount(ctx, account))
	require.NoError(t, cache.SetSnapshot(ctx, bucket, fence, []service.Account{a}))
	require.ErrorIs(t, cache.SetAccount(ctx, &paused), service.ErrSchedulerBucketWriteFenced)
	actual, hit, err := cache.GetSnapshot(ctx, bucket)
	require.NoError(t, err)
	require.True(t, hit)
	require.Len(t, actual, 1)
	require.True(t, actual[0].Schedulable)
	repo.current.Store(nil)
	_, err = cache.FenceCandyMonitorAccount(ctx, a.ID)
	require.ErrorIs(t, err, service.ErrAccountNotFound)
	require.ErrorIs(t, cache.SetAccount(ctx, &a), service.ErrSchedulerBucketWriteFenced)
	read, err = cache.GetAccount(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, read)
}

func exerciseCandyMonitorProjectionInterleaving(t *testing.T, rdb *redis.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cache := NewSchedulerCache(rdb).(*schedulerCache)
	other := NewSchedulerCache(rdb).(*schedulerCache)
	g, h := int64(20), int64(21)
	old := service.Account{ID: 10, Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{g, h},
		AccountGroups: []service.AccountGroup{{AccountID: 10, GroupID: g, Priority: 14}, {AccountID: 10, GroupID: h, Priority: 36}}}
	removed := old
	removed.GroupIDs = []int64{h}
	removed.AccountGroups = old.AccountGroups[1:]
	b := service.Account{ID: 11, Platform: service.PlatformOpenAI, Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{g}}
	repo := &candyGuardProjectionFixture{alternative: b, read: make(chan struct{}), resume: make(chan struct{})}
	repo.current.Store(&old)
	for _, c := range []*schedulerCache{cache, other} {
		c.ConfigureCandyMonitorProjectionGuard(repo, func() bool { return true })
	}
	snapshot := service.NewSchedulerSnapshotService(other, nil, repo, nil, nil)
	bucket := service.SchedulerBucket{GroupID: g, Platform: service.PlatformOpenAI, Mode: service.SchedulerModeSingle}
	keep := bucket
	keep.GroupID = h
	forced := bucket
	forced.Mode = service.SchedulerModeForced
	oldForced, err := other.CaptureBucketWriteToken(ctx, forced)
	require.NoError(t, err)
	oldVersion, err := other.allocateSnapshotVersion(ctx, forced, oldForced)
	require.NoError(t, err)
	// This writer has already planned its Redis pipeline. A process-local
	// generation check before queueing SET would not stop its late delivery.
	full, meta, err := marshalSchedulerCacheAccount(old)
	require.NoError(t, err)
	pipe := other.rdb.Pipeline()
	delayed := other.queueCandyProjection(ctx, pipe, &old, schedulerAccountCacheWrite{keyID: "10", fullPayload: full, metaPayload: meta},
		schedulerAccountCacheChange{fullChanged: true, metaChanged: true})

	type response struct {
		accounts []service.Account
		err      error
	}
	result := make(chan response, 1)
	go func() {
		accounts, _, err := snapshot.ListSchedulableAccounts(ctx, &g, service.PlatformOpenAI, false)
		result <- response{accounts, err}
	}()
	select {
	case <-repo.read:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	repo.current.Store(&removed)
	fresh, err := cache.FenceCandyMonitorBucket(ctx, bucket)
	require.NoError(t, err)
	latestForced, err := cache.FenceCandyMonitorBucket(ctx, forced)
	require.NoError(t, err)
	freshKeep, err := cache.FenceCandyMonitorBucket(ctx, keep)
	require.NoError(t, err)
	account, err := cache.FenceCandyMonitorAccount(ctx, 10)
	require.NoError(t, err)
	require.NoError(t, cache.SetAccount(ctx, account))
	require.NoError(t, cache.SetSnapshot(ctx, bucket, fresh, []service.Account{b}))
	require.NoError(t, cache.SetSnapshot(ctx, forced, latestForced, []service.Account{b}))
	require.NoError(t, cache.SetSnapshot(ctx, keep, freshKeep, []service.Account{removed}))
	require.EqualValues(t, 1, repo.lookups.Load(), "ordinary matching writes must not read the database")

	close(repo.resume)
	var loaded response
	select {
	case loaded = <-result:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.NoError(t, loaded.err)
	require.Equal(t, []service.Account{b}, loaded.accounts, "fallback waiter must not receive the old member")
	_, err = pipe.Exec(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, other.confirmCandyProjection(ctx, delayed), service.ErrSchedulerBucketWriteFenced)
	require.ErrorIs(t, other.SetAccount(ctx, &old), service.ErrSchedulerBucketWriteFenced)
	require.ErrorIs(t, other.SetSnapshotByAccountIDs(ctx, forced, oldForced, []int64{10, 11}), service.ErrSchedulerBucketWriteFenced)
	require.NoError(t, other.writeSnapshotAccountIDs(ctx, forced, oldVersion, []int64{10, 11}))
	require.ErrorIs(t, other.activateSnapshotVersion(ctx, forced, oldForced, oldVersion), service.ErrSchedulerBucketWriteFenced)
	for _, q := range []service.SchedulerBucket{bucket, forced, keep} {
		accounts, hit, err := other.GetSnapshot(ctx, q)
		require.NoError(t, err)
		require.True(t, hit)
		require.Len(t, accounts, 1)
		if q.GroupID == g {
			require.Equal(t, b.ID, accounts[0].ID)
		} else {
			require.Equal(t, removed.ID, accounts[0].ID)
			require.Equal(t, removed.GroupIDs, accounts[0].GroupIDs)
			require.Equal(t, removed.AccountGroups, accounts[0].AccountGroups)
		}
	}
	read, err := other.GetAccount(ctx, 10)
	require.NoError(t, err)
	require.NotNil(t, read)
	require.Equal(t, removed.GroupIDs, read.GroupIDs)

	// Restore has the reverse hazard: a stale projection need not contain G.
	repo.current.Store(&old)
	account, err = cache.FenceCandyMonitorAccount(ctx, 10)
	require.NoError(t, err)
	require.NoError(t, cache.SetAccount(ctx, account))
	require.ErrorIs(t, other.SetAccount(ctx, &removed), service.ErrSchedulerBucketWriteFenced)
	read, err = other.GetAccount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, old.GroupIDs, read.GroupIDs)

	// A confirmed later ordinary manual edit must be allowed to advance the
	// marker independently. The old payload must still be rejected afterwards.
	edited := removed
	edited.AccountGroups = []service.AccountGroup{{AccountID: 10, GroupID: h, Priority: 1}}
	repo.current.Store(&edited)
	require.NoError(t, other.SetAccount(ctx, &edited))
	require.ErrorIs(t, cache.SetAccount(ctx, &old), service.ErrSchedulerBucketWriteFenced)
	read, err = cache.GetAccount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, edited.AccountGroups, read.AccountGroups)
	require.NoError(t, cache.RetireBucket(ctx, forced))
	_, err = cache.FenceCandyMonitorBucket(ctx, forced)
	require.ErrorIs(t, err, service.ErrSchedulerBucketRetired)
}
