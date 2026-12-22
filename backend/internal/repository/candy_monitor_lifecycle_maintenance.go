package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Maintain runs even when new work is disabled. Only the short authorization
// sweep holds the same site lock as dispatch. Each history batch is a separate
// statement and may be retried by any worker after a crash.
func (r *candyMonitorRepository) Maintain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	cursor, err := maintainCandyAuthorizations(ctx, tx, r.maintenanceCursor.Load())
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.maintenanceCursor.Store(cursor)
	var progress candyHistoryProgress
	if previous := r.historyCursor.Load(); previous != nil {
		progress = *previous
	}
	// Keep the last completed pages even if a later statement times out.
	// This hint is process-local. Repeating a page after restart is safe.
	err = progress.prune(ctx, r.db)
	r.historyCursor.Store(&progress)
	return err
}

type candyPolicyCheck struct {
	policy, admin, account  int64
	expired, removalExpired bool
	revoke                  string
}

const candyMaintenanceBatch = 16

// Keep a bounded rotation through active owners. Time-based grants are
// checked synchronously at claim, before dispatch and again before any
// mutation. This sweep also revokes them when no target is currently due.
func candyAuthorizationBatch(ctx context.Context, tx *sql.Tx, site candy.MonitorSettings, cursor int64) ([]candyPolicyCheck, error) {
	rows, err := tx.QueryContext(ctx, `
		WITH batch AS MATERIALIZED (
			SELECT id,admin_id,expires_at,removal_until
			FROM candy_monitor_policies
			WHERE state='enabled' AND id>$1 ORDER BY id
			LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		SELECT p.id,p.admin_id,p.expires_at IS NULL OR p.expires_at<=$3,
			p.removal_until IS NOT NULL AND (p.removal_until<=$3 OR NOT $4),
			COALESCE(a.account_id,0),COALESCE(a.revoke,'')
		FROM batch p LEFT JOIN LATERAL (
			SELECT t.account_id,CASE WHEN a.retest_until<=$3 THEN 'revoke-retest' ELSE 'revoke-restore' END AS revoke
			FROM candy_monitor_targets t JOIN candy_monitor_actions a ON t.action_id=a.id
			WHERE t.policy_id=p.id AND a.policy_id=p.id AND a.admin_id=p.admin_id
				AND a.account_id=t.account_id AND a.state IN ('removed','conflict') AND a.control_kind=''
				AND (a.retest_until<=$3 OR (a.auto_restore_until IS NOT NULL
					AND (a.auto_restore_until<=$3 OR NOT $5 OR a.retest_until IS NULL)))
			ORDER BY t.account_id LIMIT 1
		) a ON true ORDER BY p.id`, cursor, candyMaintenanceBatch, site.AsOf, site.AllowRemoval, site.AllowAutoRestore)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var batch []candyPolicyCheck
	for rows.Next() {
		var p candyPolicyCheck
		if err = rows.Scan(&p.policy, &p.admin, &p.expired, &p.removalExpired, &p.account, &p.revoke); err != nil {
			return nil, err
		}
		batch = append(batch, p)
	}
	return batch, rows.Err()
}

func maintainCandyAuthorizations(ctx context.Context, tx *sql.Tx, cursor int64) (int64, error) {
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return 0, err
	}
	batch, err := candyAuthorizationBatch(ctx, tx, site, cursor)
	if err != nil {
		return 0, err
	}
	if len(batch) == 0 && cursor != 0 {
		batch, err = candyAuthorizationBatch(ctx, tx, site, 0)
		if err != nil {
			return 0, err
		}
	}
	owners := make(map[int64]bool)
	for _, p := range batch {
		reason := ""
		switch {
		case p.expired:
			reason = "expired"
		case !site.Enabled:
			reason = "disabled"
		case p.removalExpired:
			reason = "authorization_expired"
		default:
			valid, checked := owners[p.admin]
			if !checked {
				err = monitorAuthorize(ctx, tx, p.admin)
				if err != nil && !errors.Is(err, candy.ErrNotFound) {
					return 0, err
				}
				valid = err == nil
				owners[p.admin] = valid
			}
			if valid {
				valid, err = monitorCurrentGrant(ctx, tx, p.policy)
				if err != nil {
					return 0, err
				}
			}
			if !valid {
				reason = "authorization_revoked"
			}
		}
		if reason != "" {
			if err = pauseCandyPolicies(ctx, tx, []int64{p.policy}, p.admin, reason); err != nil {
				return 0, err
			}
		} else if p.revoke != "" {
			// Retest and automatic restoration are independent grants. An
			// expired one never consumes another action or renews the policy.
			scope, err := lockCandyActionScope(ctx, tx, p.admin, p.policy, p.account)
			if err != nil {
				return 0, err
			}
			if err = scope.changeAuthorization(ctx, tx, p.revoke, site.AsOf); err != nil {
				return 0, err
			}
		}
	}
	if len(batch) < candyMaintenanceBatch {
		return 0, nil
	}
	return batch[len(batch)-1].policy, nil
}

