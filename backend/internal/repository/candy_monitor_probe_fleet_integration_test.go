//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorProbeFleet(t *testing.T) {
	me := service.RequestIDPrefix()
	const peer = "peer"

	heartbeat := func(t *testing.T, client *redis.Client, store service.CandyProbeStore, id string) {
		t.Helper()
		ctx := t.Context()
		now, err := client.Time(ctx).Result()
		require.NoError(t, err)
		require.NoError(t, client.ZAdd(ctx, candyprobe.OwnersKey, redis.Z{Member: id, Score: float64(now.Unix())}).Err())
		require.True(t, store.Publish(ctx, id, nil))
	}
	healthyPair := func(t *testing.T) (*sql.DB, *redis.Client, service.CandyProbeStore) {
		t.Helper()
		ctx := t.Context()
		db := candyGuardDatabase(t)
		script, err := migrations.FS.ReadFile("260_candy_monitor_probe_hold.sql")
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(script))
		require.NoError(t, err)
		guard := NewCandyMonitorGuardStore(db)
		client := testRedis(t)
		store := ProvideCandyProbeStore(client, db)
		for _, id := range []string{me, peer} {
			require.NoError(t, guard.RegisterGuard(ctx, service.CandyGuardInstance{
				ID: id, GroupIDs: []int64{}, Replicas: 2, Attested: true,
			}))
			heartbeat(t, client, store, id)
		}
		ok, err := guard.FleetReady(ctx)
		require.NoError(t, err)
		require.True(t, ok)
		require.True(t, store.Ready(ctx, me, 10))
		return db, client, store
	}
	disconnectedPeer := func(t *testing.T, db *sql.DB) service.CandyProbeStore {
		t.Helper()
		offline := testRedis(t)
		require.NoError(t, offline.Close())
		return ProvideCandyProbeStore(offline, db)
	}

	for _, name := range []string{"peer_reaped", "equal_count_different_owner"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			_, client, store := healthyPair(t)
			// Redis has aged out a peer which continues to renew its PostgreSQL lease.
			for _, key := range []string{candyprobe.OwnersKey, candyprobe.ReadyKey} {
				require.NoError(t, client.ZRem(ctx, key, peer).Err())
			}
			if name == "equal_count_different_owner" {
				heartbeat(t, client, store, "other")
			}
			require.True(t, candyprobe.New(client).Ready(ctx, me, 10), "the Redis-only view looks idle")
			require.False(t, store.Ready(ctx, me, 10), "every live PostgreSQL replica must be present in Redis")
			for _, key := range []string{candyprobe.OwnersKey, candyprobe.ReadyKey} {
				require.NoError(t, client.ZRem(ctx, key, "other").Err())
			}
			heartbeat(t, client, store, peer)
			require.True(t, store.Ready(ctx, me, 10))
		})
	}

	t.Run("peer_partition_with_fresh_lease", func(t *testing.T) {
		ctx := t.Context()
		db, client, store := healthyPair(t)
		// Only the peer loses its Redis connection. Its last readiness lease
		// remains visible and the ordinary test does not wait for recovery.
		partitioned := disconnectedPeer(t, db)
		require.False(t, partitioned.Publish(ctx, "", map[string]int64{peer + ":1": 10}))
		require.Error(t, partitioned.Withdraw(ctx, peer, true))
		require.True(t, candyprobe.New(client).Ready(ctx, me, 10), "Redis cannot see the ordinary test")
		require.False(t, store.Ready(ctx, me, 10), "a failed publish and withdrawal must block the other replica immediately")
		var held bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT blocked_until BETWEEN clock_timestamp()+interval '100 seconds'
			AND clock_timestamp()+interval '120 seconds' FROM candy_monitor_probe_hold WHERE singleton`).Scan(&held))
		require.True(t, held)
		heartbeat(t, client, store, peer)
		require.False(t, store.Ready(ctx, me, 11), "a fresh Redis lease cannot clear the site-wide hold")
		_, err := db.ExecContext(ctx, `UPDATE candy_monitor_probe_hold SET blocked_until=clock_timestamp()-interval '1 second' WHERE singleton`)
		require.NoError(t, err)
		require.True(t, store.Ready(ctx, me, 10))
	})

	t.Run("disabled_peer", func(t *testing.T) {
		ctx := t.Context()
		db, client, store := healthyPair(t)
		readiness := store.(*candyFleetProbeStore).ClaimReadiness
		require.NoError(t, store.Withdraw(ctx, peer, false))
		require.False(t, store.Ready(ctx, me, 10))
		ready, waiting := readiness(ctx, me, 10)
		require.False(t, ready)
		require.True(t, waiting)
		heartbeat(t, client, store, peer)
		require.True(t, store.Ready(ctx, me, 10), "a clean disable need not quarantine the fleet")
		ready, waiting = readiness(ctx, me, 10)
		require.True(t, ready)
		require.False(t, waiting)

		// If even the withdrawal times out, the database hold needs its own deadline.
		expired, cancel := context.WithCancel(ctx)
		cancel()
		require.Error(t, disconnectedPeer(t, db).Withdraw(expired, peer, false))
		require.True(t, candyprobe.New(client).Ready(ctx, me, 10))
		require.False(t, store.Ready(ctx, me, 10))
		require.NoError(t, store.Withdraw(ctx, peer, false))
		ready, waiting = readiness(ctx, me, 10)
		require.False(t, ready)
		require.False(t, waiting, "a database quarantine must not be treated as startup")
		var held bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT blocked_until>clock_timestamp() FROM candy_monitor_probe_hold WHERE singleton`).Scan(&held))
		require.True(t, held)
	})

	t.Run("expired_postgres_lease", func(t *testing.T) {
		ctx := t.Context()
		db, client, store := healthyPair(t)
		_, err := db.ExecContext(ctx, `UPDATE candy_monitor_guard_instances SET expires_at=clock_timestamp()-interval '1 second' WHERE instance_id=$1`, peer)
		require.NoError(t, err)
		require.True(t, candyprobe.New(client).Ready(ctx, me, 10))
		require.False(t, store.Ready(ctx, me, 10))
	})

	t.Run("hold_query_failed", func(t *testing.T) {
		ctx := t.Context()
		db, client, store := healthyPair(t)
		_, err := db.ExecContext(ctx, `ALTER TABLE candy_monitor_probe_hold RENAME TO unavailable_probe_hold`)
		require.NoError(t, err)
		require.True(t, candyprobe.New(client).Ready(ctx, me, 10))
		require.False(t, store.Ready(ctx, me, 10))
		_, err = db.ExecContext(ctx, `ALTER TABLE unavailable_probe_hold RENAME TO candy_monitor_probe_hold`)
		require.NoError(t, err)
		require.True(t, store.Ready(ctx, me, 10))
	})
}
