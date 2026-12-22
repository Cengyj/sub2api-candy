package repository

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func testMonitorCache(t *testing.T) (*concurrencyCache, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	cache, ok := NewConcurrencyCache(client, 1, 120).(*concurrencyCache)
	require.True(t, ok)
	return cache, server
}

func registerTestMonitorOwner(t *testing.T, c *concurrencyCache) {
	t.Helper()
	c.owners.running.Store(true)
	require.NoError(t, c.maintainSlots(t.Context(), false))
	now, err := c.redisUnixSeconds(t.Context())
	require.NoError(t, err)
	_, ready := candyprobe.Keys(7)
	require.NoError(t, c.rdb.ZAdd(t.Context(), ready, redis.Z{Member: c.owners.instance, Score: float64(now + 12)}).Err())
}

func TestCandyMonitorSlotBoundaries(t *testing.T) {
	c, _ := testMonitorCache(t)
	registerTestMonitorOwner(t, c)
	svc := service.NewConcurrencyService(c)
	ctx := t.Context()
	check := func(limit, expected int, healthy bool) {
		t.Helper()
		free, ok := svc.CandyMonitorCapacity(ctx, 7, limit)
		require.Equal(t, healthy, ok)
		require.Equal(t, expected, free)
	}
	reject := func(limit int) {
		t.Helper()
		slot, err := svc.AcquireCandyMonitorSlot(ctx, 7, limit)
		require.NoError(t, err)
		require.False(t, slot.Acquired)
		require.Nil(t, slot.ReleaseFunc)
	}
	for _, limit := range []int{-1, 0, 1} {
		reject(limit)
	}
	check(1, 1, true)
	waitCtx, cancel := context.WithCancel(ctx)
	ok, err := svc.IncrementAccountWaitCount(waitCtx, 7, 2)
	require.NoError(t, err)
	require.True(t, ok)
	check(3, 0, false)
	reject(3)
	cancel()
	svc.DecrementAccountWaitCount(waitCtx, 7)
	check(3, 3, true)

	ok, err = c.AcquireLiveLease(ctx, 7, 3, 8, 3, 9, "live", false)
	require.NoError(t, err)
	require.True(t, ok)
	check(3, 2, true)
	reject(2)
	ok, err = c.AcquireAccountSlot(ctx, 7, 3, "business")
	require.NoError(t, err)
	require.True(t, ok)
	check(3, 1, true)
	reject(3)
	require.NoError(t, c.ReleaseLiveLease(ctx, 7, 8, 9, "live"))

	slot, err := svc.AcquireCandyMonitorSlot(ctx, 7, 3)
	require.NoError(t, err)
	require.True(t, slot.Acquired)
	check(3, 1, true)
	reject(3)
	ok, err = c.AcquireAccountSlot(ctx, 7, 3, "last-business")
	require.NoError(t, err)
	require.True(t, ok)
	check(3, 0, true)
	slot.ReleaseFunc()
	slot.ReleaseFunc()
	check(3, 1, true)
	require.Equal(t, []string{"business", "last-business"}, c.rdb.ZRange(ctx, accountSlotKey(7), 0, -1).Val())
	require.Zero(t, c.rdb.Exists(ctx, monitorActiveKey(7)).Val())
}

