package service

import (
	"context"
	"slices"
	"time"
)

const (
	candyWorkerLimit = 8
	candyScanLimit   = 16
)

// A single scheduler owns the queue. The database remains the source of
// truth. Replacing this snapshot never discards a pending database job.
type candyDispatchQueue struct {
	CandyMonitorBatch
	local, admitted int
}

func (q *candyDispatchQueue) started(id int64) {
	q.local++
	q.admitted++
	q.Leased = append(q.Leased, id)
}

func (q *candyDispatchQueue) finished(id int64) {
	q.local--
	// A scan may have already observed this completion. Never free another
	// replica's slot (or a slot now in use by another local job).
	if i := slices.Index(q.Leased, id); i >= 0 {
		q.Leased = slices.Delete(q.Leased, i, i+1)
	}
}

// Only a fully consumed batch whose workers have all released can ask
// for another scan on the existing tick. Busy, rejected and terminal
// jobs are not a reason to poll faster. Never infer a free remote slot.
// Advance by at most one regular tick. Back-to-back batches of fast
// responses can otherwise leave too little CPU time for gateway queries.
func (q *candyDispatchQueue) canAdvance(now, next time.Time) bool {
	return q.admitted == candyScanLimit && q.local == 0 && len(q.Leased) == 0 && len(q.Jobs) == 0 &&
		!now.Add(candyScanTick).Before(next)
}

func (q *candyDispatchQueue) take() (CandyMonitorJob, bool) {
	for i, j := range q.Jobs {
		// Even at the site limit, settle closed windows and terminal jobs.
		// The site's DB timestamp, never the worker's clock, establishes expiry.
		terminal := q.AsOf.After(j.LatestStart) || (j.Reason != "" && j.Reason != "budget_exhausted" && j.Reason != "cluster_busy")
		if !terminal && (len(q.Leased) >= q.Concurrency || q.local >= candyWorkerLimit) {
			continue
		}
		q.Jobs = slices.Delete(q.Jobs, i, i+1)
		return j, true
	}
	return CandyMonitorJob{}, false
}

func (s *CandyMonitorService) schedule(ctx context.Context) {
	// Only timer ticks reconcile memberships, advance periods and refresh
	// priority. A release just wakes this worker to try the next queued job.
	timer := time.NewTimer(candyScanTick)
	defer timer.Stop()
	var cadence candyScanCadence
	var wakeAfter time.Time
	var queue candyDispatchQueue
	finished := make(chan int64, candyWorkerLimit)
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-finished:
			queue.finished(id)
		case immediate := <-s.scanWake:
			cadence.next = time.Time{}
			// Wake an idle scheduler after a committed start. A burst of
			// policy edits cannot force more than one scan per regular tick.
			if immediate && s.enabled.Load() && !time.Now().Before(wakeAfter) {
				timer.Reset(0)
			}
			continue
		case <-timer.C:
			began := time.Now()
			if !s.enabled.Load() {
				timer.Reset(candyScanTick)
				queue.CandyMonitorBatch = CandyMonitorBatch{}
				continue
			}
			if queue.canAdvance(began, cadence.next) {
				cadence.next = time.Time{}
			}
			if !cadence.due(began) {
				timer.Reset(cadence.nextTick(began))
				continue
			}
			timer.Reset(candyScanTick)
			wakeAfter = began.Add(candyScanTick)
			scan, done := context.WithTimeout(ctx, 3*time.Second)
			queue.admitted = 0
			batch, err := s.store.ScanDue(scan, candyScanLimit)
			done()
			if err != nil {
				queue.CandyMonitorBatch = CandyMonitorBatch{}
				monitorFailure(ctx, "schedule", err)
				continue
			}
			queue.CandyMonitorBatch = batch
			cadence.observeBatch(time.Now(), batch)
			if next := cadence.nextScan(began); next.Before(began.Add(candyScanTick)) {
				timer.Reset(time.Until(next))
			}
		}
		s.fillCandyWorkers(ctx, &queue, finished)
	}
}

func (s *CandyMonitorService) fillCandyWorkers(ctx context.Context, queue *candyDispatchQueue, finished chan<- int64) {
	for ctx.Err() == nil && s.enabled.Load() {
		j, ok := queue.take()
		if !ok {
			break
		}
		check, stop := context.WithTimeout(ctx, 5*time.Second)
		var c CandyMonitorCheck
		var reason string
		if !queue.AsOf.After(j.LatestStart) {
			c, reason = s.precheck(check, j)
			// During multi-replica startup only: a live peer may not have
			// published its first probe yet. Leave this job pending for
			// the next scan. Never shift the window or treat it as ready.
			if c.waitForPeers && queue.AsOf.Add(time.Second).Before(j.LatestStart) {
				stop()
				continue
			}
		}
		// Re-read the job and enforce all live gates, including occupancy
		// under the site lock. A batch is never a dispatch capability.
		run, err := s.store.Claim(check, j, c, reason)
		stop()
		if err != nil {
			monitorFailure(ctx, "claim", err)
			continue
		}
		if run == nil {
			// Another replica may have won the very same batch. On a
			// missed live claim refresh occupancy once, rather than pushing
			// every remaining job's retry_at into the future.
			if (reason == "" || reason == "account_busy") && !queue.AsOf.After(j.LatestStart) && len(queue.Jobs) > 0 {
				refresh, cancel := context.WithTimeout(ctx, time.Second)
				queue.Leased, err = s.store.LeasedRuns(refresh)
				cancel()
				if err != nil {
					queue.CandyMonitorBatch = CandyMonitorBatch{}
					monitorFailure(ctx, "occupancy", err)
				}
			}
			continue
		}
		queue.started(run.ID)
		s.wg.Go(func() {
			// There are at most cap(finished) unacknowledged workers, even
			// when Stop has cancelled the scheduler and waits for accounting.
			var released int64
			defer func() { finished <- released }()
			if s.executeJob(ctx, *run) {
				released = run.ID
			}
		})
	}
}
