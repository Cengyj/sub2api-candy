package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/pkg/candyprobe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/redis/go-redis/v9"
)

// Normal connectivity checks publish only when monitoring is on. The extra
// database read is confined to the monitor. A failure to retract a stale
// Redis lease is the only case in which a publisher needs a database write.
type candyFleetProbeStore struct {
	*candyprobe.Store
	db *sql.DB
}

func ProvideCandyProbeStore(client *redis.Client, db *sql.DB) service.CandyProbeStore {
	return &candyFleetProbeStore{Store: candyprobe.New(client), db: db}
}

const candyProbesAvailable = `NOT EXISTS (
    SELECT 1 FROM candy_monitor_probe_hold WHERE blocked_until > statement_timestamp()
)`

func (s *candyFleetProbeStore) Ready(ctx context.Context, owner string, accountID int64) bool {
	ready, _ := s.ClaimReadiness(ctx, owner, accountID)
	return ready
}

func (s *candyFleetProbeStore) ClaimReadiness(ctx context.Context, owner string, accountID int64) (ready, waiting bool) {
	if ctx.Err() != nil || owner != service.RequestIDPrefix() || accountID <= 0 {
		return false, false
	}
	return s.ReadinessForFleet(ctx, owner, accountID, s.MonitorPlanOwners(ctx))
}

func (s *candyFleetProbeStore) MonitorPlanOwners(ctx context.Context) []string {
	var peers pq.StringArray
	err := s.db.QueryRowContext(ctx, candyCompatibleFleet+`
        SELECT ARRAY(SELECT instance_id FROM live ORDER BY instance_id)
          FROM compatible WHERE `+candyProbesAvailable, service.RequestIDPrefix(), candyGuardProtocol).Scan(&peers)
	if err != nil || ctx.Err() != nil || len(peers) == 0 || len(peers) > 256 {
		return nil
	}
	return peers
}

func (s *candyFleetProbeStore) Withdraw(ctx context.Context, owner string, uncertain bool) error {
	err := s.Store.Withdraw(ctx, owner, uncertain)
	if err == nil {
		return nil
	}
	// The old ready marker can still be visible on a partitioned replica.
	// Use a new short deadline even when Redis exhausted the original one.
	// Keep the error so the publisher also quarantines Redis on recovery.
	hold, cancel := context.WithTimeout(context.WithoutCancel(ctx), candyprobe.Deadline)
	defer cancel()
	_, holdErr := s.db.ExecContext(hold, `
        INSERT INTO candy_monitor_probe_hold (singleton, blocked_until)
        VALUES (true, clock_timestamp() + interval '120 seconds')
        ON CONFLICT (singleton) DO UPDATE SET blocked_until =
            GREATEST(candy_monitor_probe_hold.blocked_until, EXCLUDED.blocked_until)`)
	return errors.Join(err, holdErr)
}
