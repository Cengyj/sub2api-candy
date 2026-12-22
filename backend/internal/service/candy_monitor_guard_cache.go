package service

import (
	"context"
	"errors"
	"slices"
)

var errCandyGuardSnapshot = errors.New("candy monitor snapshot not confirmed")

// Implemented by the shared scheduler cache. Advancing an open bucket's
// epoch leaves its active pointer and its retirement state untouched.
type candyMonitorProjectionCache interface {
	ConfigureCandyMonitorProjectionGuard(AccountRepository, func() bool)
	CandyMonitorProjectionEnabled() bool
	FenceCandyMonitorBucket(context.Context, SchedulerBucket) (SchedulerBucketWriteToken, error)
	FenceCandyMonitorAccount(context.Context, int64) (*Account, error)
	ConfirmCandyMonitorEmptyBucket(context.Context, SchedulerBucketWriteToken) error
}

// Rebuild only the affected OpenAI buckets with their existing lifecycle and
// fencing semantics. Both stale writes and dropped cache entries must fail the
// acknowledgement. The repository checks the action revision again at finish.
func (s *CandyMonitorGuard) reconcile(ctx context.Context, job CandyGuardSync) error {
	snapshot := s.snapshot
	if snapshot == nil || snapshot.accountRepo == nil || snapshot.cache == nil || s.gateway == nil || s.openAI == nil ||
		job.ActionID <= 0 || job.Revision <= 0 || job.AccountID <= 0 || !slices.Contains(job.Affected, job.GroupID) {
		return errCandyGuardSnapshot
	}
	var previous int64
	groups := job.Affected
	if job.Control {
		if job.GroupID != 0 {
			return errCandyGuardSnapshot
		}
		previous = -1
		groups = s.controlGroups(job.Affected)
	} else if snapshot.cfg.UsesSharedSimpleModePool() || job.GroupID <= 0 || len(job.Affected) > 256 {
		return errCandyGuardSnapshot
	}
	for _, id := range job.Affected {
		if id <= previous {
			return errCandyGuardSnapshot
		}
		previous = id
	}
	// Even a Redis failure should not preserve an obsolete local directory.
	defer s.invalidateLocalCatalogs(job.Affected)
	buckets := snapshot.bucketsForPlatform(PlatformOpenAI, groups, nil)
	fences, ok := snapshot.cache.(candyMonitorProjectionCache)
	if !ok || !fences.CandyMonitorProjectionEnabled() || len(buckets) != 2*len(groups) {
		return errCandyGuardSnapshot
	}
	tasks := make([]schedulerBucketWriteTask, 0, len(buckets))
	for _, bucket := range buckets {
		token, err := fences.FenceCandyMonitorBucket(ctx, bucket)
		if job.Control && errors.Is(err, ErrSchedulerBucketRetired) && snapshot.candyGroupInactive(ctx, bucket.GroupID) {
			// Never reopen a group deleted or disabled by an administrator.
			continue
		}
		if err != nil || !token.ValidFor(bucket) {
			return errCandyGuardSnapshot
		}
		// Later misses must not join a pre-change loader on this process.
		snapshot.fallbackLoads.Forget(bucket.String())
		tasks = append(tasks, schedulerBucketWriteTask{bucket: bucket, token: token})
	}
	account, err := fences.FenceCandyMonitorAccount(ctx, job.AccountID)
	removed := job.Control && errors.Is(err, ErrAccountNotFound)
	if !removed {
		if err != nil || account == nil || account.ID != job.AccountID {
			return errCandyGuardSnapshot
		}
		if err = snapshot.cache.SetAccount(ctx, account); err != nil {
			return errCandyGuardSnapshot
		}
	}
	if err = snapshot.rebuildPreparedBucketTasks(ctx, tasks, "candy_monitor", true, newSchedulerAccountQueryCache(tasks)); err != nil {
		return errCandyGuardSnapshot
	}
	// Re-read persisted membership instead of relying on the pre-write list or
	// the scheduler outbox watermark. Single/forced use the same DB predicate.
	var expected []Account
	for i, task := range tasks {
		bucket := task.bucket
		if i == 0 || tasks[i-1].bucket.GroupID != bucket.GroupID {
			expected, err = snapshot.loadAccountsFromDB(ctx, bucket, false)
			if err != nil {
				return errCandyGuardSnapshot
			}
		}
		if len(expected) == 0 {
			// GetSnapshot deliberately treats empty rosters as misses. Only
			// an active, ready, fenced empty roster proves successful repair.
			if fences.ConfirmCandyMonitorEmptyBucket(ctx, task.token) != nil {
				return errCandyGuardSnapshot
			}
			continue
		}
		actual, hit, err := snapshot.cache.GetSnapshot(ctx, bucket)
		if err != nil || !hit || !candyGuardBucketMatches(bucket.GroupID, expected, actual) {
			return errCandyGuardSnapshot
		}
	}
	actual, err := snapshot.cache.GetAccount(ctx, job.AccountID)
	if err != nil || (removed && actual != nil) || (!removed && !candyGuardAccountMatches(account, actual)) {
		return errCandyGuardSnapshot
	}
	return ctx.Err()
}