func TestCandyMonitorOwnershipAndProbeReadiness(t *testing.T) {
	c, _ := testMonitorCache(t)
	ctx := t.Context()
	blocked := func() {
		t.Helper()
		ok, err := c.AcquireCandyMonitorSlot(ctx, 7, 4, "monitor")
		require.NoError(t, err)
		require.False(t, ok)
		require.Zero(t, c.rdb.Exists(ctx, accountSlotKey(7), monitorActiveKey(7)).Val())
	}
	blocked()
	c.owners.running.Store(true)
	blocked()
	require.NoError(t, c.maintainSlots(ctx, false))
	blocked()
	registerTestMonitorOwner(t, c)
	now, err := c.redisUnixSeconds(ctx)
	require.NoError(t, err)
	busy, ready := candyprobe.Keys(7)
	zadd := func(key, member string, at int64) {
		t.Helper()
		require.NoError(t, c.rdb.ZAdd(ctx, key, redis.Z{Member: member, Score: float64(at)}).Err())
	}
	zadd(slotOwnersKey, "second", now)
	blocked()
	zadd(ready, "second", now)
	blocked()
	zadd(ready, "second", now+10)
	zadd(slotOwnersKey, "second", now-16)
	blocked()
	zadd(slotOwnersKey, "second", now)
	zadd(busy, "test-in-flight", now+180)
	blocked()
	zadd(busy, "test-in-flight", now-1)
	require.NoError(t, c.rdb.Set(ctx, slotUncertainKey, "1", time.Minute).Err())
	blocked()
	require.NoError(t, c.rdb.Del(ctx, slotUncertainKey).Err())
	require.NoError(t, c.rdb.Set(ctx, accountWaitKey(7), "bad-counter", time.Minute).Err())
	blocked()
	require.NoError(t, c.rdb.Del(ctx, accountWaitKey(7)).Err())
	ok, err := c.AcquireCandyMonitorSlot(ctx, 7, 4, "monitor")
	require.NoError(t, err)
	require.True(t, ok)
	// Neither stale release nor extra capacity may admit a second monitor.
	require.NoError(t, c.ReleaseCandyMonitorSlot(ctx, 7, "older-monitor"))
	ok, err = c.AcquireCandyMonitorSlot(ctx, 7, 4, "second-monitor")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, "monitor", c.rdb.Get(ctx, monitorActiveKey(7)).Val())
	require.NoError(t, c.ReleaseCandyMonitorSlot(ctx, 7, "monitor"))
}

func TestConcurrencyWaitersKeepIndependentOwnersAfterFailure(t *testing.T) {
	c, server := testMonitorCache(t)
	registerTestMonitorOwner(t, c)
	ctx := t.Context()
	svc := service.NewConcurrencyService(c)
	first, finish := context.WithCancel(ctx)
	defer finish()
	ok, err := svc.IncrementAccountWaitCount(first, 7, 5)
	require.NoError(t, err)
	require.True(t, ok)
	failed, cancel := context.WithCancel(ctx)
	defer cancel()
	server.SetError("ERR wait writes unavailable")
	ok, err = svc.IncrementAccountWaitCount(failed, 7, 5)
	require.NoError(t, err)
	require.True(t, ok, "business wait still fails open")
	server.SetError("")
	svc.DecrementAccountWaitCount(failed, 7)
	require.Equal(t, "1", c.rdb.Get(ctx, accountWaitKey(7)).Val())
	svc.DecrementAccountWaitCount(first, 7)
	require.Equal(t, "0", c.rdb.Get(ctx, accountWaitKey(7)).Val())
	_, healthy := svc.CandyMonitorCapacity(ctx, 7, 3)
	require.False(t, healthy, "an unrecorded waiter may still be alive")
	require.NoError(t, c.maintainSlots(ctx, true))
	require.Positive(t, c.rdb.TTL(ctx, slotUncertainKey).Val())
	// A healthy peer must observe the same quiet period.
	peer, isCache := NewConcurrencyCache(c.rdb, 1, 120).(*concurrencyCache)
	require.True(t, isCache)
	peer.owners.instance = "other"
	registerTestMonitorOwner(t, peer)
	_, healthy = service.NewConcurrencyService(peer).CandyMonitorCapacity(ctx, 7, 3)
	require.False(t, healthy)
}

