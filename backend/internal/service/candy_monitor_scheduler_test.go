//go:build unit

package service

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyMonitorSchedulerBackfillsWithoutReusingPermits(t *testing.T) {
	now := time.Now()
	q := candyDispatchQueue{CandyMonitorBatch: CandyMonitorBatch{
		AsOf: now, Concurrency: 2, Leased: []int64{101}, Jobs: []CandyMonitorJob{
			{ID: 1, LatestStart: now, Origin: "retest"},
			{ID: 2, LatestStart: now, Reason: "cluster_busy"},
			{ID: 3, LatestStart: now, Reason: "budget_exhausted"},
			{ID: 4, LatestStart: now.Add(-time.Microsecond)},
			{ID: 5, LatestStart: now, Reason: "config_changed"},
		},
	}}
	take := func(want int64) {
		t.Helper()
		j, ok := q.take()
		require.Equal(t, want != 0, ok)
		require.Equal(t, want, j.ID)
	}
	take(1)
	q.started(1)
	// Full, but expired and terminal work behind live jobs must drain.
	take(4)
	take(5)
	take(0)
	q.finished(1)
	take(2)
	q.started(2)
	// A scan has already observed 2 completing and a remote worker
	// taking its place. A late completion cannot displace the new owner.
	q.Leased = []int64{101, 102}
	q.finished(2)
	require.Equal(t, []int64{101, 102}, q.Leased)
	take(0)
	q.Leased = []int64{101}
	take(3)
	take(0)
	require.Zero(t, q.local)
}

func TestCandyMonitorSchedulerAdmissionLimit(t *testing.T) {
	q := candyDispatchQueue{CandyMonitorBatch: CandyMonitorBatch{Concurrency: 2,
		Jobs: []CandyMonitorJob{{ID: 1}}, Leased: []int64{11, 12, 13}}}
	// A live settings change can reduce capacity below the existing count.
	_, ok := q.take()
	require.False(t, ok)
	q.Leased = nil
	q.local = candyWorkerLimit
	_, ok = q.take()
	require.False(t, ok)
	q.finished(99)
	_, ok = q.take()
	require.True(t, ok)
}

type candyDispatchStore struct {
	*continuousRunnerStore
	claimed []int64
	checked int
	fail    bool
}

func (s *candyDispatchStore) Claim(_ context.Context, j CandyMonitorJob, _ CandyMonitorCheck, _ string) (*CandyMonitorJob, error) {
	s.claimed = append(s.claimed, j.ID)
	return nil, nil
}

func (s *candyDispatchStore) LeasedRuns(context.Context) ([]int64, error) {
	s.checked++
	if s.fail {
		return nil, context.DeadlineExceeded
	}
	return []int64{99}, nil
}

func TestCandyMonitorSchedulerLostClaimAndFullWorkers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		local int
		fail  bool
		want  []int64
		reads int
	}{
		{"lost to peer", 0, false, []int64{1, 17}, 1},
		{"peer holds account", 0, false, []int64{1, 17}, 1},
		{"uncertain capacity", 0, true, []int64{1}, 1},
		{"all local permits used", candyWorkerLimit, false, []int64{17}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			store := &candyDispatchStore{continuousRunnerStore: f.store, fail: tc.fail}
			f.service.store = store
			if tc.name == "peer holds account" {
				f.cache.busy = f.accounts.account.Concurrency - 1
			}
			q := candyDispatchQueue{local: tc.local, CandyMonitorBatch: CandyMonitorBatch{AsOf: time.Now(), Concurrency: 1}}
			for i := int64(1); i <= 17; i++ {
				j := f.job
				j.ID = i
				j.LatestStart = q.AsOf.Add(time.Minute)
				if i == 17 {
					j.LatestStart = q.AsOf.Add(-time.Microsecond)
				}
				q.Jobs = append(q.Jobs, j)
			}
			f.service.fillCandyWorkers(t.Context(), &q, make(chan int64, candyWorkerLimit))
			require.Equal(t, tc.want, store.claimed)
			require.Equal(t, tc.reads, store.checks)
			require.Equal(t, tc.reads, store.checked)
			require.Zero(t, f.sent)
		})
	}
}

func TestCandyMonitorSchedulerUnconfirmedRelease(t *testing.T) {
	q := candyDispatchQueue{CandyMonitorBatch: CandyMonitorBatch{Concurrency: 1, Jobs: []CandyMonitorJob{{ID: 3}}}}
	q.started(42)
	q.finished(0)
	require.Zero(t, q.local)
	require.Equal(t, []int64{42}, q.Leased)
	_, ok := q.take()
	require.False(t, ok)
}

