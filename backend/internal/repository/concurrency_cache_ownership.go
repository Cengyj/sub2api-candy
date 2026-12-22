package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	// Consumed by the test-probe registry as well as the atomic monitor gate.
	slotOwnersKey          = "concurrency:owners:v1"
	slotUncertainKey       = "concurrency:uncertain:v1"
	ownerHeartbeatInterval = 5 * time.Second
	ownerFreshSeconds      = 15
	ownerGraceSeconds      = 120
	ownerBatch             = 128
	// One registry for both user and account slots. It holds only bounded
	// strings, never the request or its context. No goroutine per lease.
	maxLocalSlotLeases  = 65536
	maxSlotLeaseIDBytes = 128
	// Last-resort expiry for a leaked release function in a live process.
	maxLocalLeaseAge = 24 * time.Hour
)

type slotToken struct{ key, id string }
type slotLife struct{ until, next time.Time }

type slotOwnership struct {
	instance       string
	waitPrefix     string
	running        atomic.Bool
	uncertainUntil atomic.Int64
	mu             sync.Mutex
	active         map[slotToken]slotLife
}

func newSlotOwnership() slotOwnership {
	return slotOwnership{
		instance:   service.RequestIDPrefix(),
		waitPrefix: uuid.NewString() + "-",
		active:     make(map[slotToken]slotLife),
	}
}

// Keep the old string counter readable by older releases. Each waiter has a
// bounded owner record. A failed-open increment, another process' decrement
// or a retry after key expiry must never consume someone else's registration.
// Renewing a hot aggregate does not extend the deadline of a crashed owner.
// Old processes can still DECR the scalar after migration, or INCR it and
// refresh its TTL. Only the excess above known references can be legacy debt.
var updateWaitOwners = redis.NewScript(`
	redis.replicate_commands()
	local clock = redis.call('TIME')
	local now = tonumber(clock[1])
	local ttl,delta,limit = tonumber(ARGV[1]),tonumber(ARGV[2]),tonumber(ARGV[3])
	local owner = ARGV[4]
	local previous = tonumber(redis.call('GET',KEYS[1]) or '0')
	local remaining = redis.call('PTTL',KEYS[1])
	local ownersTTL = redis.call('PTTL',KEYS[2])
	local changed = remaining ~= ownersTTL
	-- Count references, not distinct tokens: a background caller can have
	-- several active waits. Bootstrap pre-existing hashes only once.
	local legacy = tonumber(redis.call('HGET',KEYS[2],'legacy') or '0')
	local stored = tonumber(redis.call('HGET',KEYS[2],'owned') or '0')
	local owned = stored
	if owned == 0 and redis.call('HLEN',KEYS[2]) > (legacy > 0 and 1 or 0) then
		for _,n in ipairs(redis.call('HVALS',KEYS[2])) do owned = owned + tonumber(n) end
		owned = owned - legacy
	end
	-- The old DECR can arrive before or after its legacy deadline. It can
	-- consume only the unowned remainder, never another active reference.
	local unowned = math.max(0,previous-owned)
	local due = tonumber(redis.call('ZSCORE',KEYS[3],'legacy'))
	if unowned > 0 and (changed or unowned > legacy or not due) then
		-- Our three keys always share an expiration. A changed scalar TTL
		-- can reveal an old admission even when INCR and DECR net to zero.
		local ms = remaining < 0 and ttl*1000 or math.max(1,remaining)
		local untilSec = now + math.ceil((ms + tonumber(clock[2])/1000)/1000)
		redis.call('ZADD',KEYS[3],untilSec,'legacy')
	elseif due and due <= now then
		unowned = 0
	end
	if unowned == 0 and (due or legacy > 0) then
		redis.call('HDEL',KEYS[2],'legacy')
		redis.call('ZREM',KEYS[3],'legacy')
	elseif unowned ~= legacy then
		redis.call('HSET',KEYS[2],'legacy',unowned)
	end
	local expired = redis.call('ZRANGEBYSCORE',KEYS[3],'-inf',now,'LIMIT',0,128)
	for _,member in ipairs(expired) do
		owned = math.max(0,owned-tonumber(redis.call('HGET',KEYS[2],member) or '0'))
		redis.call('HDEL',KEYS[2],member)
		redis.call('ZREM',KEYS[3],member)
	end
	local refs = tonumber(redis.call('HGET',KEYS[2],owner) or '0')
	local ok = 1
	if delta > 0 then
		if owned + unowned >= limit then
			ok = 0
		elseif refs == 0 and redis.call('ZCARD',KEYS[3]) >= 4096 then
			return redis.error_reply('wait ownership capacity exceeded')
		else
			owned = owned + 1
			redis.call('HINCRBY',KEYS[2],owner,1)
			redis.call('ZADD',KEYS[3],now+ttl,owner)
		end
	elseif refs > 0 then
		owned = math.max(0,owned-1)
		if refs == 1 then
			redis.call('HDEL',KEYS[2],owner)
			redis.call('ZREM',KEYS[3],owner)
		else
			redis.call('HINCRBY',KEYS[2],owner,-1)
		end
	end
	if owned ~= stored then
		if owned == 0 then redis.call('HDEL',KEYS[2],'owned')
		else redis.call('HSET',KEYS[2],'owned',owned) end
	end
	local total = owned + unowned
	if changed or (delta > 0 and ok == 1) then
		local ms = math.max(remaining,ownersTTL,1)
		if remaining == -1 or (delta > 0 and ok == 1) then ms = math.max(ms,ttl*1000) end
		redis.call('SET',KEYS[1],total,'PX',ms)
		redis.call('PEXPIRE',KEYS[2],ms)
		redis.call('PEXPIRE',KEYS[3],ms)
	elseif previous ~= total then
		-- INCRBY preserves the aggregate's remaining TTL on release.
		redis.call('INCRBY',KEYS[1],total-previous)
	end
	return {ok,now}
`)