func TestConcurrencyWaitersAbandonedOwnerDoesNotSurviveHotQueue(t *testing.T) {
	c, server := testMonitorCache(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)
	server.SetTime(start)
	abandoned, cancel := context.WithCancel(ctx)
	defer cancel()
	ok, err := c.IncrementAccountWaitCount(abandoned, 7, 2)
	require.NoError(t, err)
	require.True(t, ok)
	server.SetTime(start.Add(70 * time.Second))
	current, done := context.WithCancel(ctx)
	defer done()
	ok, err = c.IncrementAccountWaitCount(current, 7, 2)
	require.NoError(t, err)
	require.True(t, ok)
	server.SetTime(start.Add(126 * time.Second))
	third, end := context.WithCancel(ctx)
	defer end()
	ok, err = c.IncrementAccountWaitCount(third, 7, 2)
	require.NoError(t, err)
	require.True(t, ok, "only the abandoned wait is reaped")
	require.NoError(t, c.DecrementAccountWaitCount(abandoned, 7))
	require.Equal(t, "2", c.rdb.Get(ctx, accountWaitKey(7)).Val())
	require.NoError(t, c.DecrementAccountWaitCount(third, 7))
	require.NoError(t, c.DecrementAccountWaitCount(current, 7))
	require.Equal(t, "0", c.rdb.Get(ctx, accountWaitKey(7)).Val())
}

func TestConcurrencySlotKeepaliveCrossesShortTTLAndNeverResurrects(t *testing.T) {
	c, server := testMonitorCache(t)
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Second)
	server.SetTime(base)
	registerTestMonitorOwner(t, c)
	ok, err := c.AcquireAccountSlot(ctx, 7, 3, "regular")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.AcquireUserSlot(ctx, 8, 3, "user")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.AcquireCandyMonitorSlot(ctx, 7, 3, "monitor")
	require.NoError(t, err)
	require.True(t, ok)
	start := time.Now()
	for i := 1; i <= 3; i++ {
		elapsed := time.Duration(i) * 30 * time.Second
		server.FastForward(30 * time.Second)
		server.SetTime(base.Add(elapsed))
		require.NoError(t, c.renewSlots(ctx, start.Add(elapsed)))
		n, err := c.GetAccountConcurrency(ctx, 7)
		require.NoError(t, err)
		require.Equal(t, 2, n)
		n, err = c.GetUserConcurrency(ctx, 8)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
	require.NoError(t, c.ReleaseCandyMonitorSlot(ctx, 7, "monitor"))
	require.NoError(t, c.ReleaseUserSlot(ctx, 8, "user"))
	// A refresh captured before release must never add a missing ID.
	require.NoError(t, renewHeldSlots.Run(ctx, c.rdb, []string{accountSlotKey(7), userSlotKey(8)}, 60, "monitor", "user").Err())
	require.Equal(t, []string{"regular"}, c.rdb.ZRange(ctx, accountSlotKey(7), 0, -1).Val())
	require.Zero(t, c.rdb.Exists(ctx, userSlotKey(8)).Val())
	server.FastForward(61 * time.Second)
	server.SetTime(base.Add(151 * time.Second))
	require.Error(t, c.renewSlots(ctx, start.Add(151*time.Second)))
	require.Zero(t, c.rdb.Exists(ctx, accountSlotKey(7)).Val())
	require.NoError(t, c.ReleaseAccountSlot(ctx, 7, "regular"))
	require.Empty(t, c.owners.active)
}

func TestCandyMonitorSlotContention(t *testing.T) {
	c, _ := testMonitorCache(t)
	testMonitorSlotContention(t, c)
}

