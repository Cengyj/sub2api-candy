package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

var _ service.CandyMonitorCapacitySource = (*candyMonitorRepository)(nil)

// A single MVCC snapshot for attribution, recent errors and peak load. Read
// the caller's whole scope, including retained groups and shared accounts.
// No identities, credentials, URLs or user content leave the database.
// The zero scope is deliberately global for shared simple-mode scheduling.
const candyCapacitySQL = `
WITH target AS MATERIALIZED (
    -- Runtime usage updates do not advance membership generations. This
    -- short-lived row identity changes even for two writes in one tx.
    SELECT id, credentials, extra, platform, type, xmin::text || '/' || ctid::text AS row_version FROM accounts
    WHERE id=ANY($2::bigint[]) AND deleted_at IS NULL
),
scope AS MATERIALIZED (
    SELECT group_id AS id FROM account_groups WHERE account_id=ANY($2::bigint[])
    UNION SELECT $1::bigint WHERE $1::bigint>0
),
-- Distinct rows may still use the same credential, workspace or refresh
-- token. Compare inside PostgreSQL, even against accounts outside the group.
identities AS MATERIALIZED (
    SELECT a.id, x.value
    FROM target a
    CROSS JOIN LATERAL (VALUES
        (a.credentials->>'api_key'), (a.credentials->>'access_token'),
        (a.credentials->>'refresh_token'), (lower(btrim(a.credentials->>'chatgpt_account_id'))),
        (lower(btrim(a.credentials->>'workspace_id'))), (lower(btrim(a.credentials->>'organization_id'))),
        (lower(btrim(a.credentials->>'org_id'))), (lower(btrim(a.credentials->>'chatgpt_workspace_id'))),
        (lower(btrim(a.extra->>'organization_id'))), (lower(btrim(a.extra->>'org_id'))),
        (lower(btrim(a.extra->>'workspace_id'))), (lower(btrim(a.extra->>'chatgpt_workspace_id')))
    ) AS x(value)
    WHERE NULLIF(btrim(x.value),'') IS NOT NULL
),
traffic AS MATERIALIZED (
    SELECT created_at, duration_ms, first_token_ms, stream, account_id, group_id,
           created_at>=now()-interval '15 minutes' AS recent
    FROM usage_logs
    WHERE created_at>now()-interval '168 hours'
      AND ($1::bigint=0 OR group_id IN (SELECT id FROM scope) OR account_id=ANY($2::bigint[]))
    LIMIT 100001
),
pool AS MATERIALIZED (
    SELECT NOT EXISTS (SELECT 1 FROM api_keys WHERE deleted_at IS NULL
                       AND ($1::bigint=0 OR group_id IN (SELECT id FROM scope)))
       AND NOT EXISTS (SELECT 1 FROM traffic) AS dedicated
),
-- Compare recent business latency to the preceding part of the seven-day
-- window. Unknown streaming first-token times cannot count as healthy.
latency AS (
    SELECT percentile_disc(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE recent) AS duration,
           percentile_disc(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE NOT recent) AS prior_duration,
           percentile_disc(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE recent) AS first_token,
           percentile_disc(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE NOT recent) AS prior_first_token,
           bool_and(duration_ms BETWEEN 1 AND 90000
                    AND (NOT stream OR first_token_ms IS NOT NULL)
                    AND (first_token_ms IS NULL OR first_token_ms BETWEEN 0 AND LEAST(duration_ms,20000)))
               FILTER (WHERE recent) AS valid
    FROM traffic
),
-- The collector writes one global sample at the preceding minute boundary,
-- then publishes its heartbeat. Never skip a newer bad or empty sample.
latest_ops AS MATERIALIZED (
    SELECT created_at, success_count, error_count_total, db_ok, redis_ok, concurrency_queue_depth,
           duration_p95_ms, ttft_p95_ms
    FROM ops_system_metrics
    WHERE window_minutes=1 AND platform IS NULL AND group_id IS NULL
    ORDER BY created_at DESC, id DESC LIMIT 1
),
-- usage_logs.created_at is the completion timestamp. Add a second to
-- each measured duration to avoid treating rounded short calls as empty.
-- Starts sort before finishes at a tie, which overcounts conservatively.
events AS (
    SELECT created_at-(duration_ms::bigint+1000)*interval '1 ms' AS at_time, 1 AS delta FROM traffic
    UNION ALL
    SELECT created_at, -1 FROM traffic
),
load AS (
    SELECT sum(delta) OVER (ORDER BY at_time,delta DESC) AS occupied FROM events
)
SELECT now(),
    (SELECT count(*) FROM target)=cardinality($2::bigint[])
    AND NOT EXISTS (
        SELECT 1 FROM account_groups
        WHERE group_id=$1 AND NOT (account_id=ANY($2::bigint[]))
    )
    AND NOT EXISTS (
        SELECT 1 FROM groups g WHERE g.deleted_at IS NULL
        AND (g.fallback_group_id IN (SELECT id FROM scope)
             OR g.fallback_group_id_on_invalid_request IN (SELECT id FROM scope))
    )
    AND NOT EXISTS (SELECT 1 FROM channel_groups WHERE group_id IN (SELECT id FROM scope))
    AND NOT EXISTS (SELECT 1 FROM composite_model_routes
                    WHERE deleted_at IS NULL AND enabled AND group_id IN (SELECT id FROM scope))
    AND NOT EXISTS (SELECT 1 FROM accounts
                    WHERE deleted_at IS NULL AND parent_account_id=ANY($2::bigint[]))
    AND NOT EXISTS (
        SELECT 1 FROM accounts b
        CROSS JOIN LATERAL (VALUES
            (b.credentials->>'api_key'), (b.credentials->>'access_token'),
            (b.credentials->>'refresh_token'), (lower(btrim(b.credentials->>'chatgpt_account_id'))),
            (lower(btrim(b.credentials->>'workspace_id'))), (lower(btrim(b.credentials->>'organization_id'))),
            (lower(btrim(b.credentials->>'org_id'))), (lower(btrim(b.credentials->>'chatgpt_workspace_id'))),
            (lower(btrim(b.extra->>'organization_id'))), (lower(btrim(b.extra->>'org_id'))),
            (lower(btrim(b.extra->>'workspace_id'))), (lower(btrim(b.extra->>'chatgpt_workspace_id')))
        ) AS x(value)
        JOIN identities i ON i.id<>b.id AND i.value=x.value
        WHERE b.deleted_at IS NULL
    ) AS dependencies_clear,
    (SELECT dedicated FROM pool) AS dedicated,
    (SELECT count(*)<=100000
        AND count(DISTINCT floor(extract(epoch FROM (now()-created_at))/86400))=7
        AND count(DISTINCT account_id) FILTER (WHERE account_id=ANY($2::bigint[]))=cardinality($2::bigint[])
        AND bool_and(duration_ms IS NOT NULL AND duration_ms>=0 AND created_at<=now())
        AND max(created_at)>=now()-interval '15 minutes'
     FROM traffic) IS TRUE AS history_complete,
    COALESCE((SELECT max(occupied) FROM load),0),
    NOT EXISTS (
        SELECT 1 FROM ops_error_logs
        WHERE created_at>=now()-interval '15 minutes'
        AND ($1::bigint=0 OR group_id IN (SELECT id FROM scope) OR account_id=ANY($2::bigint[]))
    ) AND ((SELECT dedicated FROM pool) OR EXISTS (
        SELECT 1 FROM settings cfg
        CROSS JOIN ops_job_heartbeats h CROSS JOIN latest_ops m CROSS JOIN latency l
        WHERE cfg.key='ops_monitoring_enabled' AND lower(btrim(cfg.value))='true'
          AND h.job_name='ops_metrics_collector' AND h.last_error_at IS NULL
          AND cfg.updated_at<=h.last_run_at AND h.last_run_at<=h.last_success_at
          AND h.last_success_at BETWEEN now()-interval '2 minutes' AND now()
          AND m.created_at=date_trunc('minute',h.last_run_at)
          AND m.created_at BETWEEN now()-interval '3 minutes' AND now()
          AND m.db_ok AND m.redis_ok AND m.concurrency_queue_depth=0
          AND m.success_count>0 AND m.error_count_total=0
          AND m.duration_p95_ms BETWEEN 1 AND 30000
          AND (m.ttft_p95_ms IS NULL OR m.ttft_p95_ms BETWEEN 0 AND 8000)
          AND l.valid AND l.duration BETWEEN 1 AND 30000 AND l.duration<=2::bigint*l.prior_duration
          AND (l.first_token IS NULL OR
               (l.first_token BETWEEN 0 AND 8000 AND l.first_token<=2::bigint*l.prior_first_token))
    )) AS recent_healthy,
    NOT EXISTS (SELECT 1 FROM api_keys WHERE deleted_at IS NULL
        AND group_id<>$1 AND group_id IN (SELECT id FROM scope))
        AND NOT EXISTS (SELECT 1 FROM traffic WHERE group_id IS DISTINCT FROM $1) AS other_groups_idle,
    COALESCE((SELECT jsonb_object_agg(t.id::text,COALESCE(v.generation,0))
              FROM target t LEFT JOIN candy_monitor_membership_versions v
              ON v.kind='account' AND v.object_id=t.id),'{}'::jsonb),
    COALESCE((SELECT jsonb_object_agg(g.id::text,COALESCE(v.generation,0))
              FROM scope g LEFT JOIN candy_monitor_membership_versions v
              ON v.kind='group' AND v.object_id=g.id),'{}'::jsonb),
    COALESCE((SELECT jsonb_object_agg(t.id::text,t.row_version)
              FROM target t WHERE t.platform='openai' AND t.type='oauth'),'{}'::jsonb)`