func TestCandyMonitorSchedulerUsesDBPeriodOnlyAsWakeHint(t *testing.T) {
	local := time.Now()
	db := local.Add(-43 * time.Minute)
	var c candyScanCadence
	require.True(t, c.due(local))
	// Even when nothing was available, the next scan can pick up the
	// first staggered group. Neither the DB offset nor a slow response
	// should shift the next wake into the following second.
	c.observeBatch(local, CandyMonitorBatch{AsOf: db, NextDue: db.Add(400 * time.Millisecond)})
	require.Equal(t, local.Add(400*time.Millisecond), c.period)
	require.Equal(t, candyScanTick, c.nextTick(local))
	require.False(t, c.due(local.Add(250*time.Millisecond)))
	require.Equal(t, 150*time.Millisecond, c.nextTick(local.Add(250*time.Millisecond)))
	require.True(t, c.due(local.Add(500*time.Millisecond)))
	// Scanning the first group reveals the second, 100ms later.
	c.observeBatch(local.Add(500*time.Millisecond), CandyMonitorBatch{
		AsOf: db.Add(500 * time.Millisecond), NextDue: db.Add(600 * time.Millisecond),
		Jobs: []CandyMonitorJob{{ID: 1}},
	})
	require.True(t, c.due(local.Add(750*time.Millisecond)))
	require.True(t, c.period.IsZero())
	require.Equal(t, candyScanTick, c.nextTick(local.Add(750*time.Millisecond)))
	c.observeBatch(local.Add(750*time.Millisecond), CandyMonitorBatch{AsOf: db.Add(750 * time.Millisecond)})
	require.False(t, c.due(local.Add(time.Second)))
	require.True(t, c.due(local.Add(1750*time.Millisecond)))
}

type candyStartupProbe struct {
	*continuousProbeStore
	waiting bool
}

func (s *candyStartupProbe) ClaimReadiness(context.Context, string, int64) (bool, bool) {
	return !s.waiting, s.waiting
}

func TestCandyMonitorSchedulerRechecksPeerAtStartup(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	p := &candyStartupProbe{continuousProbeStore: f.probe, waiting: true}
	s := f.service
	s.guard.deployment.Replicas = 2
	s.probes.store = p
	now := time.Now()
	s.probes.warmUntil = now.Add(5 * time.Second)
	store := &candyDispatchStore{continuousRunnerStore: f.store}
	s.store = store
	job := f.job
	job.LatestStart = now.Add(119 * time.Second)
	job.ScheduledFor = now
	scan := func(asOf time.Time) {
		q := candyDispatchQueue{CandyMonitorBatch: CandyMonitorBatch{
			AsOf: asOf, Concurrency: 1, Jobs: []CandyMonitorJob{job},
		}}
		s.fillCandyWorkers(t.Context(), &q, make(chan int64, candyWorkerLimit))
		require.Zero(t, q.local)
		require.Empty(t, q.Leased)
	}
	scan(now)
	require.Empty(t, store.claimed)
	require.Zero(t, store.checks)
	p.waiting = false
	scan(now.Add(2 * time.Second))
	require.Equal(t, []int64{job.ID}, store.claimed)
	require.Equal(t, 1, store.checks)
	// A near-deadline window is never extended for another peer.
	p.waiting = true
	scan(job.LatestStart.Add(-500 * time.Millisecond))
	require.Equal(t, []int64{job.ID, job.ID}, store.claimed)
	require.Equal(t, 1, store.checks)
	require.Zero(t, f.sent)
}

type candyWakeStore struct {
	*continuousRunnerStore
	batch   CandyMonitorBatch
	claimed []int64
	scanMu  sync.Mutex
	scans   []time.Time
	release chan struct{}
}

func (s *candyWakeStore) scanTimes() []time.Time {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	return slices.Clone(s.scans)
}

func (s *candyWakeStore) ScanDue(_ context.Context, _ int) (CandyMonitorBatch, error) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	s.scans = append(s.scans, time.Now())
	if len(s.scans) == 1 {
		return s.batch, nil
	}
	return CandyMonitorBatch{AsOf: time.Now(), Concurrency: 1}, nil
}

func (s *candyWakeStore) Claim(_ context.Context, j CandyMonitorJob, _ CandyMonitorCheck, _ string) (*CandyMonitorJob, error) {
	s.claimed = append(s.claimed, j.ID)
	if len(s.claimed) == 1 {
		return &j, nil
	}
	return nil, nil
}

func (s *candyWakeStore) Complete(ctx context.Context, _ CandyMonitorJob, _ string) (bool, error) {
	select {
	case <-s.release:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestCandyMonitorSchedulerReleasesWithoutAnExtraScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newContinuousRunnerFixture(t)
		f.claim()
		now := time.Now()
		f.job.LatestStart = now.Add(time.Minute)
		next := f.job
		next.ID++
		db := now.Add(33 * time.Minute)
		store := &candyWakeStore{continuousRunnerStore: f.store, release: make(chan struct{}),
			batch: CandyMonitorBatch{Concurrency: 1, AsOf: db, NextDue: db.Add(650 * time.Millisecond), Jobs: []CandyMonitorJob{f.job, next}}}
		// Keep local and database job timestamps in the same domain for
		// the queue, deliberately offsetting the worker clock.
		for i := range store.batch.Jobs {
			store.batch.Jobs[i].LatestStart = db.Add(time.Minute)
		}
		s := f.service
		s.store = store
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.wg.Go(func() { s.schedule(ctx) })
		time.Sleep(candyScanTick)
		synctest.Wait()
		require.Equal(t, []int64{f.job.ID}, store.claimed)
		require.Equal(t, 1, f.sent)
		time.Sleep(100 * time.Millisecond)
		close(store.release)
		synctest.Wait()
		require.Equal(t, []int64{f.job.ID, next.ID}, store.claimed)
		require.Len(t, store.scanTimes(), 1, "a local completion should not reconcile the whole group")
		time.Sleep(550 * time.Millisecond)
		synctest.Wait()
		require.Equal(t, []time.Time{now.Add(candyScanTick), now.Add(900 * time.Millisecond)}, store.scanTimes())
		cancel()
		s.wg.Wait()
	})
}