func testMonitorSlotContention(t *testing.T, c *concurrencyCache) {
	t.Helper()
	registerTestMonitorOwner(t, c)
	// A cloned Redis client must not lose the integration key namespace
	// between publishing owner liveness and checking probe readiness.
	free, healthy, err := c.CandyMonitorCapacity(t.Context(), 7, 8)
	require.NoError(t, err)
	require.True(t, healthy)
	require.Equal(t, 8, free)
	var workers sync.WaitGroup
	start := make(chan struct{})
	var success, failed atomic.Int64
	for i := range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			ok, err := c.AcquireCandyMonitorSlot(t.Context(), 7, 8, fmt.Sprintf("round-%d", i))
			if err != nil {
				failed.Add(1)
			} else if ok {
				success.Add(1)
			}
		}()
	}
	close(start)
	workers.Wait()
	require.Zero(t, failed.Load())
	require.EqualValues(t, 1, success.Load())
	require.EqualValues(t, 1, c.rdb.ZCard(t.Context(), accountSlotKey(7)).Val())
	id, err := c.rdb.Get(t.Context(), monitorActiveKey(7)).Result()
	require.NoError(t, err)
	require.NoError(t, c.ReleaseCandyMonitorSlot(t.Context(), 7, id))
	require.Empty(t, c.owners.active)
}

func TestConcurrencyLostMemberContinuesToQuarantineUntilRelease(t *testing.T) {
	c, _ := testMonitorCache(t)
	registerTestMonitorOwner(t, c)
	ctx := t.Context()
	ok, err := c.AcquireAccountSlot(ctx, 7, 2, "still-running")
	require.NoError(t, err)
	require.True(t, ok)
	token := slotToken{accountSlotKey(7), "still-running"}
	require.NoError(t, c.rdb.Del(ctx, token.key).Err())
	life := c.owners.active[token]
	life.next = time.Time{}
	c.owners.active[token] = life
	require.Error(t, c.maintainSlots(ctx, true))
	require.Positive(t, c.rdb.TTL(ctx, slotUncertainKey).Val())
	require.NoError(t, c.rdb.Del(ctx, slotUncertainKey).Err())
	require.Error(t, c.maintainSlots(ctx, true))
	require.Positive(t, c.rdb.TTL(ctx, slotUncertainKey).Val(), "loss must outlive a single failed refresh")
	require.Zero(t, c.rdb.Exists(ctx, token.key).Val(), "do not manufacture a new owner")
	require.NoError(t, c.ReleaseAccountSlot(ctx, 7, "still-running"))
	require.NoError(t, c.maintainSlots(ctx, true))
	require.Empty(t, c.owners.active)
}

func TestConcurrencyOwnerRecoveryRequiresFreshRoster(t *testing.T) {
	c, _ := testMonitorCache(t)
	ctx := t.Context()
	registerTestMonitorOwner(t, c)
	now, err := c.redisUnixSeconds(ctx)
	require.NoError(t, err)
	require.NoError(t, c.rdb.ZAdd(ctx, slotOwnersKey,
		redis.Z{Member: "dead", Score: float64(now - ownerGraceSeconds)},
		redis.Z{Member: "peer", Score: float64(now - 2)},
	).Err())
	require.NoError(t, c.maintainSlots(ctx, true))
	require.ErrorIs(t, c.rdb.ZScore(ctx, slotOwnersKey, "dead").Err(), redis.Nil)
	require.NoError(t, c.rdb.ZScore(ctx, slotOwnersKey, "peer").Err())
	require.NoError(t, c.rdb.Del(ctx, slotOwnersKey).Err())
	require.NoError(t, c.maintainSlots(ctx, true))
	require.Positive(t, c.rdb.TTL(ctx, slotUncertainKey).Val())
	require.NoError(t, c.rdb.Set(ctx, slotUncertainKey, "1", 5*time.Minute).Err())
	c.quarantine(ownerGraceSeconds)
	require.Greater(t, c.rdb.TTL(ctx, slotUncertainKey).Val(), 4*time.Minute)
}

func TestConcurrencyNoMonitorAfterRedisReadFailure(t *testing.T) {
	c, server := testMonitorCache(t)
	registerTestMonitorOwner(t, c)
	ctx := t.Context()
	server.SetError("ERR loading")
	_, ok, err := c.CandyMonitorCapacity(ctx, 7, 4)
	require.Error(t, err)
	require.False(t, ok)
	server.SetError("")
	reserved, err := c.AcquireCandyMonitorSlot(ctx, 7, 4, "after-outage")
	require.NoError(t, err)
	require.False(t, reserved)
	require.Zero(t, c.rdb.Exists(ctx, accountSlotKey(7)).Val())
}