// Bound the index scan before checking eligibility. A long-lived hold at
// the head of the index must not make newer rows unreachable. A full page
// advances even if every row is protected or locked. Revisit skipped rows
// on the next pass through the index.
const candyHistoryTail = `
	SELECT stamp,id,(SELECT count(*) FROM page) FROM page ORDER BY stamp DESC,id DESC LIMIT 1`

// A terminal report is collectible only through its exact monitor link.
// Deleting the run cascades to expired budget rows and deleting the report
// cascades to its rounds. Never delete a manual report, guess a missing
// link, or prune any evidence while a disposition remains unsettled. A
// continuous chain of weekly failures can span more than 90 days before
// opening a disposition. Retain that chain and its events until replaced.
// Ordinary continuous retests can recur indefinitely and do not become
// permanent evidence just because the same disposition is still open.
const pruneCandyRunsSQL = `
	WITH page AS MATERIALIZED (
		SELECT finished_at AS stamp,id FROM candy_monitor_runs
		WHERE finished_at<` + candyCutoff + ` AND (finished_at,id)>($2::timestamptz,$3::bigint)
		ORDER BY finished_at,id LIMIT $1
	), candidates AS (
		SELECT r.id FROM page s JOIN candy_monitor_runs r ON r.id=s.id AND r.finished_at=s.stamp
		WHERE r.status IN ('completed','cancelled','skipped','failed','expired') AND r.lease_until IS NULL
		  AND NOT EXISTS (SELECT 1 FROM candy_monitor_reservations b WHERE b.run_id=r.id AND b.release_at>NOW())
		  AND NOT EXISTS (
			SELECT 1 FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
			WHERE t.policy_id=r.policy_id AND t.account_id=r.account_id AND p.state='enabled'
			  AND p.admin_id=r.admin_id AND p.version=r.version AND t.evidence->'run_ids' @> jsonb_build_array(r.id))
		  AND NOT EXISTS (
			SELECT 1 FROM candy_monitor_actions a WHERE a.policy_id=r.policy_id AND a.account_id=r.account_id
			  AND ((a.id=r.action_id AND (a.control_kind='' OR r.origin<>'retest')) OR r.id=ANY(a.evidence_run_ids))
			  AND (a.state IN ('removed','conflict') OR a.sync<>'synced'))
		  AND NOT EXISTS (
			SELECT 1 FROM candy_evaluation_reports e WHERE e.monitor_run_id=r.id
			  AND (e.id IS DISTINCT FROM r.report_id OR e.account_id<>r.account_id OR e.admin_id<>r.admin_id
			       OR e.lease_until IS NOT NULL OR e.created_at>=` + candyCutoff + `))
		  AND (r.report_id IS NULL OR NOT EXISTS (SELECT 1 FROM candy_evaluation_reports e WHERE e.monitor_run_id=r.id)
		       OR EXISTS (SELECT 1 FROM candy_evaluation_reports e WHERE e.monitor_run_id=r.id AND e.id=r.report_id
		           AND e.account_id=r.account_id AND e.admin_id=r.admin_id AND e.lease_until IS NULL
		           AND e.created_at<` + candyCutoff + ` FOR UPDATE OF e SKIP LOCKED))
		ORDER BY r.finished_at,r.id FOR UPDATE OF r SKIP LOCKED
	), removed AS (
		DELETE FROM candy_monitor_runs r USING candidates c WHERE r.id=c.id
		RETURNING r.id,r.report_id,r.admin_id,r.account_id
	), reports AS (
		DELETE FROM candy_evaluation_reports e USING removed r
		WHERE e.monitor_run_id=r.id AND e.id=r.report_id AND e.admin_id=r.admin_id AND e.account_id=r.account_id
		  AND e.lease_until IS NULL AND e.created_at<` + candyCutoff + `
	)` + candyHistoryTail