func (c *concurrencyCache) changeWaiters(ctx context.Context, key string, delta, maxWait int) (int64, int64, error) {
	token := service.WaiterToken(ctx)
	owner := c.owners.waitPrefix + strconv.FormatUint(token, 36)
	ttl := c.waitQueueTTLSeconds
	// Wire derives wait TTL from queue timeouts, rounding down to integer
	// seconds. Leave slack for expiration rounding and handler cleanup.
	if token != 0 {
		ttl += 5
	}
	result, now, err := runScriptInt64Pair(ctx, c.rdb, updateWaitOwners, []string{key, key + ":owners", key + ":until"}, ttl, delta, maxWait, owner)
	if err != nil {
		// Wait admission deliberately fails open for the business request.
		// Quarantine monitoring until that uncounted wait must have ended.
		c.quarantine(max(c.waitQueueTTLSeconds+5, ownerGraceSeconds))
	}
	return result, now, err
}

// Never shorten another instance's hold-off period, including one published
// by the ordinary-test observer.
const extendUncertainLua = `
	local function quarantine(key, seconds)
		local ttl = redis.call('TTL',key)
		if seconds > 0 and ttl ~= -1 and ttl < seconds then
			redis.call('SET',key,'1','EX',seconds)
		end
	end
`

var holdOffMonitoring = redis.NewScript(extendUncertainLua + `
	quarantine(KEYS[1],tonumber(ARGV[1]))
	return 1
`)

func (c *concurrencyCache) quarantine(seconds int) {
	now := time.Now().Unix()
	until := now + int64(seconds)
	for {
		prior := c.owners.uncertainUntil.Load()
		if prior >= until {
			return
		}
		if c.owners.uncertainUntil.CompareAndSwap(prior, until) {
			// One bounded best-effort write per incident. The worker republishes
			// the remaining time after redis recovers, independent of this caller.
			if prior <= now && c.rdb != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
				conn := candyprobe.Conn(c.rdb, 200*time.Millisecond)
				_ = holdOffMonitoring.Run(ctx, conn, []string{slotUncertainKey}, seconds).Err()
				_ = conn.Close()
				cancel()
			}
			return
		}
	}
}

func (c *concurrencyCache) holdSlot(ctx context.Context, key, id string, monitor bool) error {
	o := &c.owners
	if !o.running.Load() {
		return nil
	}
	now := time.Now()
	age := maxLocalLeaseAge
	if monitor {
		age = ownerGraceSeconds * time.Second
	}
	o.mu.Lock()
	if len(o.active) < maxLocalSlotLeases && len(id) > 0 && len(id) <= maxSlotLeaseIDBytes {
		o.active[slotToken{key, id}] = slotLife{until: now.Add(age), next: now.Add(c.renewAfter())}
		o.mu.Unlock()
		return nil
	}
	o.mu.Unlock()
	// No untracked long requests. Undo the unused claim by its exact ID.
	_ = c.rdb.ZRem(ctx, key, id).Err()
	c.quarantine(ownerGraceSeconds)
	return errors.New("concurrency lease tracking capacity exceeded")
}

func (c *concurrencyCache) forgetSlot(key, id string) {
	o := &c.owners
	o.mu.Lock()
	delete(o.active, slotToken{key, id})
	o.mu.Unlock()
}

func (c *concurrencyCache) renewAfter() time.Duration {
	// A peer may be rolling out the minimum supported one-minute TTL.
	return time.Duration(min(c.slotTTLSeconds/3, 20)) * time.Second
}

// Only refresh a still-present, unexpired request ID. Release can race this
// batch in either order without the batch resurrecting a departed request.
var renewHeldSlots = redis.NewScript(`
	redis.replicate_commands()
	local now = tonumber(redis.call('TIME')[1])
	local ttl = tonumber(ARGV[1])
	local result = {}
	for i,key in ipairs(KEYS) do
		local score = redis.call('ZSCORE',key,ARGV[i+1])
		if score and tonumber(score)>now-ttl then
			redis.call('ZADD',key,now,ARGV[i+1])
			redis.call('EXPIRE',key,ttl)
			result[i]=1
		else
			result[i]=0
		end
	end
	return result
`)

