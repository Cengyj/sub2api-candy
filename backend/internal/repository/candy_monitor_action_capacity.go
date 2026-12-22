package repository

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

func candyActionIDs(ids []int64, versions map[int64]int64) bool {
	if len(ids) == 0 || len(ids) != len(versions) {
		return false
	}
	for i, id := range ids {
		generation, ok := versions[id]
		if !ok || id <= 0 || generation < 0 || i > 0 && id <= ids[i-1] {
			return false
		}
	}
	return true
}

func candyActionPreflight(check service.CandyMonitorCheck, accountID, groupID int64, upstreamModel string, attached bool) bool {
	c := check.Capacity
	if !check.GuardReady || check.RunMode != "standard" || check.AccountID != accountID ||
		!c.Allowed || c.Reason != "" || c.CheckedAt.IsZero() || c.ModelCount < 1 || upstreamModel == "" ||
		c.UpstreamModel != upstreamModel || len(c.AccountIDs) > 64 || len(c.GroupIDs) > 256 ||
		len(c.RemainingGroupIDs) == 0 || len(c.RemainingGroupIDs) >= 256 ||
		!candyActionIDs(c.AccountIDs, c.AccountGenerations) || !candyActionIDs(c.GroupIDs, c.GroupGenerations) ||
		!slices.Contains(c.AccountIDs, accountID) || !slices.Contains(c.GroupIDs, groupID) ||
		c.AccountGenerations[accountID] != check.AccountGeneration || c.GroupGenerations[groupID] != check.GroupGeneration {
		return false
	}
	for i, id := range c.RemainingGroupIDs {
		if _, ok := c.GroupGenerations[id]; !ok || id == groupID || i > 0 && id <= c.RemainingGroupIDs[i-1] {
			return false
		}
	}
	return !attached || (c.Alternatives >= 2 && c.Alternatives < len(c.AccountIDs) && c.RequiredSlots > 0 && c.FreeSlots >= c.RequiredSlots)
}

// Preflight uses an external concurrency snapshot. Never call Redis or a
// provider under these locks. Recheck all persistent inputs that could turn
// a sufficient pool into an insufficient pool before accepting the snapshot.
func lockCandyActionCapacity(ctx context.Context, tx *sql.Tx, check service.CandyMonitorCheck, accountID, groupID int64, upstreamModel string, attached bool) error {
	if tx == nil || !candyActionPreflight(check, accountID, groupID, upstreamModel, attached) {
		return candy.ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c := check.Capacity
	if err := RequireCandyMonitorGuardTx(ctx, tx, groupID); err != nil {
		return err
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT bool_and(pg_try_advisory_xact_lock(
        hashtextextended('scoped_admin_account:' || id::text,0))) FROM unnest($1::bigint[]) id`, pq.Array(c.AccountIDs)).Scan(&ok)
	if err != nil {
		return candyMembershipError(err)
	}
	if !ok {
		return candy.ErrConflict
	}
	// Prevent configuration writes without blocking the gateway's FOR SHARE
	// admission during the traffic scan. Version locks serialize dispositions.
	const accounts = `SELECT id FROM accounts WHERE id=ANY($1) AND deleted_at IS NULL
        AND platform='openai' AND status='active' AND schedulable AND parent_account_id IS NULL
        AND (expires_at IS NULL OR expires_at>clock_timestamp()+INTERVAL '2 minutes')
        AND (rate_limit_reset_at IS NULL OR rate_limit_reset_at<=clock_timestamp())
        AND (overload_until IS NULL OR overload_until<=clock_timestamp())
        AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until<=clock_timestamp())
        ORDER BY id FOR SHARE NOWAIT`
	const groups = `SELECT id FROM groups WHERE id=ANY($1) AND deleted_at IS NULL
        AND status='active' AND platform='openai' AND subscription_type='standard'
        ORDER BY id FOR SHARE NOWAIT`
	for _, item := range []struct {
		query string
		ids   []int64
	}{{accounts, c.AccountIDs}, {groups, c.GroupIDs}} {
		var n int
		err = tx.QueryRowContext(ctx, "SELECT count(*) FROM ("+item.query+") locked", pq.Array(item.ids)).Scan(&n)
		if err != nil {
			return candyMembershipError(err)
		}
		if n != len(item.ids) {
			return candy.ErrConflict
		}
	}
	for _, item := range []struct {
		kind     string
		ids      []int64
		versions map[int64]int64
	}{
		{"account", c.AccountIDs, c.AccountGenerations}, {"group", c.GroupIDs, c.GroupGenerations},
	} {
		if err := lockCandyActionGenerations(ctx, tx, item.kind, item.ids, item.versions); err != nil {
			return err
		}
	}
	if err := lockCandyActionBindings(ctx, tx, c, accountID, groupID, attached); err != nil {
		return err
	}
	// New inbound dependencies on the roster take shared advisory locks
	// in migration 259. Acquire the matching exclusive locks before the last
	// statement snapshot. Ordinary admissions and usage never take them.
	err = tx.QueryRowContext(ctx, `SELECT bool_and(pg_try_advisory_xact_lock(candy_monitor_dependency_key(kind,id)))
        FROM (SELECT 'account' AS kind,id FROM unnest($1::bigint[]) id
              UNION ALL SELECT 'group',id FROM unnest($2::bigint[]) id) scope`,
		pq.Array(c.AccountIDs), pq.Array(c.GroupIDs)).Scan(&ok)
	if err != nil {
		return candyMembershipError(err)
	}
	if !ok {
		return candy.ErrConflict
	}
	// Usage, failure samples and a newly duplicated credential outside the
	// roster are point-in-time evidence. Do not lock unrelated accounts.
	latest, err := scanCandyMonitorCapacity(tx.QueryRowContext(ctx, candyCapacitySQL, groupID, pq.Array(c.AccountIDs)))
	if err != nil {
		return err
	}
	if !latest.DependenciesClear || !latest.RecentHealthy || (!latest.Dedicated && (!c.OpsEnabled || !latest.HistoryComplete)) ||
		c.RequireOtherGroupsIdle && !latest.OtherGroupsIdle ||
		!maps.Equal(latest.OAuthRowVersions, c.OAuthRowVersions) ||
		!maps.Equal(latest.AccountGenerations, c.AccountGenerations) || !maps.Equal(latest.GroupGenerations, c.GroupGenerations) ||
		attached && c.RequiredSlots != latest.PeakSlots+max(1, (latest.PeakSlots+3)/4) {
		return candy.ErrConflict
	}
	if !latest.Dedicated {
		// A runtime disable must win if it raced the evidence query.
		// A newer re-enable requires another successful collector run.
		err = tx.QueryRowContext(ctx, `SELECT TRUE FROM settings
            WHERE key='ops_monitoring_enabled' AND lower(btrim(value))='true'
            AND updated_at <= (SELECT last_run_at FROM ops_job_heartbeats WHERE job_name='ops_metrics_collector')
            FOR SHARE NOWAIT`).Scan(&ok)
		if err != nil || !ok {
			return candy.ErrConflict
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()-$1::timestamptz BETWEEN interval '-1 second' AND interval '3 seconds'`, c.CheckedAt).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return candy.ErrConflict
	}
	return nil
}