func TestCandyMonitorFastCadenceBoundsPhaseCorrection(t *testing.T) {
	start := time.Now()
	var c candyScanCadence
	c.fastUntil = start.Add(time.Minute)
	// A slightly late 250 ms tick must not add the same lateness to
	// every subsequent second of a one-second policy.
	c.period = start.Add(217 * time.Millisecond)
	require.Equal(t, 217*time.Millisecond, c.nextScan(start).Sub(start))
	// A succession of distinct, almost-due targets may consume one
	// existing tick of slack, never turn into a tight scan loop.
	now := c.period
	for i := 1; i < 50; i++ {
		c.period = now.Add(time.Millisecond)
		next := c.nextScan(now)
		require.False(t, next.Before(start.Add(time.Duration(i)*candyScanTick)))
		require.False(t, next.After(now.Add(candyScanTick)))
		now = next
	}
	// A scan without a hint keeps the regular cadence.
	c.fastUntil = time.Time{}
	c.period = time.Time{}
	require.Equal(t, now.Add(candyScanTick), c.nextScan(now))
}

func TestCandyMonitorFastCadenceTracksOriginalSecond(t *testing.T) {
	start := time.Now()
	next := start.Add(178 * time.Millisecond)
	c := candyScanCadence{fastUntil: start.Add(2 * time.Minute)}
	var late time.Duration
	for i := 0; i < 240; i++ {
		if !start.Before(next) {
			if delay := start.Sub(next); delay > late {
				late = delay
			}
			next = next.Add(time.Second)
		}
		// Stand in for DB round-trip and operating-system timer jitter.
		c.period = next.Add(4 * time.Millisecond)
		start = c.nextScan(start).Add(3 * time.Millisecond)
	}
	require.LessOrEqual(t, late, 7*time.Millisecond)
}

func TestCandyMonitorSchedulerCoalescesCommittedStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newContinuousRunnerFixture(t)
		store := &candyWakeStore{continuousRunnerStore: f.store}
		s := f.service
		s.store = store
		s.scanWake = make(chan bool, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		s.wg.Go(func() { s.schedule(ctx) })
		time.Sleep(10 * time.Millisecond)
		s.scanWake <- true
		synctest.Wait()
		require.Equal(t, []time.Time{start.Add(10 * time.Millisecond)}, store.scanTimes())
		for i := 0; i < 20; i++ {
			time.Sleep(10 * time.Millisecond)
			s.scanWake <- true
			synctest.Wait()
		}
		require.Len(t, store.scanTimes(), 1)
		time.Sleep(50 * time.Millisecond)
		synctest.Wait()
		require.Len(t, store.scanTimes(), 2)
		time.Sleep(350 * time.Millisecond)
		s.scanWake <- false
		synctest.Wait()
		require.Len(t, store.scanTimes(), 2, "a control start can await guard registration")
		time.Sleep(150 * time.Millisecond)
		synctest.Wait()
		require.Len(t, store.scanTimes(), 3)
		s.enabled.Store(false)
		time.Sleep(300 * time.Millisecond)
		s.scanWake <- true
		synctest.Wait()
		require.Len(t, store.scanTimes(), 3, "an old start must not override a stop")
		cancel()
		s.wg.Wait()
	})
}

func TestCandyMonitorSchedulerDrainsOnlyFullClaimedBatches(t *testing.T) {
	var q candyDispatchQueue
	now := time.Now()
	next := now.Add(candyScanTick)
	for i := int64(1); i <= candyScanLimit; i++ {
		require.False(t, q.canAdvance(now, next))
		q.started(i)
		require.False(t, q.canAdvance(now, next))
		q.finished(i)
	}
	require.True(t, q.canAdvance(now, next))
	require.False(t, q.canAdvance(now, next.Add(time.Nanosecond)), "at most one tick early")
	require.False(t, q.canAdvance(now, now.Add(2*candyScanTick)))
	q.Jobs = []CandyMonitorJob{{ID: 93}}
	require.False(t, q.canAdvance(now, next))
	q.Jobs = nil
	q.Leased = []int64{97}
	require.False(t, q.canAdvance(now, next), "a remote or uncertain release must not accelerate the scan")
	q.Leased = nil
	q.admitted = 0
	require.False(t, q.canAdvance(now, next))
	// On a failed accounting confirmation the worker reports no ID.
	// Keep the lease until a fresh DB read, even on the final job.
	q.admitted = candyScanLimit - 1
	q.started(53)
	q.finished(0)
	require.False(t, q.canAdvance(now, next))
	require.Equal(t, []int64{53}, q.Leased)
}