func (c *concurrencyCache) renewSlots(ctx context.Context, now time.Time) error {
	o := &c.owners
	o.mu.Lock()
	var due []slotToken
	expired := false
	for token, life := range o.active {
		if !life.until.After(now) {
			delete(o.active, token)
			expired = true
		} else if !life.next.After(now) {
			due = append(due, token)
		}
	}
	o.mu.Unlock()
	lost := expired
	for len(due) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := due[:min(ownerBatch, len(due))]
		due = due[len(batch):]
		keys := make([]string, len(batch))
		args := make([]any, len(batch)+1)
		args[0] = c.slotTTLSeconds
		for i, t := range batch {
			keys[i] = t.key
			args[i+1] = t.id
		}
		conn := candyprobe.Conn(c.rdb, time.Second)
		raw, err := renewHeldSlots.Run(ctx, conn, keys, args...).Result()
		_ = conn.Close()
		if err != nil {
			return err
		}
		o.mu.Lock()
		for i, t := range batch {
			life, ok := o.active[t]
			if !ok {
				continue
			}
			result, err := redisScriptInt64At(raw, i)
			if err != nil || result != 1 {
				lost = true
				continue
			}
			life.next = now.Add(c.renewAfter())
			o.active[t] = life
		}
		o.mu.Unlock()
	}
	if lost {
		return errors.New("concurrency lease expired while held")
	}
	return nil
}

var slotHeartbeat = redis.NewScript(extendUncertainLua + `
	redis.replicate_commands()
	local now = tonumber(redis.call('TIME')[1])
	local prev = redis.call('ZSCORE',KEYS[1],ARGV[1])
	local grace, fresh = tonumber(ARGV[2]),tonumber(ARGV[3])
	local hold = tonumber(ARGV[4])
	if tonumber(ARGV[5]) == 1 and (not prev or tonumber(prev) <= now-fresh) then
		hold=math.max(hold,grace)
	end
	quarantine(KEYS[2],hold)
	redis.call('ZREMRANGEBYSCORE',KEYS[1],'-inf',now-grace)
	if not prev and redis.call('ZCARD',KEYS[1])>=256 then
		quarantine(KEYS[2],grace)
		return redis.error_reply('concurrency owner roster full')
	end
	redis.call('ZADD',KEYS[1],now,ARGV[1])
	redis.call('EXPIRE',KEYS[1],grace+fresh)
	return 1
`)

func (c *concurrencyCache) maintainSlots(ctx context.Context, checkPrevious bool) error {
	renewErr := c.renewSlots(ctx, time.Now())
	if renewErr != nil {
		if ctx.Err() != nil {
			return renewErr
		}
		c.quarantine(ownerGraceSeconds)
	}
	// Continue publishing the hold-off while a live handler is missing its
	// Redis member. Peers must not time this process out as though it died.
	hold := max(0, c.owners.uncertainUntil.Load()-time.Now().Unix())
	check := 0
	if checkPrevious {
		check = 1
	}
	conn := candyprobe.Conn(c.rdb, time.Second)
	defer func() { _ = conn.Close() }()
	if err := slotHeartbeat.Run(ctx, conn, []string{slotOwnersKey, slotUncertainKey}, c.owners.instance, ownerGraceSeconds, ownerFreshSeconds, hold, check).Err(); err != nil {
		return fmt.Errorf("slot heartbeat: %w", err)
	}
	return renewErr
}

// MaintainSlotLeases has one owner per application and uses a bounded batch
// and I/O deadline. The context is controlled by ConcurrencyService.Stop.
func (c *concurrencyCache) MaintainSlotLeases(ctx context.Context, started chan<- struct{}) {
	if c == nil || c.rdb == nil {
		close(started)
		return
	}
	o := &c.owners
	own := o.running.CompareAndSwap(false, true)
	close(started) // no Redis call before registration of local slots is enabled
	if !own {
		return
	}
	defer o.running.Store(false)
	ticker := time.NewTicker(ownerHeartbeatInterval)
	defer ticker.Stop()
	for confirmed := false; ctx.Err() == nil; {
		op, cancel := context.WithTimeout(ctx, 4*time.Second)
		err := c.maintainSlots(op, confirmed)
		cancel()
		if err != nil && ctx.Err() == nil {
			c.quarantine(ownerGraceSeconds)
			logger.LegacyPrintf("repository.concurrency", "Warning: failed to maintain slot leases: %v", err)
		} else if err == nil {
			confirmed = true
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	// With active work, let the stale-owner grace period protect peers.
	o.mu.Lock()
	idle := len(o.active) == 0
	o.mu.Unlock()
	if idle && o.uncertainUntil.Load() <= time.Now().Unix() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		conn := candyprobe.Conn(c.rdb, time.Second)
		_ = conn.ZRem(stop, slotOwnersKey, o.instance).Err()
		_ = conn.Close()
		cancel()
	}
}