func lockCandyActionGenerations(ctx context.Context, tx *sql.Tx, kind string, ids []int64, versions map[int64]int64) error {
	// Existing rows not yet edited after the migration have version zero.
	err := withCandyInsertLockTimeout(ctx, tx, func() error {
		_, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_membership_versions(kind,object_id)
            SELECT $1,id FROM unnest($2::bigint[]) id ORDER BY id ON CONFLICT DO NOTHING`, kind, pq.Array(ids))
		return err
	})
	if err != nil {
		return candyMembershipError(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT object_id,generation FROM candy_monitor_membership_versions
        WHERE kind=$1 AND object_id=ANY($2) ORDER BY object_id FOR UPDATE NOWAIT`, kind, pq.Array(ids))
	if err != nil {
		return candyMembershipError(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var id, gen int64
		if err = rows.Scan(&id, &gen); err != nil {
			return err
		}
		if n >= len(ids) || id != ids[n] || gen != versions[id] {
			return candy.ErrConflict
		}
		n++
	}
	if err = rows.Err(); err != nil {
		return candyMembershipError(err)
	}
	if n != len(ids) {
		return candy.ErrConflict
	}
	return nil
}

func lockCandyActionBindings(ctx context.Context, tx *sql.Tx, c service.CandyMonitorCapacityResult, accountID, groupID int64, attached bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT account_id,group_id FROM account_groups
        WHERE account_id=ANY($1) OR group_id=$2 ORDER BY account_id,group_id FOR SHARE NOWAIT`, pq.Array(c.AccountIDs), groupID)
	if err != nil {
		return candyMembershipError(err)
	}
	defer func() { _ = rows.Close() }()
	members := map[int64]bool{}
	groups := map[int64]bool{groupID: true}
	var retained []int64
	for rows.Next() {
		var a, g int64
		if err = rows.Scan(&a, &g); err != nil {
			return err
		}
		if _, ok := c.AccountGenerations[a]; !ok {
			return candy.ErrConflict
		}
		if _, ok := c.GroupGenerations[g]; !ok {
			return candy.ErrConflict
		}
		groups[g] = true
		if g == groupID {
			members[a] = true
		} else if a == accountID {
			retained = append(retained, g)
		}
	}
	if err = rows.Err(); err != nil {
		return candyMembershipError(err)
	}
	if len(groups) != len(c.GroupIDs) || !slices.Equal(retained, c.RemainingGroupIDs) || members[accountID] != attached {
		return candy.ErrConflict
	}
	for _, id := range c.AccountIDs {
		if id != accountID && !members[id] {
			return candy.ErrConflict
		}
	}
	return nil
}
