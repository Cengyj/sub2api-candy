package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

var _ service.CandyMonitorSlotCache = (*concurrencyCache)(nil)

func monitorActiveKey(id int64) string {
	return "concurrency:candy:active:" + strconv.FormatInt(id, 10)
}

// Both preview and admission bypass local load caches. ARGV[3] is empty
// for read-only capacity; a non-empty request atomically takes one regular
// slot, leaving at least one for a user. All keys must share a Redis primary.
// A CROSSSLOT, wrong type, timeout or partial roster fails closed.
var monitorSlot = redis.NewScript(`
	redis.replicate_commands()
	local now=tonumber(redis.call('TIME')[1])
	local maximum,ttl,id=tonumber(ARGV[1]),tonumber(ARGV[2]),ARGV[3]
	local owner,fresh=ARGV[4],tonumber(ARGV[5])
	local blocked={-1,now}
	-- A stopped site publishes no probe readiness. Only estimate spare
	-- capacity for a future schedule. Never admit or mutate on this path.
	local planning=#ARGV>5
	if planning then
		if id~='' or redis.call('ZCARD',KEYS[4])~=#ARGV-5 then return blocked end
		local seen={}
		for i=6,#ARGV do
			if seen[ARGV[i]] or not redis.call('ZSCORE',KEYS[4],ARGV[i]) then return blocked end
			seen[ARGV[i]]=true
		end
	end
	if redis.call('EXISTS',KEYS[5])~=0 or redis.call('ZCARD',KEYS[4])>256 then return blocked end
	if not redis.call('ZSCORE',KEYS[4],owner) then return blocked end
	local peers=redis.call('ZRANGE',KEYS[4],0,-1,'WITHSCORES')
	for i=1,#peers,2 do
		local beat=tonumber(peers[i+1])
		local ready=tonumber(redis.call('ZSCORE',KEYS[7],peers[i]) or 0)
		if beat<=now-fresh or beat>now or (not planning and ready<=now) or ready>now+12 then return blocked end
	end
	if redis.call('ZCOUNT',KEYS[6],'('..now,'+inf')>0 then return blocked end
	local waiting=redis.call('GET',KEYS[3])
	if (waiting and waiting~='0') or redis.call('ZCARD',KEYS[9])>0 or redis.call('HLEN',KEYS[10])>0 then return blocked end
	-- A read must not mutate business state. A claim can reap stale
	-- members but cannot treat the same observation as idle capacity.
	local stale=redis.call('ZCOUNT',KEYS[1],'-inf',now-ttl)
	stale=stale+redis.call('ZCOUNT',KEYS[2],'-inf',now-60)
	if stale>0 then
		if id~='' then
			redis.call('ZREMRANGEBYSCORE',KEYS[1],'-inf',now-ttl)
			redis.call('ZREMRANGEBYSCORE',KEYS[2],'-inf',now-60)
			redis.call('SET',KEYS[5],'1','EX',120)
		end
		return blocked
	end
	local active=redis.call('GET',KEYS[8])
	if active and not redis.call('ZSCORE',KEYS[1],active) then return blocked end
	local used=redis.call('ZCARD',KEYS[1])+redis.call('ZCARD',KEYS[2])
	local free=math.max(0,maximum-used)
	if id=='' then return {free,now} end
	if active then
		if active==id then return {1,now} end
		return blocked
	end
	if free<2 then return blocked end
	redis.call('ZADD',KEYS[1],now,id)
	redis.call('EXPIRE',KEYS[1],ttl)
	redis.call('SET',KEYS[8],id,'EX',120)
	return {1,now}
`)