func (s *SchedulerSnapshotService) candyGroupInactive(ctx context.Context, id int64) bool {
	if id <= 0 || s.groupRepo == nil {
		return false
	}
	g, err := s.groupRepo.GetByIDLite(ctx, id)
	return errors.Is(err, ErrGroupNotFound) || (err == nil && g != nil && g.ID == id && g.Hydrated && !g.IsActive())
}

func candyGuardBucketMatches(groupID int64, expected []Account, actual []*Account) bool {
	if len(actual) != len(expected) {
		return false
	}
	pending := make(map[int64]*Account, len(expected))
	for i := range expected {
		pending[expected[i].ID] = &expected[i]
	}
	for _, account := range actual {
		if account == nil || account.ID <= 0 || (groupID > 0 && !slices.Contains(account.GroupIDs, groupID)) ||
			!candyGuardAccountMatches(pending[account.ID], account) {
			return false
		}
		delete(pending, account.ID)
	}
	return len(pending) == 0
}

func candyGuardAccountMatches(expected, actual *Account) bool {
	if expected == nil || actual == nil || actual.ID != expected.ID ||
		actual.Platform != expected.Platform || actual.Status != expected.Status ||
		actual.Schedulable != expected.Schedulable || actual.Priority != expected.Priority ||
		len(actual.AccountGroups) != len(expected.AccountGroups) || len(actual.GroupIDs) != len(expected.GroupIDs) {
		return false
	}
	// Equal-priority memberships need not be returned in the same order.
	if !slices.Equal(actual.GroupIDs, expected.GroupIDs) {
		a, b := slices.Clone(actual.GroupIDs), slices.Clone(expected.GroupIDs)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			return false
		}
	}
	for _, want := range expected.AccountGroups {
		if !slices.ContainsFunc(actual.AccountGroups, func(g AccountGroup) bool {
			return want.AccountID == g.AccountID && want.GroupID == g.GroupID &&
				want.Priority == g.Priority && want.CreatedAt.Equal(g.CreatedAt)
		}) {
			return false
		}
	}
	return true
}

func (s *CandyMonitorGuard) invalidateLocalCatalogs(ids []int64) {
	for _, id := range ids {
		s.gateway.InvalidateAvailableModelsCache(&id, "")
		s.gateway.modelAvailabilityDiagCache.invalidateGroup(id)
		s.openAI.modelAvailabilityDiagCache.invalidateGroup(id)
		s.invalidateVideoOptIn(openAIVideoOptInCacheKey{hasGroup: true, groupID: id})
		if id == 0 {
			s.invalidateVideoOptIn(openAIVideoOptInCacheKey{})
			s.invalidateVideoOptIn(openAIVideoOptInCacheKey{sharedPool: true})
		}
	}
}

func (s *CandyMonitorGuard) invalidateVideoOptIn(key openAIVideoOptInCacheKey) {
	video := &s.openAI.openaiVideoOptInCache
	video.mu.Lock()
	video.gen++
	delete(video.entries, key)
	video.mu.Unlock()
	// Do not join a load started before invalidation. The generation
	// check in getOrLoad also prevents that load from repopulating.
	video.sf.Forget(key.singleflightKey())
}
