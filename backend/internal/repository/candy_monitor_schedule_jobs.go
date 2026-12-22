package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// A stale run still needs a terminal transition when its target has gone.
// Do not silently substitute a different revision's configuration.
const candyMonitorJobSQL = `
	SELECT r.id,r.admin_id,r.policy_id,r.version,r.account_id,r.group_id,COALESCE(r.action_id,0),
	       r.sequence,r.origin,COALESCE(t.upstream_model,''),COALESCE(r.token::text,''),
	       COALESCE(r.report_id::text,''),COALESCE(v.run_mode,p.run_mode,''),r.reason,
	       r.scheduled_for,r.window_end,r.latest_start,COALESCE(v.config,p.config)
	FROM candy_monitor_runs r
	LEFT JOIN candy_monitor_revisions v ON v.policy_id=r.policy_id AND v.version=r.version
	LEFT JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.version=r.version
	LEFT JOIN candy_monitor_targets t ON t.policy_id=p.id AND t.account_id=r.account_id`

func scanCandyMonitorJob(row interface{ Scan(...any) error }) (service.CandyMonitorJob, error) {
	var j service.CandyMonitorJob
	var raw []byte
	err := row.Scan(&j.ID, &j.AdminID, &j.PolicyID, &j.Version, &j.AccountID, &j.GroupID, &j.ActionID,
		&j.Sequence, &j.Origin, &j.UpstreamModel, &j.Token, &j.ReportID, &j.RunMode, &j.Reason,
		&j.ScheduledFor, &j.WindowEnd, &j.LatestStart, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return j, candy.ErrNotFound
	}
	if err != nil {
		return j, err
	}
	if json.Unmarshal(raw, &j.Config) != nil || j.UpstreamModel == "" || j.RunMode == "" {
		// Keep the identity and token available for cleanup, but never
		// dispatch using a partial configuration or a missing target.
		if j.Reason == "" {
			j.Reason = "config_changed"
		}
		j.LatestStart = j.ScheduledFor.Add(-time.Microsecond)
	}
	return j, nil
}

func loadCandyMonitorJob(ctx context.Context, tx *sql.Tx, id int64, lock bool) (service.CandyMonitorJob, error) {
	q := candyMonitorJobSQL + `
		WHERE r.id=$1 AND r.status IN ('pending','running','cancelling')`
	if lock {
		q += " FOR UPDATE OF r"
	}
	return scanCandyMonitorJob(tx.QueryRowContext(ctx, q, id))
}

// The retry index bounds the lookahead. Previously unserved targets go first
// when several pending periods wake up on the same budget or slot release.
func pendingCandyJobs(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]service.CandyMonitorJob, error) {
	rows, err := tx.QueryContext(ctx, `
		WITH fifo AS MATERIALIZED (
			SELECT id,latest_start FROM candy_monitor_runs
			WHERE status='pending' AND retry_at<=$1 AND scheduled_for<=$1
			ORDER BY retry_at,id LIMIT $3
		), ready AS MATERIALIZED (
			SELECT id FROM fifo
			UNION
			-- Look beyond a full queue for retests. After downtime also
			-- fill unused slots with live work hidden behind expired rows.
			(SELECT id FROM candy_monitor_runs
			 WHERE (SELECT count(*) FROM fifo)=$3 AND status='pending'
			   AND retry_at<=$1 AND scheduled_for<=$1 AND latest_start>=$1
			   AND (origin='retest' OR (SELECT count(*) FROM fifo WHERE latest_start>=$1)<$2)
			 ORDER BY (origin='retest') DESC,retry_at,id LIMIT $2)
		)`+candyMonitorJobSQL+`
		JOIN ready ON ready.id=r.id
		WHERE r.status='pending' AND r.retry_at<=$1 AND r.scheduled_for<=$1
		ORDER BY CASE WHEN r.latest_start<$1 THEN 2 WHEN r.origin='retest' THEN 0 ELSE 1 END,
		         t.last_valid->>'at' NULLS FIRST,r.retry_at,r.id
		LIMIT $2 FOR UPDATE OF r SKIP LOCKED`, now, limit, max(32, limit*4))
	if err != nil {
		return nil, err
	}
	return readCandyJobs(rows)
}

func expiredCandyJobs(ctx context.Context, tx *sql.Tx, now time.Time, jobs []service.CandyMonitorJob) ([]service.CandyMonitorJob, error) {
	seen := make([]int64, len(jobs))
	for i := range jobs {
		seen[i] = jobs[i].ID
	}
	rows, err := tx.QueryContext(ctx, `WITH closed AS MATERIALIZED (
		SELECT id FROM candy_monitor_runs
		WHERE status='pending' AND retry_at<=$1 AND scheduled_for<=$1 AND latest_start<$1
		  AND id<>ALL($2::bigint[])
		ORDER BY retry_at,id LIMIT $3
	)`+candyMonitorJobSQL+`
		JOIN closed ON closed.id=r.id WHERE r.status='pending' AND r.latest_start<$1
		ORDER BY r.retry_at,r.id FOR UPDATE OF r SKIP LOCKED`, now, pq.Array(seen), len(jobs))
	if err != nil {
		return nil, err
	}
	return readCandyJobs(rows)
}

func readCandyJobs(rows *sql.Rows) ([]service.CandyMonitorJob, error) {
	defer func() { _ = rows.Close() }()
	var jobs []service.CandyMonitorJob
	for rows.Next() {
		job, err := scanCandyMonitorJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