func (c *concurrencyCache) monitorSlotCheck(ctx context.Context, id int64, limit int, request string, planOwners []string) (int64, int64, error) {
	if c == nil || c.rdb == nil || id <= 0 || limit <= 0 || limit > 1<<31-1 || !c.owners.running.Load() || c.owners.uncertainUntil.Load() > time.Now().Unix() {
		return -1, 0, nil
	}
	busy, ready := candyprobe.Keys(id)
	wait := accountWaitKey(id)
	op, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn := candyprobe.Conn(c.rdb, time.Second)
	defer func() { _ = conn.Close() }()
	args := []any{limit, c.slotTTLSeconds, request, c.owners.instance, ownerFreshSeconds}
	for _, peer := range planOwners {
		args = append(args, peer)
	}
	result, now, err := runScriptInt64Pair(op, conn, monitorSlot, []string{
		accountSlotKey(id), liveAccountSlotKey(id), wait, slotOwnersKey, slotUncertainKey, busy, ready, monitorActiveKey(id), wait + ":until", wait + ":owners",
	}, args...)
	// Clients without ContextTimeoutEnabled may deliver a successful reply
	// after the operation deadline. Never dispatch on a stale admission.
	if err == nil {
		err = op.Err()
	}
	// An offline estimate cannot leave a reservation behind. Fail that
	// plan locally, without extending a site-wide dispatch hold.
	if err != nil && planOwners == nil && ctx.Err() == nil {
		c.quarantine(ownerGraceSeconds)
	}
	return result, now, err
}

func (c *concurrencyCache) CandyMonitorCapacity(ctx context.Context, id int64, limit int) (int, bool, error) {
	return c.monitorCapacity(ctx, id, limit, nil)
}

// CandyMonitorPlanCapacity is read-only. A plan cannot be used to acquire
// a slot or to establish readiness on behalf of another gateway instance.
func (c *concurrencyCache) CandyMonitorPlanCapacity(ctx context.Context, id int64, limit int, peers []string) (int, bool, error) {
	if len(peers) == 0 || len(peers) > 256 {
		return 0, false, nil
	}
	return c.monitorCapacity(ctx, id, limit, peers)
}

func (c *concurrencyCache) monitorCapacity(ctx context.Context, id int64, limit int, peers []string) (int, bool, error) {
	free, _, err := c.monitorSlotCheck(ctx, id, limit, "", peers)
	if err != nil || free < 0 || free > int64(limit) {
		return 0, false, err
	}
	return int(free), true, nil
}

func (c *concurrencyCache) AcquireCandyMonitorSlot(ctx context.Context, id int64, limit int, request string) (bool, error) {
	if limit <= 1 || request == "" || len(request) > maxSlotLeaseIDBytes {
		return false, nil
	}
	ok, now, err := c.monitorSlotCheck(ctx, id, limit, request, nil)
	if err == nil && ok != 1 {
		return false, nil
	}
	if err == nil {
		err = c.holdSlot(ctx, accountSlotKey(id), request, true)
	}
	if err != nil {
		// A reply can be lost after admission. No caller will dispatch in
		// this case. Roll back only this ID under a detached, bounded context.
		undo, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		conn := candyprobe.Conn(c.rdb, time.Second)
		defer func() { _ = conn.Close() }()
		_ = releaseMonitorSlot.Run(undo, conn, []string{accountSlotKey(id), monitorActiveKey(id)}, request).Err()
		return false, err
	}
	c.touchActiveIndexAt(ctx, accountActiveIndexKey, id, now+int64(c.slotTTLSeconds))
	return true, nil
}

var releaseMonitorSlot = redis.NewScript(`
	if redis.call('GET',KEYS[2])==ARGV[1] then redis.call('DEL',KEYS[2]) end
	return redis.call('ZREM',KEYS[1],ARGV[1])
`)

func (c *concurrencyCache) ReleaseCandyMonitorSlot(ctx context.Context, id int64, request string) error {
	key := accountSlotKey(id)
	c.forgetSlot(key, request)
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn := candyprobe.Conn(c.rdb, time.Second)
	defer func() { _ = conn.Close() }()
	err := releaseMonitorSlot.Run(ctx, conn, []string{key, monitorActiveKey(id)}, request).Err()
	if err == nil {
		c.refreshAccountActiveIndex(ctx, id)
	}
	return err
}
