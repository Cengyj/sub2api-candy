package repository

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

type candyMonitorProjectionGuard struct {
	repo    service.AccountRepository
	enabled func() bool
}

func (c *schedulerCache) ConfigureCandyMonitorProjectionGuard(repo service.AccountRepository, enabled func() bool) {
	c.candyProjection.Store(&candyMonitorProjectionGuard{repo: repo, enabled: enabled})
}

func (c *schedulerCache) CandyMonitorProjectionEnabled() bool {
	policy := c.candyProjection.Load()
	return policy != nil && policy.enabled()
}

// A normal rebuild allocates a version only AFTER loading the database. A
// writer paused during that load must lose the authority it captured BEFORE
// the load, even if it later gets the greatest published version number.
var candyMonitorFenceBucketScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[2]) == 1 then return -1 end
local epoch = redis.call('GET', KEYS[1])
if epoch == false then
    redis.call('SET', KEYS[1], ARGV[1])
    return tonumber(ARGV[1])
end
if not tonumber(epoch) or tonumber(epoch)<1 then return -2 end
return redis.call('INCR', KEYS[1])
`)

func (c *schedulerCache) FenceCandyMonitorBucket(ctx context.Context, bucket service.SchedulerBucket) (service.SchedulerBucketWriteToken, error) {
	result, err := candyMonitorFenceBucketScript.Run(ctx, c.rdb, []string{
		schedulerBucketKey(schedulerEpochPrefix, bucket), schedulerBucketKey(schedulerRetiredPrefix, bucket),
	}, time.Now().UnixMilli()).Int64()
	if err != nil {
		return service.SchedulerBucketWriteToken{}, err
	}
	if err = schedulerBucketWriteResultError(result, bucket); err != nil {
		return service.SchedulerBucketWriteToken{}, err
	}
	return service.SchedulerBucketWriteToken{Bucket: bucket, Epoch: result}, nil
}

var candyMonitorConfirmEmptyScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[2]) == 1 or redis.call('GET',KEYS[1]) ~= ARGV[1] then return 0 end
local active = redis.call('GET', KEYS[3])
if active ~= ARGV[3] or redis.call('GET',KEYS[4]) ~= '1' then return 0 end
if redis.call('SISMEMBER',KEYS[5],ARGV[2]) ~= 1 then return 0 end
if redis.call('ZCARD',KEYS[6]) ~= 0 then return 0 end
return 1
`)

func (c *schedulerCache) ConfirmCandyMonitorEmptyBucket(ctx context.Context, token service.SchedulerBucketWriteToken) error {
	bucket := token.Bucket
	if !token.ValidFor(bucket) {
		return service.ErrSchedulerBucketWriteFenced
	}
	// Pass the actual snapshot as a key so Redis key namespaces apply to it
	// too. Recheck the active pointer in Lua before accepting an empty set.
	activeKey := schedulerBucketKey(schedulerActivePrefix, bucket)
	active, err := c.rdb.Get(ctx, activeKey).Result()
	if err != nil && err != redis.Nil {
		return err
	}
	version, parseErr := strconv.ParseInt(active, 10, 64)
	if parseErr != nil || version < 1 || strconv.FormatInt(version, 10) != active {
		return service.ErrSchedulerBucketWriteFenced
	}
	result, err := candyMonitorConfirmEmptyScript.Run(ctx, c.rdb, []string{
		schedulerBucketKey(schedulerEpochPrefix, bucket), schedulerBucketKey(schedulerRetiredPrefix, bucket),
		activeKey, schedulerBucketKey(schedulerReadyPrefix, bucket), schedulerBucketSetKey,
		schedulerSnapshotKey(bucket, active),
	}, token.Epoch, bucket.String(), active).Int64()
	if err != nil {
		return err
	}
	if result != 1 {
		return service.ErrSchedulerBucketWriteFenced
	}
	return nil
}

func candyProjectionKey(id string) string { return "sched:membership:" + id }

// Include both representations. A stale AccountGroups list is just as harmful
// as stale GroupIDs because both are consulted by downstream routing code.
func candyProjectionBinding(account *service.Account) string {
	ids := slices.Clone(account.GroupIDs)
	slices.Sort(ids)
	groups := slices.Clone(account.AccountGroups)
	slices.SortFunc(groups, func(a, b service.AccountGroup) int {
		if a.GroupID < b.GroupID {
			return -1
		}
		if a.GroupID > b.GroupID {
			return 1
		}
		return 0
	})
	var out strings.Builder
	// Keep the historical encoding for schedulable accounts. Pausing does
	// not change memberships, so a delayed pre-pause SET must differ here.
	if !account.Schedulable {
		_, _ = out.WriteString("off:")
	}
	for _, id := range ids {
		_, _ = out.WriteString(strconv.FormatInt(id, 10))
		_ = out.WriteByte(',')
	}
	_ = out.WriteByte('/')
	for _, g := range groups {
		_, _ = out.WriteString(strconv.FormatInt(g.GroupID, 10))
		_ = out.WriteByte(':')
		_, _ = out.WriteString(strconv.Itoa(g.Priority))
		_ = out.WriteByte(':')
		_, _ = out.WriteString(strconv.FormatInt(g.CreatedAt.UnixMicro(), 10))
		_ = out.WriteByte(',')
	}
	return out.String()
}

// Compare the marker captured before the primary read. Even if membership
// changes back to its original value (ABA), a delayed read cannot overwrite
// the newer marker. No account payload, credentials or request data go here.
var candyMonitorReplaceBindingScript = redis.NewScript(`
local marker = redis.call('GET', KEYS[1]) or ''
if marker ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2])
return 1
`)

