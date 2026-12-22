package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// One durable row per account, independent of the ordinary outbox. An
// existing action may still need repair after its policy is disabled.
func (s *candyMonitorGuardStore) ClaimControlSync(ctx context.Context, id string) (*service.CandyGuardSync, error) {
	job := service.CandyGuardSync{Control: true}
	err := s.db.QueryRowContext(ctx, `
        WITH candidate AS (
            SELECT q.account_id FROM candy_monitor_control_sync q
            JOIN candy_monitor_guard_instances me ON me.instance_id=$1 AND me.protocol=$2
            WHERE q.confirmed_at IS NULL AND q.due_at<=statement_timestamp()
              AND (q.lease_until IS NULL OR q.lease_until<=statement_timestamp())
              AND me.expires_at>statement_timestamp() AND me.control_epoch>=q.revision
              AND q.account_id=ANY(me.control_ids)
              AND NOT EXISTS (
                  SELECT 1 FROM candy_monitor_guard_instances i
                  WHERE i.expires_at>statement_timestamp()
                    AND (i.protocol<>me.protocol OR i.run_mode<>me.run_mode)
              )
            ORDER BY q.due_at,q.account_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
        )
        UPDATE candy_monitor_control_sync q
           SET lease_owner=$1,lease_until=clock_timestamp()+interval '30 seconds',attempts=q.attempts+1
          FROM candidate c WHERE q.account_id=c.account_id
        RETURNING q.action_id,q.account_id,q.revision,q.attempts,
                  COALESCE((SELECT generation FROM candy_monitor_membership_versions
                             WHERE kind='account' AND object_id=q.account_id),0),
                  ARRAY(SELECT unnest(q.affected) UNION
                        SELECT group_id FROM account_groups WHERE account_id=q.account_id ORDER BY 1)`,
		id, candyGuardProtocol).Scan(&job.ActionID, &job.AccountID, &job.Revision, &job.Attempt,
		&job.AccountGeneration, pq.Array(&job.Affected))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *candyMonitorGuardStore) FinishControlSync(ctx context.Context, id string, job service.CandyGuardSync, success bool) error {
	if !job.Control || id == "" || job.AccountID <= 0 || job.Revision <= 0 || job.Attempt <= 0 {
		return candy.ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	reason := "snapshot_unconfirmed"
	if success {
		if err = lockCandyGuardFleet(ctx, tx, true); err != nil {
			return err
		}
		// Lock in the same order as domain mutations. A human edit during
		// the Redis reads invalidates the result, even if values match again.
		var generation int64
		err = tx.QueryRowContext(ctx, `
            SELECT generation FROM candy_monitor_membership_versions
             WHERE kind='account' AND object_id=$1 FOR SHARE`, job.AccountID).Scan(&generation)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		reason = "version_changed"
		if err == nil && generation == job.AccountGeneration {
			// Redis is shared. Each live replica must also have invalidated
			// its local directories and forgotten pre-change fallback loads.
			var published bool
			err = tx.QueryRowContext(ctx, `
                SELECT EXISTS (
                    SELECT 1 FROM candy_monitor_guard_instances me
                    WHERE me.instance_id=$1 AND me.protocol=$2 AND me.expires_at>statement_timestamp()
                      AND NOT EXISTS (
                          SELECT 1 FROM candy_monitor_guard_instances i
                          WHERE i.expires_at>statement_timestamp() AND (
                              i.protocol<>me.protocol OR i.run_mode<>me.run_mode
                              OR i.control_epoch<$3 OR ($4=ANY(i.control_ids)) IS NOT TRUE
                          )
                      )
                )`, id, candyGuardProtocol, job.Revision, job.AccountID).Scan(&published)
			if err != nil {
				return err
			}
			reason = "replicas_pending"
			if published {
				reason = ""
			}
		}
	}
	err = candyChanged(tx.ExecContext(ctx, `
        UPDATE candy_monitor_control_sync SET lease_owner=NULL,lease_until=NULL,last_failure=$6,
            confirmed_at=CASE WHEN $6='' THEN clock_timestamp() END,
            due_at=clock_timestamp() + interval '1 second' * CASE
                WHEN attempts<3 THEN 1 WHEN attempts<5 THEN 5 WHEN attempts<7 THEN 15 ELSE 30 END
        WHERE account_id=$1 AND action_id=$2 AND revision=$3 AND attempts=$4
          AND lease_owner=$5 AND lease_until>clock_timestamp() AND confirmed_at IS NULL`,
		job.AccountID, job.ActionID, job.Revision, job.Attempt, id, reason))
	if err != nil {
		return err
	}
	return tx.Commit()
}
