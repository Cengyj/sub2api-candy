// Package candyprobe persists short-lived connectivity reservations.
// Slot admission and the probe publisher must use the same Redis keys.
package candyprobe

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	OwnersKey    = "concurrency:owners:v1"
	UncertainKey = "concurrency:uncertain:v1"
	keyPrefix    = "candy:monitor:probe:v1:"
	ReadyKey     = keyPrefix + "ready"
	Deadline     = 100 * time.Millisecond
)

// Keys is shared with the atomic low-priority account-slot
// script. Both sets use exclusive expiry in Redis Unix seconds.
func Keys(accountID int64) (busy, ready string) {
	return keyPrefix + "account:" + strconv.FormatInt(accountID, 10), ReadyKey
}

func AccountKeys(accountID int64) []string {
	suffix := strconv.FormatInt(accountID, 10)
	busy, _ := Keys(accountID)
	return []string{busy, "concurrency:candy:active:" + suffix, keyPrefix + "interrupted:" + suffix}
}

// An ordinary probe never acquires or removes a business or monitor slot.
// When a monitor got there first, remember its exact slot ID so even a very
// short test forces that attempt to yield on the next pre-send check.
// A heartbeat first withdraws readiness and republishes it only after ALL
// locally active probes are covered, including tests started while disabled.
const PublishScript = `
redis.replicate_commands()
local now = tonumber(redis.call('TIME')[1])
local owner = ARGV[1]
if owner ~= '' then
    redis.call('ZREM', KEYS[1], owner)
    redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
end
for i = 2, #ARGV do
    local k = 2 + (i - 2) * 3
    redis.call('ZREMRANGEBYSCORE', KEYS[k], '-inf', now)
    redis.call('ZADD', KEYS[k], now + 180, ARGV[i])
    redis.call('EXPIRE', KEYS[k], 181)
    local active = redis.call('GET', KEYS[k+1])
    if active then
        redis.call('SET', KEYS[k+2], active, 'EX', 120)
    end
end
if owner ~= '' then
    redis.call('ZADD', KEYS[1], now + 12, owner)
    redis.call('EXPIRE', KEYS[1], 13)
end
return 1
`

const readinessScript = `
local now = tonumber(redis.call('TIME')[1])
if redis.call('EXISTS', KEYS[2]) ~= 0 or redis.call('ZCARD', KEYS[1]) > 256 then return 0 end
if not redis.call('ZSCORE', KEYS[1], ARGV[1]) then return 0 end
-- A live PostgreSQL registration can outlast an absent Redis heartbeat.
-- Compare the exact set here, in the same snapshot as the busy members.
-- Expected owners are unique primary keys from the registration table.
if #ARGV > 1 then
    if redis.call('ZCARD', KEYS[1]) ~= #ARGV - 1 then return 0 end
    for i = 2, #ARGV do
        if not redis.call('ZSCORE', KEYS[1], ARGV[i]) then return 0 end
    end
end
local waiting = false
local owners = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
for i = 1, #owners, 2 do
    local beat = tonumber(owners[i+1])
    local stamp = redis.call('ZSCORE', KEYS[3], owners[i])
    local ready = tonumber(stamp or 0)
    if beat <= now - 15 or beat > now or ready > now + 12 then return 0 end
    if ready <= now then
        -- Only the absence of a remote heartbeat is a startup hint.
        -- Stale, malformed or missing local readiness still fails closed.
        if owners[i] == ARGV[1] or #ARGV <= 1 or stamp then return 0 end
        waiting = true
    end
end
if redis.call('ZCOUNT', KEYS[4], '(' .. now, '+inf') ~= 0 then return 0 end
local active = redis.call('GET', KEYS[5])
if active and active == redis.call('GET', KEYS[6]) then return 0 end
if waiting then return 2 end
return 1
`