var candyMonitorFenceMissingScript = redis.NewScript(`
local marker = redis.call('GET', KEYS[1]) or ''
if marker ~= ARGV[1] then return 0 end
redis.call('SET',KEYS[1],ARGV[2] .. '|deleted')
redis.call('DEL',KEYS[2],KEYS[3],KEYS[4])
redis.call('SET',KEYS[5],ARGV[2])
return 1
`)

func (c *schedulerCache) FenceCandyMonitorAccount(ctx context.Context, accountID int64) (*service.Account, error) {
	key := candyProjectionKey(strconv.FormatInt(accountID, 10))
	old, err := c.rdb.Get(ctx, key).Result()
	if err != nil && err != redis.Nil {
		return nil, err
	}
	account, err := c.replaceCandyMonitorBinding(ctx, accountID, key, old, "")
	if !errors.Is(err, service.ErrAccountNotFound) {
		return account, err
	}
	// The administrator deleted the account before repair. Fence late
	// pipelines and remove both projections in the same Redis operation.
	id := strconv.FormatInt(accountID, 10)
	result, err := candyMonitorFenceMissingScript.Run(ctx, c.rdb, []string{
		key, schedulerAccountKey(id), schedulerAccountMetaKey(id), schedulerLastUsedKey(id), schedulerAccountMetaRevisionKey,
	}, old, newSchedulerAccountMetaRevision()).Int64()
	if err != nil {
		return nil, err
	}
	if result != 1 {
		return nil, service.ErrSchedulerBucketWriteFenced
	}
	return nil, service.ErrAccountNotFound
}

func (c *schedulerCache) replaceCandyMonitorBinding(ctx context.Context, id int64, key, old, want string) (*service.Account, error) {
	policy := c.candyProjection.Load()
	if policy == nil || policy.repo == nil {
		return nil, service.ErrSchedulerBucketWriteFenced
	}
	// Do not inherit a caller's uncommitted SQL transaction.
	read, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	account, err := policy.repo.GetByID(read, id)
	if err != nil {
		return nil, err
	}
	if account == nil || account.ID != id {
		return nil, service.ErrSchedulerBucketWriteFenced
	}
	binding := candyProjectionBinding(account)
	if want != "" && want != binding {
		return nil, service.ErrSchedulerBucketWriteFenced
	}
	replacement := newSchedulerAccountMetaRevision() + "|" + binding
	applied, err := candyMonitorReplaceBindingScript.Run(ctx, c.rdb, []string{key}, old, replacement).Int64()
	if err != nil {
		return nil, err
	}
	if applied != 1 {
		return nil, service.ErrSchedulerBucketWriteFenced
	}
	return account, nil
}

// Publishing account data is a separate operation from activating a bucket.
// This check and BOTH writes must share a Lua invocation. A check performed
// just before queuing SET would still permit an in-flight stale pipeline.
const candyMonitorPublishProjection = `
local marker = redis.call('GET', KEYS[1])
if marker then
    local split=string.find(marker, '|', 1, true)
    if not split or string.sub(marker, split+1) ~= ARGV[1] then return marker end
end
if ARGV[2] ~= '' then redis.call('SET',KEYS[2],ARGV[2]) end
if ARGV[3] ~= '' then redis.call('SET',KEYS[3],ARGV[3]) end
return ''
`

type candyProjectionWrite struct {
	id         int64
	keys       []string
	binding    string
	full, meta []byte
	cmd        *redis.Cmd
}

func (c *schedulerCache) queueCandyProjection(ctx context.Context, pipe redis.Pipeliner, account *service.Account, write schedulerAccountCacheWrite, change schedulerAccountCacheChange) candyProjectionWrite {
	item := candyProjectionWrite{
		id:      account.ID,
		keys:    []string{candyProjectionKey(write.keyID), schedulerAccountKey(write.keyID), schedulerAccountMetaKey(write.keyID)},
		binding: candyProjectionBinding(account),
	}
	if change.fullChanged {
		item.full = write.fullPayload
	}
	if change.metaChanged {
		item.meta = write.metaPayload
	}
	item.cmd = pipe.Eval(ctx, candyMonitorPublishProjection, item.keys, item.binding, item.full, item.meta)
	return item
}

func (c *schedulerCache) confirmCandyProjection(ctx context.Context, item candyProjectionWrite) error {
	old, err := item.cmd.Text()
	if err != nil || old == "" {
		return err
	}
	// A later ordinary manual edit may legitimately replace a synchronized
	// binding. Only this mismatch needs a database read. Reject stale writes
	// without changing either projection. A racing newer fence wins the CAS.
	latest, err := c.replaceCandyMonitorBinding(ctx, item.id, item.keys[0], old, item.binding)
	if errors.Is(err, service.ErrAccountNotFound) {
		return service.ErrSchedulerBucketWriteFenced
	}
	if err != nil {
		return err
	}
	// The marker conflict also invalidated the original full/meta diff.
	// Publish both projections from the fresh read, never the old payload.
	full, meta, err := marshalSchedulerCacheAccount(*latest)
	if err != nil {
		return err
	}
	conflict, err := c.rdb.Eval(ctx, candyMonitorPublishProjection, item.keys, item.binding, full, meta).Text()
	if err != nil {
		return err
	}
	if conflict != "" {
		return service.ErrSchedulerBucketWriteFenced
	}
	c.advanceGlobalAccountMetaRevision(ctx)
	return nil
}