// Keep the action ledger, policy revisions and all open disposition audits.
// Closed action histories live for at least a year after synchronization.
// Continuous actions are committed synchronously, without a guard-sync row.
// Some events precede removal and have only a policy or a proof run ID.
// Split the references by key so a routine event need not walk the action
// ledger for a whole account. Only an exact continuous attempt may bypass
// the long audit period and it must not be part of a live proof.
const pruneCandyEventsSQL = `
	WITH page AS MATERIALIZED (
		SELECT created_at AS stamp,id FROM candy_monitor_events
		WHERE created_at<` + candyCutoff + ` AND (created_at,id)>($2::timestamptz,$3::bigint)
		ORDER BY created_at,id LIMIT $1
	), candidates AS (
		SELECT e.id FROM page s JOIN candy_monitor_events e ON e.id=s.id AND e.created_at=s.stamp
		WHERE NOT EXISTS (
			SELECT 1 FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
			WHERE t.policy_id=e.policy_id AND t.account_id=e.account_id AND p.state='enabled'
			  AND p.admin_id=e.admin_id AND t.evidence->'run_ids' @> jsonb_build_array(e.run_id))
		  AND CASE WHEN e.run_id IS NOT NULL AND e.kind IN ('completed','cancelled','skipped','failed','expired','protected')
		           AND EXISTS (SELECT 1 FROM candy_monitor_actions x WHERE x.id=e.action_id AND x.control_kind<>''
		               AND x.policy_id=e.policy_id AND x.account_id=e.account_id AND x.admin_id=e.admin_id
		               AND e.run_id<>ALL(x.evidence_run_ids)) THEN TRUE
		      ELSE (e.action_id IS NULL OR e.created_at<NOW()-INTERVAL '365 days') AND NOT EXISTS (
			SELECT 1 FROM (
				SELECT e.action_id AS id
				UNION ALL SELECT x.id FROM candy_monitor_actions x
					WHERE e.action_id IS NULL AND e.run_id IS NULL AND x.policy_id=e.policy_id
					  AND (e.account_id IS NULL OR x.account_id=e.account_id)
				UNION ALL SELECT x.id FROM candy_monitor_actions x
					WHERE e.action_id IS NULL AND e.run_id IS NOT NULL AND x.evidence_run_ids @> ARRAY[e.run_id]
				UNION ALL SELECT r.action_id FROM candy_monitor_runs r
					WHERE e.action_id IS NULL AND r.id=e.run_id
			) ref JOIN candy_monitor_actions a ON a.id=ref.id
			LEFT JOIN candy_monitor_guard_sync g ON g.action_id=a.id
			WHERE (a.id=e.action_id OR (a.policy_id=e.policy_id AND (e.account_id IS NULL OR a.account_id=e.account_id)))
			  AND (a.state IN ('removed','conflict') OR a.sync<>'synced'
			       OR e.created_at>=NOW()-INTERVAL '365 days'
			       OR CASE WHEN a.control_kind='' THEN g.synced_at IS NULL
			               OR GREATEST(a.restored_at,g.synced_at)>=NOW()-INTERVAL '365 days'
			           WHEN a.state='restored' THEN a.restored_at IS NULL OR a.restored_at>=NOW()-INTERVAL '365 days'
			           ELSE EXISTS (SELECT 1 FROM candy_monitor_events x WHERE x.action_id=a.id
			               AND x.kind='taken_over' AND x.created_at>=NOW()-INTERVAL '365 days') END)) END
		ORDER BY e.created_at,e.id FOR UPDATE OF e SKIP LOCKED
	), removed AS (
		DELETE FROM candy_monitor_events e USING candidates c WHERE e.id=c.id
	)` + candyHistoryTail

type candyMaintenanceStore interface {
	sqlExecutor
	candyGuardQuerier
}

type candyHistoryProgress struct {
	events, runs candyHistoryKey
	nextIsRun    bool
}

type candyHistoryKey struct {
	stamp time.Time
	id    int64
}

func (k *candyHistoryKey) advance(ctx context.Context, db candyMaintenanceStore, query string, limit int) (bool, error) {
	var tail candyHistoryKey
	var count int
	err := db.QueryRowContext(ctx, query, limit, k.stamp, k.id).Scan(&tail.stamp, &tail.id, &count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if count < limit {
		*k = candyHistoryKey{}
		return false, nil
	}
	*k = tail
	return true, nil
}

func (p *candyHistoryProgress) prune(ctx context.Context, db candyMaintenanceStore) error {
	for _, q := range []string{
		`DELETE FROM candy_monitor_previews WHERE id IN (
			SELECT id FROM candy_monitor_previews WHERE expires_at<=NOW()
			ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)`,
		`DELETE FROM candy_monitor_operations WHERE operation_id IN (
			SELECT operation_id FROM candy_monitor_operations WHERE created_at<` + candyCutoff + `
			ORDER BY created_at LIMIT 64 FOR UPDATE SKIP LOCKED)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	// 16 ticks every 250 ms allow 3,840 runs per worker per minute.
	// Alternate small, independently committed pages of at most 4,096
	// runs and 8,192 events in total, under the same 5-second deadline.
	runs, events := true, true
	for i := 0; i < 2*32 && (runs || events); i++ {
		run := p.nextIsRun
		p.nextIsRun = !run
		var err error
		switch {
		case run && runs:
			runs, err = p.runs.advance(ctx, db, pruneCandyRunsSQL, 128)
		case !run && events:
			events, err = p.events.advance(ctx, db, pruneCandyEventsSQL, 256)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
