package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Apply already owns the settings lock, shared by scheduling, dispatch and
// disposition changes. Sync workers may finish independently. A continuous
// action can be closed and marked synced while its cache repair is pending.
// A later repair for a different action must not block the old policy.
const candyPolicyInUseSQL = `SELECT EXISTS (
	SELECT 1 FROM candy_monitor_actions x
	WHERE x.policy_id=$1 AND (
		x.state IN ('removed','conflict') OR x.sync<>'synced'
		OR EXISTS (SELECT 1 FROM candy_monitor_guard_sync g
			WHERE g.action_id=x.id AND g.synced_at IS NULL)
		OR EXISTS (SELECT 1 FROM candy_monitor_control_sync s
			WHERE s.account_id=x.account_id AND s.action_id=x.id AND s.confirmed_at IS NULL)
	)
) OR EXISTS (
	SELECT 1 FROM candy_monitor_targets WHERE policy_id=$1 AND action_id IS NOT NULL
) OR EXISTS (
	SELECT 1 FROM candy_monitor_membership_guards
	WHERE owner_id=$1 AND (phase<>'armed' OR permit_xid IS NOT NULL)
)`

func deleteCandyPolicy(ctx context.Context, tx *sql.Tx, admin int64, cmd candy.MonitorCommand) error {
	if admin <= 0 || cmd.ID <= 0 || cmd.Version <= 0 {
		return candy.ErrInvalid
	}
	var version int64
	err := tx.QueryRowContext(ctx, `SELECT version FROM candy_monitor_policies
		WHERE id=$1 AND admin_id=$2 AND deleted_at IS NULL FOR UPDATE`, cmd.ID, admin).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	if version != cmd.Version {
		return candy.ErrConflict
	}
	var inUse bool
	if err = tx.QueryRowContext(ctx, candyPolicyInUseSQL, cmd.ID).Scan(&inUse); err != nil {
		return err
	}
	if inUse {
		return candy.ErrPolicyInUse
	}

	// Advance the version so late receipts can settle the original run but
	// cannot change the last observed evidence. A normal pause clears it.
	if err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_policies
		SET version=version+1,state='paused',expires_at=NULL,removal_until=NULL,
		    deleted_at=statement_timestamp(),updated_at=statement_timestamp()
		WHERE id=$1 AND admin_id=$2 AND version=$3 AND deleted_at IS NULL`, cmd.ID, admin, version)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET next_due=NULL,rate_limit_until=NULL
		WHERE policy_id=$1 AND next_due IS NOT NULL`, cmd.ID); err != nil {
		return err
	}
	if err = cancelCandyWork(ctx, tx, cmd.ID, "paused"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_membership_guards
		WHERE owner_id=$1 AND phase='armed' AND permit_xid IS NULL`, cmd.ID); err != nil {
		return candyMembershipError(err)
	}
	if err = monitorRevision(ctx, tx, cmd.ID); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, admin, cmd.ID, 0, 0, 0, "delete", "")
}
