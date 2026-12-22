package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// Enqueue after the membership change and any guard release, in their original
// transaction. A restored action supersedes even an actively leased removal.
// No old acknowledgement can match the new, database-generated revision.
func EnqueueCandyMonitorGuardSync(ctx context.Context, tx *sql.Tx, actionID int64) error {
	return resetCandyMonitorGuardSync(ctx, tx, actionID, true)
}

// A version race requires fresh acknowledgements, but must not postpone the
// 30-second warning indefinitely. Only an explicit retry or new action resets it.
func resetCandyMonitorGuardSync(ctx context.Context, tx *sql.Tx, actionID int64, restart bool) error {
	if tx == nil || actionID <= 0 {
		return candy.ErrConflict
	}
	if err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET sync=CASE WHEN $2 OR sync<>'timeout' THEN 'pending' ELSE sync END WHERE id=$1`, actionID, restart)); err != nil {
		return err
	}
	return candyChanged(tx.ExecContext(ctx, `
        INSERT INTO candy_monitor_guard_sync AS s
            (action_id,account_id,group_id,affected,account_generation,group_generation)
        SELECT a.id,a.account_id,a.group_id,ARRAY(
            SELECT group_id FROM account_groups WHERE account_id=a.account_id
            UNION SELECT a.group_id
            UNION SELECT unnest(a.retained_group_ids)
            ORDER BY 1
        ),av.generation,gv.generation
        FROM candy_monitor_actions a
        JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=a.account_id
        JOIN candy_monitor_membership_versions gv ON gv.kind='group' AND gv.object_id=a.group_id
        WHERE a.id=$1
        ON CONFLICT(action_id) DO UPDATE SET revision=EXCLUDED.revision,
            affected=ARRAY(SELECT DISTINCT n FROM unnest(s.affected || EXCLUDED.affected) n ORDER BY n),
            account_generation=EXCLUDED.account_generation,group_generation=EXCLUDED.group_generation,
            started_at=CASE WHEN $2 THEN clock_timestamp() ELSE s.started_at END,
            due_at=clock_timestamp(),attempts=0,last_failure=CASE WHEN $2 THEN '' ELSE 'version_changed' END,
            lease_owner=NULL,lease_until=NULL,snapshot_at=NULL,synced_at=NULL
        WHERE (s.account_id,s.group_id)=(EXCLUDED.account_id,EXCLUDED.group_id)`, actionID, restart))
}

// A manual retry cannot steal a live lease or repeat the business operation.
func RetryCandyMonitorGuardSyncTx(ctx context.Context, tx *sql.Tx, actionID int64) error {
	if tx == nil || actionID <= 0 {
		return candy.ErrConflict
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT a.id FROM candy_monitor_actions a
        JOIN candy_monitor_guard_sync s ON a.id=s.action_id
        WHERE a.id=$1 AND s.synced_at IS NULL AND (s.lease_until IS NULL OR s.lease_until<=clock_timestamp())
        FOR UPDATE OF a,s`, actionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrConflict
	}
	if err != nil {
		return err
	}
	return EnqueueCandyMonitorGuardSync(ctx, tx, id)
}

func candyGuardVersionsMatch(ctx context.Context, tx *sql.Tx, actionID int64) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT av.generation=s.account_generation AND gv.generation=s.group_generation
        FROM candy_monitor_guard_sync s
        JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=s.account_id
        JOIN candy_monitor_membership_versions gv ON gv.kind='group' AND gv.object_id=s.group_id
        WHERE s.action_id=$1 FOR SHARE OF av,gv`, actionID).Scan(&ok)
	return ok, err
}

// Timeout is a visible warning, never a reason to stop reconciling. Update
// even jobs waiting for another replica, without waiting on an action owner.
func candyGuardMarkTimeouts(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
        WITH expired AS (
            SELECT a.id FROM candy_monitor_guard_sync s JOIN candy_monitor_actions a ON a.id=s.action_id
            WHERE s.synced_at IS NULL AND s.started_at<=statement_timestamp()-interval '30 seconds'
              AND a.sync<>'timeout'
            ORDER BY s.started_at LIMIT 16 FOR UPDATE OF a SKIP LOCKED
        ), changed AS (
            UPDATE candy_monitor_actions SET sync='timeout' WHERE id IN (SELECT id FROM expired)
            RETURNING admin_id,policy_id,account_id,id
        )
        INSERT INTO candy_monitor_events(admin_id,policy_id,account_id,action_id,kind,reason)
            SELECT admin_id,policy_id,account_id,id,'sync_timeout','timeout' FROM changed`)
	return err
}