const WithdrawScript = `
if ARGV[2] == '1' then
    local ttl = redis.call('TTL', KEYS[2])
    if ttl ~= -1 and ttl < 120 then redis.call('SET', KEYS[2], 1, 'EX', 120) end
end
return redis.call('ZREM', KEYS[1], ARGV[1])
`

// Conn scopes the socket deadline to one synchronous monitoring
// operation. WithTimeout in go-redis v9.22 drops process hooks, including
// namespace translation. Conn copies the parent's hooks, so put the timed
// transport last on this private handle only. The timed client borrows the
// original pool. Close only the returned Conn, never the transport.
func Conn(client *redis.Client, timeout time.Duration) *redis.Conn {
	conn := client.Conn()
	conn.AddHook(candyRedisTransport{client.WithTimeout(timeout)})
	return conn
}

type candyRedisTransport struct{ timed *redis.Client }

func (h candyRedisTransport) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return h.timed.Process
}
func (candyRedisTransport) DialHook(next redis.DialHook) redis.DialHook { return next }
func (candyRedisTransport) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

type Store struct{ client *redis.Client }

func New(client *redis.Client) *Store { return &Store{client: client} }

func (s *Store) Publish(ctx context.Context, owner string, members map[string]int64) bool {
	if ctx.Err() != nil {
		return false
	}
	keys := []string{ReadyKey}
	args := []any{owner}
	for member, id := range members {
		keys = append(keys, AccountKeys(id)...)
		args = append(args, member)
	}
	conn := Conn(s.client, Deadline)
	defer func() { _ = conn.Close() }()
	ok, err := conn.Eval(ctx, PublishScript, keys, args...).Int()
	return err == nil && ok == 1 && ctx.Err() == nil
}

func (s *Store) Release(ctx context.Context, accountID int64, member string) error {
	busy, _ := Keys(accountID)
	conn := Conn(s.client, Deadline)
	defer func() { _ = conn.Close() }()
	return conn.ZRem(ctx, busy, member).Err()
}

func (s *Store) Withdraw(ctx context.Context, owner string, uncertain bool) error {
	conn := Conn(s.client, Deadline)
	defer func() { _ = conn.Close() }()
	return conn.Eval(ctx, WithdrawScript, []string{ReadyKey, UncertainKey}, owner, uncertain).Err()
}

// Ready checks the local Redis view. Production callers must also verify
// the PostgreSQL roster through ReadyForFleet before allowing a dispatch.
func (s *Store) Ready(ctx context.Context, owner string, accountID int64) bool {
	ready, _ := s.ready(ctx, accountID, owner)
	return ready
}

// ReadyForFleet requires a nonempty roster of unique registered processes.
func (s *Store) ReadyForFleet(ctx context.Context, owner string, accountID int64, peers []string) bool {
	ready, _ := s.ReadinessForFleet(ctx, owner, accountID, peers)
	return ready
}

// ReadinessForFleet returns a scheduling hint only when the database roster,
// local readiness and idle-account checks all agree, but a peer has yet to
// publish. The hint never authorizes admission.
func (s *Store) ReadinessForFleet(ctx context.Context, owner string, accountID int64, peers []string) (ready, waiting bool) {
	if len(peers) == 0 || len(peers) > 256 {
		return false, false
	}
	args := make([]any, 1, len(peers)+1)
	args[0] = owner
	for _, peer := range peers {
		args = append(args, peer)
	}
	return s.ready(ctx, accountID, args...)
}

func (s *Store) ready(ctx context.Context, accountID int64, args ...any) (ready, waiting bool) {
	keys := append([]string{OwnersKey, UncertainKey, ReadyKey}, AccountKeys(accountID)...)
	conn := Conn(s.client, Deadline)
	defer func() { _ = conn.Close() }()
	ok, err := conn.Eval(ctx, readinessScript, keys, args...).Int()
	if err != nil || ctx.Err() != nil {
		return false, false
	}
	return ok == 1, ok == 2
}