func TestConcurrencyWaitersMigrateLegacyWithoutExtendingOldDebt(t *testing.T) {
	c, server := testMonitorCache(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	server.SetTime(now)
	key := accountWaitKey(7)
	require.NoError(t, c.rdb.Set(ctx, key, 2, 30*time.Second).Err())
	wait1, finish1 := context.WithCancel(ctx)
	defer finish1()
	ok, err := c.IncrementAccountWaitCount(wait1, 7, 3)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "3", c.rdb.Get(ctx, key).Val())
	server.SetTime(now.Add(31 * time.Second))
	wait2, finish2 := context.WithCancel(ctx)
	defer finish2()
	ok, err = c.IncrementAccountWaitCount(wait2, 7, 3)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "2", c.rdb.Get(ctx, key).Val(), "the legacy counter expired without clearing either new waiter")
}

func TestConcurrencyWaitersLegacyDecrementPreservesSharedReferences(t *testing.T) {
	c, server := testMonitorCache(t)
	ctx := context.Background() // two refs under a single process-local owner
	now := time.Now().UTC().Truncate(time.Second)
	server.SetTime(now)
	key := waitQueueKey(7)
	require.NoError(t, c.rdb.Set(ctx, key, 1, 120*time.Second).Err())
	advance := func(d time.Duration) {
		now = now.Add(d)
		server.FastForward(d)
		server.SetTime(now)
	}
	advance(100 * time.Second)
	for range 2 {
		ok, err := c.IncrementWaitCount(ctx, 7, 3)
		require.NoError(t, err)
		require.True(t, ok)
	}
	advance(5 * time.Second)
	require.NoError(t, c.rdb.Decr(ctx, key).Err()) // old process cancels at t=105
	advance(16 * time.Second)
	ok, err := c.IncrementWaitCount(ctx, 7, 2)
	require.NoError(t, err)
	require.False(t, ok, "legacy expiry must not release either active reference")
	require.Equal(t, "2", c.rdb.Get(ctx, key).Val())
	require.ErrorIs(t, c.rdb.HGet(ctx, key+":owners", "legacy").Err(), redis.Nil)
	for range 2 {
		require.NoError(t, c.DecrementWaitCount(ctx, 7))
	}
	require.Equal(t, "0", c.rdb.Get(ctx, key).Val())
}

func TestConcurrencyKeeperOwnsOnlyItsHeartbeat(t *testing.T) {
	c, _ := testMonitorCache(t)
	ctx := t.Context()
	now, err := c.redisUnixSeconds(ctx)
	require.NoError(t, err)
	require.NoError(t, c.rdb.ZAdd(ctx, slotOwnersKey, redis.Z{Member: "peer", Score: float64(now)}).Err())
	svc := service.NewConcurrencyService(c)
	svc.StartSlotCleanupWorker(nil, 0)
	t.Cleanup(svc.Stop)
	require.True(t, c.owners.running.Load())
	require.Eventually(t, func() bool {
		return c.rdb.ZScore(ctx, slotOwnersKey, c.owners.instance).Err() == nil
	}, time.Second, 10*time.Millisecond)
	svc.Stop()
	require.False(t, c.owners.running.Load())
	require.Equal(t, []string{"peer"}, c.rdb.ZRange(ctx, slotOwnersKey, 0, -1).Val())
}

