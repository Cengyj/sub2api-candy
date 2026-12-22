package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// CandyMonitorSlotCache is optional. A cache without the atomic reservation
// primitive cannot safely emulate it by reading the ordinary load projection.
type CandyMonitorSlotCache interface {
	CandyMonitorCapacity(context.Context, int64, int) (int, bool, error)
	AcquireCandyMonitorSlot(context.Context, int64, int, string) (bool, error)
	ReleaseCandyMonitorSlot(context.Context, int64, string) error
}

const candyMonitorSlotTimeout = 2 * time.Second

// CandyMonitorCapacity returns actual free business slots before reservation.
// A waiting user, stale ownership or an unverified probe registry is not idle.
func (s *ConcurrencyService) CandyMonitorCapacity(ctx context.Context, accountID int64, concurrency int) (int, bool) {
	return s.monitorCapacity(ctx, accountID, concurrency, nil)
}

func (s *ConcurrencyService) monitorCapacity(ctx context.Context, accountID int64, concurrency int, planOwners []string) (int, bool) {
	if s == nil || ctx == nil || ctx.Err() != nil || accountID <= 0 || concurrency <= 0 {
		return 0, false
	}
	cache, ok := s.cache.(CandyMonitorSlotCache)
	if !ok {
		return 0, false
	}
	queryCtx, cancel := context.WithTimeout(ctx, candyMonitorSlotTimeout)
	defer cancel()
	var free int
	var healthy bool
	var err error
	if planOwners == nil {
		free, healthy, err = cache.CandyMonitorCapacity(queryCtx, accountID, concurrency)
	} else {
		planner, ok := s.cache.(interface {
			CandyMonitorPlanCapacity(context.Context, int64, int, []string) (int, bool, error)
		})
		if !ok || len(planOwners) == 0 || len(planOwners) > 256 {
			return 0, false
		}
		free, healthy, err = planner.CandyMonitorPlanCapacity(queryCtx, accountID, concurrency, planOwners)
	}
	if err != nil || !healthy || queryCtx.Err() != nil || free < 0 || free > concurrency {
		return 0, false
	}
	return free, true
}

// AcquireCandyMonitorSlot never queues, bypasses unknown limits or consumes
// the last ordinary slot. A busy account is not a Redis error.
func (s *ConcurrencyService) AcquireCandyMonitorSlot(ctx context.Context, accountID int64, concurrency int) (*AcquireResult, error) {
	if s == nil || ctx == nil || accountID <= 0 || concurrency <= 1 {
		return &AcquireResult{}, nil
	}
	cache, ok := s.cache.(CandyMonitorSlotCache)
	if !ok {
		return nil, errors.New("candy monitor slot reservation unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := generateRequestID()
	op, cancel := context.WithTimeout(ctx, candyMonitorSlotTimeout)
	defer cancel()
	acquired, err := cache.AcquireCandyMonitorSlot(op, accountID, concurrency, id)
	if err != nil {
		return nil, err
	}
	if !acquired {
		return &AcquireResult{}, nil
	}
	release := sync.OnceFunc(func() {
		releaseCtx, done := context.WithTimeout(context.Background(), candyMonitorSlotTimeout)
		defer done()
		if err := cache.ReleaseCandyMonitorSlot(releaseCtx, accountID, id); err != nil {
			logger.LegacyPrintf("service.concurrency", "Warning: failed to release monitor slot for account %d: %v", accountID, err)
		}
	})
	if err := op.Err(); err != nil {
		release()
		return nil, err
	}
	return &AcquireResult{Acquired: true, ReleaseFunc: release}, nil
}