func (s *candyMonitorGuardStore) ClaimGuardSync(ctx context.Context, id string) (*service.CandyGuardSync, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = candyGuardMarkTimeouts(ctx, tx); err != nil {
		return nil, err
	}
	// An acknowledged process steps aside for any outstanding peer. If all
	// live processes have acknowledged but the expected fleet is incomplete,
	// allow bounded retries to converge as the fleet changes.
	var job service.CandyGuardSync
	err = tx.QueryRowContext(ctx, `
        SELECT s.action_id
        FROM candy_monitor_guard_sync s
        JOIN candy_monitor_actions a ON a.id=s.action_id
        JOIN candy_monitor_guard_instances me ON me.instance_id=$1 AND me.protocol=$2
        WHERE s.synced_at IS NULL AND s.due_at<=statement_timestamp()
          AND (s.lease_until IS NULL OR s.lease_until<=statement_timestamp())
          AND me.expires_at>statement_timestamp() AND s.group_id=ANY(me.group_ids)
          AND (NOT EXISTS (
                SELECT 1 FROM candy_monitor_guard_acks ack
                 WHERE ack.action_id=s.action_id AND ack.instance_id=$1 AND ack.revision=s.revision
              ) OR NOT EXISTS (
                SELECT 1 FROM candy_monitor_guard_instances i
                 WHERE i.expires_at>statement_timestamp() AND i.protocol=$2 AND s.group_id=ANY(i.group_ids)
                   AND NOT EXISTS (
                        SELECT 1 FROM candy_monitor_guard_acks ack WHERE ack.action_id=s.action_id
                         AND ack.instance_id=i.instance_id AND ack.revision=s.revision
                   )
              ))
        ORDER BY s.due_at,s.action_id LIMIT 1 FOR UPDATE OF a,s SKIP LOCKED`, id, candyGuardProtocol).Scan(&job.ActionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, err
	}
	current, err := candyGuardVersionsMatch(ctx, tx, job.ActionID)
	if err != nil {
		return nil, err
	}
	if !current {
		if err = resetCandyMonitorGuardSync(ctx, tx, job.ActionID, false); err != nil {
			return nil, err
		}
	}
	err = tx.QueryRowContext(ctx, `UPDATE candy_monitor_guard_sync
        SET lease_owner=$2,lease_until=clock_timestamp()+interval '15 seconds',attempts=attempts+1
        WHERE action_id=$1 RETURNING revision,account_id,group_id,affected,attempts`, job.ActionID, id).
		Scan(&job.Revision, &job.AccountID, &job.GroupID, pq.Array(&job.Affected), &job.Attempt)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *candyMonitorGuardStore) FinishGuardSync(ctx context.Context, id string, job service.CandyGuardSync, success bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockCandyGuardFleet(ctx, tx, true); err != nil {
		return err
	}
	var old string
	err = tx.QueryRowContext(ctx, `SELECT a.sync FROM candy_monitor_actions a
        JOIN candy_monitor_guard_sync s ON a.id=s.action_id
        WHERE a.id=$1 AND s.revision=$2 AND s.lease_owner=$3 AND s.lease_until>clock_timestamp()
          AND s.attempts=$4 AND s.group_id=$5 AND s.account_id=$6 AND s.synced_at IS NULL
        FOR UPDATE OF a,s`, job.ActionID, job.Revision, id, job.Attempt, job.GroupID, job.AccountID).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrConflict
	}
	if err != nil {
		return err
	}
	current, err := candyGuardVersionsMatch(ctx, tx, job.ActionID)
	if err != nil {
		return err
	}
	if !current {
		// A newer configuration won the race with Redis. Invalidate even
		// successful older acks and start again from the current truth.
		if err = resetCandyMonitorGuardSync(ctx, tx, job.ActionID, false); err != nil {
			return err
		}
		return tx.Commit()
	}
	done := false
	if success {
		err = candyChanged(tx.ExecContext(ctx, `
            INSERT INTO candy_monitor_guard_acks(action_id,instance_id,revision)
            SELECT $1,instance_id,$3 FROM candy_monitor_guard_instances
            WHERE instance_id=$2 AND expires_at>clock_timestamp() AND protocol=$4 AND $5=ANY(group_ids)
            ON CONFLICT(action_id,instance_id) DO UPDATE SET revision=EXCLUDED.revision,confirmed_at=clock_timestamp()`,
			job.ActionID, id, job.Revision, candyGuardProtocol, job.GroupID))
		if err != nil {
			return err
		}
		done, err = candyGuardFleetReady(ctx, tx, id, job.GroupID, job.ActionID, job.Revision)
		if err != nil {
			return err
		}
	}
	// A successful local acknowledgement should unblock the next replica
	// promptly. Incomplete deployments and failures use bounded backoff.
	var next string
	err = tx.QueryRowContext(ctx, `
        UPDATE candy_monitor_guard_sync s SET
            lease_owner=NULL,lease_until=NULL,
            snapshot_at=CASE WHEN $2 THEN clock_timestamp() ELSE snapshot_at END,
            synced_at=CASE WHEN $3 THEN clock_timestamp() END,
            last_failure=CASE WHEN $3 THEN '' WHEN $2 THEN 'replicas_pending' ELSE 'snapshot_unconfirmed' END,
            due_at=clock_timestamp() + interval '1 second' * CASE
              WHEN $2 AND EXISTS (
                  SELECT 1 FROM candy_monitor_guard_instances i
                   WHERE i.expires_at>statement_timestamp() AND s.group_id=ANY(i.group_ids)
                     AND NOT EXISTS (SELECT 1 FROM candy_monitor_guard_acks k
                         WHERE k.action_id=s.action_id AND k.revision=s.revision AND k.instance_id=i.instance_id)
              ) THEN 0
              WHEN attempts=1 THEN 1 WHEN attempts=2 THEN 2 WHEN attempts=3 THEN 5
              WHEN attempts=4 THEN 10 WHEN attempts=5 THEN 30 ELSE 60 END
        WHERE action_id=$1 AND lease_until>clock_timestamp()
        RETURNING CASE WHEN synced_at IS NOT NULL THEN 'synced'
            WHEN started_at<=clock_timestamp()-interval '30 seconds' THEN 'timeout'
            WHEN snapshot_at IS NOT NULL THEN 'snapshot' ELSE 'pending' END`,
		job.ActionID, success, done).Scan(&next)
	if err != nil {
		return err
	}
	if next != old {
		err = candyChanged(tx.ExecContext(ctx, `
            WITH changed AS (
                UPDATE candy_monitor_actions SET sync=$2 WHERE id=$1
                RETURNING admin_id,policy_id,account_id,id
            )
            INSERT INTO candy_monitor_events(admin_id,policy_id,account_id,action_id,kind,reason)
                SELECT admin_id,policy_id,account_id,id,'sync_'||$2,$2 FROM changed`, job.ActionID, next))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
