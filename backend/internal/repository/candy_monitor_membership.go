package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// A missing binding has no current priority or creation time. After a removal
// we carry the original values in the returned state for the action journal.
type candyMembership struct {
	AccountID, GroupID                 int64
	AccountGeneration, GroupGeneration int64
	Bound                              bool
	Priority                           int
	CreatedAt                          time.Time
	GroupIDs                           []int64
}

// Preserve the public conflict classification but distinguish a failed
// non-blocking lock from a changed generation or an invalid grant.
var errCandyMembershipBusy = fmt.Errorf("%w: membership lock busy", candy.ErrConflict)

func candyMembershipError(err error) error {
	var pg *pq.Error
	if errors.As(err, &pg) {
		switch pg.Code {
		case "55P03":
			return errCandyMembershipBusy
		case "CM001", "CM002", "40P01", "40001":
			return candy.ErrConflict
		}
	}
	return err
}

// INSERT has no NOWAIT for an uncommitted unique key. Bound the wait for
// legacy version initialization and for restoring an absent binding. A raw
// concurrent INSERT may already own the key while its trigger waits on us.
// Restore the caller's lock budget on success. All errors roll the tx back.
func withCandyInsertLockTimeout(ctx context.Context, tx *sql.Tx, insert func() error) error {
	var previous, active string
	err := tx.QueryRowContext(ctx, `SELECT setting, set_config('lock_timeout','100ms',true)
        FROM pg_settings WHERE name='lock_timeout' AND (setting='0' OR setting::int>100)`).Scan(&previous, &active)
	if errors.Is(err, sql.ErrNoRows) {
		// The caller already chose an equal or stricter timeout.
		return insert()
	}
	if err != nil {
		return err
	}
	if err = insert(); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `SELECT set_config('lock_timeout',$1,true)`, previous)
	return err
}