// Local registry cost only. Redis I/O is covered by the integration suite.
func BenchmarkConcurrencyOwnership(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("slots=%d", size), func(b *testing.B) {
			c := &concurrencyCache{owners: newSlotOwnership(), slotTTLSeconds: 60}
			c.owners.running.Store(true)
			ctx := b.Context()
			for i := range size {
				if err := c.holdSlot(ctx, "slot", fmt.Sprintf("s-%d", i), false); err != nil {
					b.Fatal(err)
				}
			}
			now := time.Now()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := c.renewSlots(ctx, now); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestCandyMonitorStoppedPlanCannotAdmit(t *testing.T) {
	c, server := testMonitorCache(t)
	ctx := t.Context()
	registerTestMonitorOwner(t, c)
	busy, ready := candyprobe.Keys(7)
	require.NoError(t, c.rdb.Del(ctx, ready).Err())
	now, err := c.redisUnixSeconds(ctx)
	require.NoError(t, err)
	_, err = server.ZAdd(slotOwnersKey, float64(now), "second")
	require.NoError(t, err)
	peers := []string{c.owners.instance, "second"}
	check := func(roster []string, want int, ok bool) {
		t.Helper()
		free, healthy, err := c.CandyMonitorPlanCapacity(ctx, 7, 3, roster)
		require.NoError(t, err)
		require.Equal(t, ok, healthy)
		require.Equal(t, want, free)
	}
	check(peers, 3, true)
	check(nil, 0, false)
	check(peers[:1], 0, false)
	check([]string{peers[0], peers[0]}, 0, false)
	check([]string{peers[0], "missing"}, 0, false)
	_, healthy, err := c.CandyMonitorCapacity(ctx, 7, 3)
	require.NoError(t, err)
	require.False(t, healthy)
	acquired, err := c.AcquireCandyMonitorSlot(ctx, 7, 3, "attempt")
	require.NoError(t, err)
	require.False(t, acquired)
	result, _, err := c.monitorSlotCheck(ctx, 7, 3, "never-admit", peers)
	require.NoError(t, err)
	require.Equal(t, int64(-1), result)
	require.Zero(t, c.rdb.Exists(ctx, ready, accountSlotKey(7), monitorActiveKey(7)).Val())
	require.NoError(t, c.rdb.Set(ctx, accountWaitKey(7), "1", time.Minute).Err())
	check(peers, 0, false)
	require.NoError(t, c.rdb.Del(ctx, accountWaitKey(7)).Err())
	require.NoError(t, c.rdb.Set(ctx, slotUncertainKey, "1", time.Minute).Err())
	check(peers, 0, false)
	require.NoError(t, c.rdb.Del(ctx, slotUncertainKey).Err())
	_, err = server.ZAdd(busy, float64(now+10), "probe")
	require.NoError(t, err)
	check(peers, 0, false)
	require.NoError(t, c.rdb.Del(ctx, busy).Err())
	_, err = server.ZAdd(accountSlotKey(7), float64(now), "business")
	require.NoError(t, err)
	check(peers, 2, true)
	_, err = server.ZAdd(slotOwnersKey, float64(now-120), "second")
	require.NoError(t, err)
	check(peers, 0, false)
	require.Equal(t, []string{"business"}, c.rdb.ZRange(ctx, accountSlotKey(7), 0, -1).Val())
}

func TestCandyMonitorStoppedPlanFailureDoesNotQuarantine(t *testing.T) {
	c, _ := testMonitorCache(t)
	ctx := t.Context()
	registerTestMonitorOwner(t, c)
	// A malformed waiting queue rejects the estimate without a global hold.
	key := accountWaitKey(7)
	require.NoError(t, c.rdb.LPush(ctx, key, "unexpected").Err())
	_, healthy, err := c.CandyMonitorPlanCapacity(ctx, 7, 3, []string{c.owners.instance})
	require.Error(t, err)
	require.False(t, healthy)
	require.Zero(t, c.owners.uncertainUntil.Load())
	require.Zero(t, c.rdb.Exists(ctx, slotUncertainKey).Val())
	require.NoError(t, c.rdb.Del(ctx, key).Err())
	free, healthy, err := c.CandyMonitorCapacity(ctx, 7, 3)
	require.NoError(t, err)
	require.True(t, healthy)
	require.Equal(t, 3, free)
}