func (r *candyMonitorRepository) CandyMonitorCapacitySnapshot(ctx context.Context, groupID int64, accountIDs []int64) (service.CandyMonitorCapacitySnapshot, error) {
	var s service.CandyMonitorCapacitySnapshot
	if r == nil || r.db == nil || groupID < 0 || len(accountIDs) == 0 || len(accountIDs) > 64 {
		return s, errors.New("invalid candy capacity scope")
	}
	return scanCandyMonitorCapacity(r.db.QueryRowContext(ctx, candyCapacitySQL, groupID, pq.Array(accountIDs)))
}

func scanCandyMonitorCapacity(row *sql.Row) (service.CandyMonitorCapacitySnapshot, error) {
	var s service.CandyMonitorCapacitySnapshot
	var accounts, groups, oauthRows []byte
	err := row.Scan(
		&s.AsOf, &s.DependenciesClear, &s.Dedicated, &s.HistoryComplete, &s.PeakSlots, &s.RecentHealthy, &s.OtherGroupsIdle, &accounts, &groups, &oauthRows,
	)
	if err != nil {
		return service.CandyMonitorCapacitySnapshot{}, err
	}
	if err := json.Unmarshal(accounts, &s.AccountGenerations); err != nil {
		return service.CandyMonitorCapacitySnapshot{}, err
	}
	if err := json.Unmarshal(groups, &s.GroupGenerations); err != nil {
		return service.CandyMonitorCapacitySnapshot{}, err
	}
	if err := json.Unmarshal(oauthRows, &s.OAuthRowVersions); err != nil {
		return service.CandyMonitorCapacitySnapshot{}, err
	}
	return s, nil
}