// Materialize the locked account first. Without it the correlated group
// lookup cannot run, even if only the group has a version row.
func lockCandyMembershipVersions(ctx context.Context, tx *sql.Tx, state *candyMembership) error {
	var group sql.NullInt64
	read := func() error {
		return tx.QueryRowContext(ctx, `WITH a AS MATERIALIZED (
			SELECT generation, $2::bigint AS group_id FROM candy_monitor_membership_versions
			WHERE kind='account' AND object_id=$1 FOR UPDATE NOWAIT
		)
		SELECT a.generation, (SELECT generation FROM candy_monitor_membership_versions
			WHERE kind='group' AND object_id=a.group_id AND a.group_id>0 FOR UPDATE NOWAIT)
		FROM a`, state.AccountID, state.GroupID).Scan(&state.AccountGeneration, &group)
	}
	// Objects predating migration 256 may have no row. A zero generation
	// is already initialized and must take the same locks as any other.
	initialize := func(kind string, id int64) error {
		err := withCandyInsertLockTimeout(ctx, tx, func() error {
			_, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_membership_versions(kind,object_id)
				VALUES ($1,$2) ON CONFLICT DO NOTHING`, kind, id)
			return err
		})
		if err != nil {
			return err
		}
		return read()
	}
	err := read()
	if errors.Is(err, sql.ErrNoRows) {
		err = initialize("account", state.AccountID)
	}
	if err != nil {
		return err
	}
	if state.GroupID > 0 && !group.Valid {
		if err = initialize("group", state.GroupID); err != nil {
			return err
		}
		if !group.Valid {
			return sql.ErrNoRows
		}
	}
	state.GroupGeneration = group.Int64
	return nil
}

// The caller first locks the policy/action. Use the same account lock as
// restricted-admin operations, then lock live objects, versions and bindings.
// Live rows are shared with admission. Version rows remain exclusive.
// NOWAIT avoids deadlocks with legacy writers acquiring these in reverse order.
// A group ID of zero requests only the account and its present memberships.
func lockCandyMembership(ctx context.Context, tx *sql.Tx, accountID, groupID int64) (candyMembership, error) {
	if tx == nil || accountID <= 0 || groupID < 0 {
		return candyMembership{}, candy.ErrConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state := candyMembership{AccountID: accountID, GroupID: groupID, GroupIDs: []int64{}}
	var locked bool
	err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('scoped_admin_account:' || $1::text, 0))`, accountID).Scan(&locked)
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	if !locked {
		return candyMembership{}, errCandyMembershipBusy
	}
	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR SHARE NOWAIT`, accountID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return candyMembership{}, service.ErrAccountNotFound
	}
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	if groupID > 0 {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM groups WHERE id=$1 AND deleted_at IS NULL FOR SHARE NOWAIT`, groupID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candyMembership{}, service.ErrGroupNotFound
		}
		if err != nil {
			return candyMembership{}, candyMembershipError(err)
		}
	}
	if err = lockCandyMembershipVersions(ctx, tx, &state); err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT group_id,priority,created_at FROM account_groups
        WHERE account_id=$1 ORDER BY group_id FOR SHARE NOWAIT`, accountID)
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var priority int
		var createdAt time.Time
		if err = rows.Scan(&id, &priority, &createdAt); err != nil {
			return candyMembership{}, err
		}
		state.GroupIDs = append(state.GroupIDs, id)
		if id == groupID {
			state.Bound, state.Priority, state.CreatedAt = true, priority, createdAt
		}
	}
	if err = rows.Err(); err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	return state, nil
}

func checkCandyMembership(ctx context.Context, tx *sql.Tx, want candyMembership, ownerID int64) (candyMembership, error) {
	if ownerID <= 0 || want.GroupID <= 0 {
		return candyMembership{}, candy.ErrConflict
	}
	got, err := lockCandyMembership(ctx, tx, want.AccountID, want.GroupID)
	if err != nil {
		return candyMembership{}, err
	}
	if got.AccountGeneration != want.AccountGeneration || got.GroupGeneration != want.GroupGeneration ||
		got.Bound != want.Bound || got.Bound && (got.Priority != want.Priority || !got.CreatedAt.Equal(want.CreatedAt)) {
		return candyMembership{}, candy.ErrConflict
	}
	if !got.Bound {
		got.Priority, got.CreatedAt = want.Priority, want.CreatedAt
	}
	return got, nil
}

// The policy owner remains exclusive through the unbound phase. Guard creation
// and removal advance both versions via the same transactional trigger.
func guardCandyMembership(ctx context.Context, tx *sql.Tx, state candyMembership, ownerID int64) (candyMembership, error) {
	got, err := checkCandyMembership(ctx, tx, state, ownerID)
	if err != nil {
		return candyMembership{}, err
	}
	if !got.Bound {
		return candyMembership{}, candy.ErrConflict
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_membership_guards
        (account_id,group_id,owner_id,account_generation,group_generation,priority,created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
		got.AccountID, got.GroupID, ownerID, got.AccountGeneration+1, got.GroupGeneration+1, got.Priority, got.CreatedAt)
	return candyMembershipAdvanced(got, result, err)
}

// A takeover may release the guard even after a configuration change. It must
// still match the current preview and never inserts the missing relationship.
func releaseCandyMembership(ctx context.Context, tx *sql.Tx, state candyMembership, ownerID int64) (candyMembership, error) {
	got, err := checkCandyMembership(ctx, tx, state, ownerID)
	if err != nil {
		return candyMembership{}, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM candy_monitor_membership_guards
        WHERE account_id=$1 AND group_id=$2 AND owner_id=$3`, got.AccountID, got.GroupID, ownerID)
	return candyMembershipAdvanced(got, result, err)
}

func candyMembershipAdvanced(state candyMembership, result sql.Result, err error) (candyMembership, error) {
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return candyMembership{}, err
	}
	if n != 1 {
		return candyMembership{}, candy.ErrConflict
	}
	state.AccountGeneration++
	state.GroupGeneration++
	return state, nil
}

