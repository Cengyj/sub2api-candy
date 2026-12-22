package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type monitorSlotCacheStub struct {
	ConcurrencyCache
	free              int
	healthy           bool
	err               error
	acquired          bool
	cancel            context.CancelFunc
	attempts          atomic.Int64
	releases          atomic.Int64
	issued, released  string
	releaseErr        error
	started, finished chan struct{}
}

func (m *monitorSlotCacheStub) CandyMonitorCapacity(context.Context, int64, int) (int, bool, error) {
	return m.free, m.healthy, m.err
}
func (m *monitorSlotCacheStub) AcquireCandyMonitorSlot(_ context.Context, _ int64, _ int, id string) (bool, error) {
	m.attempts.Add(1)
	m.issued = id
	if m.cancel != nil {
		m.cancel()
	}
	return m.acquired, m.err
}
func (m *monitorSlotCacheStub) ReleaseCandyMonitorSlot(ctx context.Context, _ int64, id string) error {
	m.releases.Add(1)
	m.released = id
	m.releaseErr = ctx.Err()
	if _, ok := ctx.Deadline(); !ok {
		m.releaseErr = errors.New("unbounded release")
	}
	return m.releaseErr
}
func (m *monitorSlotCacheStub) MaintainSlotLeases(ctx context.Context, ready chan<- struct{}) {
	close(ready)
	close(m.started)
	<-ctx.Done()
	close(m.finished)
}

func TestCandyMonitorServiceRejectsUnknownCapacity(t *testing.T) {
	ctx := t.Context()
	var oldCache struct{ ConcurrencyCache }
	unsupported := NewConcurrencyService(&oldCache)
	free, healthy := unsupported.CandyMonitorCapacity(ctx, 9, 3)
	require.Zero(t, free)
	require.False(t, healthy)
	slot, err := unsupported.AcquireCandyMonitorSlot(ctx, 9, 3)
	require.Error(t, err)
	require.Nil(t, slot)

	mock := &monitorSlotCacheStub{free: 2, healthy: true, acquired: true}
	svc := NewConcurrencyService(mock)
	for _, maxSlots := range []int{-1, 0, 1} {
		slot, err = svc.AcquireCandyMonitorSlot(ctx, 9, maxSlots)
		require.NoError(t, err)
		require.False(t, slot.Acquired)
	}
	require.Zero(t, mock.attempts.Load())
	for _, bad := range []int{-1, 4} {
		mock.free = bad
		free, healthy = svc.CandyMonitorCapacity(ctx, 9, 3)
		require.Zero(t, free)
		require.False(t, healthy)
	}
	mock.free = 2
	mock.err = errors.New("redis unavailable")
	free, healthy = svc.CandyMonitorCapacity(ctx, 9, 3)
	require.Zero(t, free)
	require.False(t, healthy)
	slot, err = svc.AcquireCandyMonitorSlot(ctx, 9, 3)
	require.ErrorIs(t, err, mock.err)
	require.Nil(t, slot)
}

func TestCandyMonitorServiceReleaseExactlyOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	mock := &monitorSlotCacheStub{acquired: true}
	svc := NewConcurrencyService(mock)
	slot, err := svc.AcquireCandyMonitorSlot(ctx, 9, 3)
	require.NoError(t, err)
	require.True(t, slot.Acquired)
	cancel()
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() { defer group.Done(); slot.ReleaseFunc() }()
	}
	group.Wait()
	require.EqualValues(t, 1, mock.releases.Load())
	require.NotEmpty(t, mock.issued)
	require.Equal(t, mock.issued, mock.released)
	require.NoError(t, mock.releaseErr)
	_, err = svc.AcquireCandyMonitorSlot(ctx, 9, 3)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 1, mock.attempts.Load())
}

func TestCandyMonitorServiceCancellationDuringClaim(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mock := &monitorSlotCacheStub{acquired: true, cancel: cancel}
	slot, err := NewConcurrencyService(mock).AcquireCandyMonitorSlot(ctx, 9, 3)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, slot)
	require.EqualValues(t, 1, mock.releases.Load())
	require.Equal(t, mock.issued, mock.released)
	require.NoError(t, mock.releaseErr)
}

func TestConcurrencyServiceStopJoinsLeaseWorker(t *testing.T) {
	mock := &monitorSlotCacheStub{started: make(chan struct{}), finished: make(chan struct{})}
	svc := NewConcurrencyService(mock)
	svc.StartSlotCleanupWorker(nil, 0)
	svc.StartSlotCleanupWorker(nil, 0)
	select {
	case <-mock.started:
	case <-time.After(time.Second):
		t.Fatal("lease worker did not start")
	}
	svc.Stop()
	select {
	case <-mock.finished:
	default:
		t.Fatal("stop returned before lease maintenance completed")
	}
	svc.Stop()
	svc.StartSlotCleanupWorker(nil, 0)
}
