package service

import (
	"context"
	"time"
)

func (s *CandyMonitorGuard) wakeControlRepair() {
	select {
	case s.repairWake <- struct{}{}:
	default:
	}
}

// The existing heartbeat wakes this worker only when there is a due job.
// Sites without any enrollment do not poll a second queue.
func (s *CandyMonitorGuard) repairControls(ctx context.Context) {
	defer s.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.repairWake:
		}
		for ctx.Err() == nil {
			claim, cancel := context.WithTimeout(ctx, 2*time.Second)
			job, err := s.store.ClaimControlSync(claim, s.deployment.ID)
			cancel()
			if err != nil || job == nil {
				break
			}
			work, finish := context.WithTimeout(ctx, 20*time.Second)
			ok := job.Control && s.reconcile(work, *job) == nil
			finish()
			write, end := context.WithTimeout(ctx, 2*time.Second)
			err = s.store.FinishControlSync(write, s.deployment.ID, *job, ok)
			end()
			if err != nil || !ok {
				// On cache or database trouble avoid a tight retry loop.
				break
			}
		}
	}
}

func (s *CandyMonitorGuard) controlGroups(affected []int64) []int64 {
	if s.snapshot.cfg.UsesSharedSimpleModePool() {
		return []int64{0}
	}
	// normalizeGroupIDs discards bucket 0 when any positive ID is present.
	// A bound account can become ungrouped as part of a later manual edit.
	return affected
}