// changeCandyMembership only changes the single original row. The caller
// verifies policy, evidence, routing, capacity and permissions under the same
// locks and must roll back on any error, including scheduler outbox failure.
func changeCandyMembership(ctx context.Context, tx *sql.Tx, state candyMembership, ownerID int64, restore bool) (candyMembership, error) {
	got, err := checkCandyMembership(ctx, tx, state, ownerID)
	if err != nil {
		return candyMembership{}, err
	}
	if got.Bound == restore || got.CreatedAt.IsZero() || got.CreatedAt.Nanosecond()%1000 != 0 {
		return candyMembership{}, candy.ErrConflict
	}
	// Lock at least one live retained group. A simultaneous soft deletion or
	// disable must not turn this operation into an ungrouped transition.
	var retained int64
	err = tx.QueryRowContext(ctx, `SELECT h.id FROM accounts a, groups g, groups h
        WHERE a.id=$1 AND g.id=$2 AND h.id=ANY($3) AND h.id<>g.id
          AND a.status='active' AND a.schedulable AND g.status='active'
          AND h.deleted_at IS NULL AND h.status='active'
        ORDER BY h.id LIMIT 1 FOR SHARE OF h NOWAIT`, got.AccountID, got.GroupID, pq.Array(got.GroupIDs)).Scan(&retained)
	if errors.Is(err, sql.ErrNoRows) {
		return candyMembership{}, candy.ErrConflict
	}
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}

	phase := "armed"
	if restore {
		phase = "removed"
	} else {
		// Only the exact binding being removed needs an exclusive lock.
		// Let an admission already holding it finish and reject this action.
		var exists int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM account_groups
            WHERE account_id=$1 AND group_id=$2 AND priority=$3 AND created_at=$4
            FOR UPDATE NOWAIT`, got.AccountID, got.GroupID, got.Priority, got.CreatedAt).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candyMembership{}, candy.ErrConflict
		}
		if err != nil {
			return candyMembership{}, candyMembershipError(err)
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE candy_monitor_membership_guards
        SET permit_xid=txid_current()
        WHERE account_id=$1 AND group_id=$2 AND owner_id=$3 AND phase=$4
          AND account_generation=$5 AND group_generation=$6 AND priority=$7 AND created_at=$8`,
		got.AccountID, got.GroupID, ownerID, phase, got.AccountGeneration, got.GroupGeneration, got.Priority, got.CreatedAt)
	after, err := candyMembershipAdvanced(got, result, err)
	if err != nil {
		return candyMembership{}, err
	}

	mutate := func(query string) error {
		return tx.QueryRowContext(ctx, query, got.AccountID, got.GroupID, got.Priority, got.CreatedAt).Scan(&after.Priority, &after.CreatedAt)
	}
	if restore {
		err = withCandyInsertLockTimeout(ctx, tx, func() error {
			return mutate(`INSERT INTO account_groups (account_id,group_id,priority,created_at)
                VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING RETURNING priority,created_at`)
		})
	} else {
		err = mutate(`DELETE FROM account_groups
            WHERE account_id=$1 AND group_id=$2 AND priority=$3 AND created_at=$4
            RETURNING priority,created_at`)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return candyMembership{}, candy.ErrConflict
	}
	if err != nil {
		return candyMembership{}, candyMembershipError(err)
	}
	if after.Priority != got.Priority || !after.CreatedAt.Equal(got.CreatedAt) {
		return candyMembership{}, candy.ErrConflict
	}
	// Missing/disabled triggers must not produce a seemingly valid action.
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM candy_monitor_membership_guards
        WHERE account_id=$1 AND group_id=$2 AND owner_id=$3 AND permit_xid IS NULL
          AND account_generation=$4 AND group_generation=$5)`,
		got.AccountID, got.GroupID, ownerID, after.AccountGeneration, after.GroupGeneration).Scan(&consumed)
	if err != nil {
		return candyMembership{}, err
	}
	if !consumed {
		return candyMembership{}, candy.ErrConflict
	}

	after.Bound = restore
	index, _ := slices.BinarySearch(got.GroupIDs, got.GroupID)
	ids := slices.Clone(got.GroupIDs)
	if restore {
		after.GroupIDs = slices.Insert(ids, index, got.GroupID)
	} else {
		after.GroupIDs = slices.Delete(ids, index, index+1)
	}
	affected := mergeGroupIDs(got.GroupIDs, after.GroupIDs)
	err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountGroupsChanged, &got.AccountID, nil, buildSchedulerGroupPayload(affected))
	if err != nil {
		return candyMembership{}, err
	}
	return after, nil
}
