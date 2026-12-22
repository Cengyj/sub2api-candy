//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorMembershipVersionInitialization(t *testing.T) {
	ctx, db := t.Context(), candyGuardDatabase(t)
	// BEFORE INSERT also observes attempts suppressed by ON CONFLICT.
	_, err := db.ExecContext(ctx, `
		UPDATE candy_monitor_membership_versions SET generation=CASE kind WHEN 'account' THEN 7 ELSE 9 END;
		CREATE TABLE attempts (id serial, attempt text);
		CREATE FUNCTION note_init() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO attempts(attempt) VALUES (NEW.kind || ':' || current_setting('lock_timeout'));
			RETURN NEW;
		END $$;
		CREATE TRIGGER note_init BEFORE INSERT ON candy_monitor_membership_versions
			FOR EACH ROW EXECUTE FUNCTION note_init()`)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, setup, budget, attempts string
		groupID, account, group       int64
	}{
		{"existing", "", "350ms", "", 20, 7, 9},
		{"zero", "UPDATE candy_monitor_membership_versions SET generation=0", "0", "", 20, 0, 0},
		{"missing account", "DELETE FROM candy_monitor_membership_versions WHERE kind='account'", "350ms", "account:100ms", 20, 0, 9},
		{"missing group", "DELETE FROM candy_monitor_membership_versions WHERE kind='group'", "35ms", "group:35ms", 20, 7, 0},
		{"missing both", "DELETE FROM candy_monitor_membership_versions", "0", "account:100ms,group:100ms", 20, 0, 0},
		{"account only", "DELETE FROM candy_monitor_membership_versions", "35ms", "account:35ms", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := candyGuardTestTx(t, db)
			if tc.setup != "" {
				_, err := tx.ExecContext(ctx, tc.setup)
				require.NoError(t, err)
			}
			_, err := tx.ExecContext(ctx, "SELECT set_config('lock_timeout',$1,true)", tc.budget)
			require.NoError(t, err)
			got, err := lockCandyMembership(ctx, tx, 10, tc.groupID)
			require.NoError(t, err)
			require.Equal(t, tc.account, got.AccountGeneration)
			require.Equal(t, tc.group, got.GroupGeneration)
			require.Equal(t, tc.groupID > 0, got.Bound)
			require.Equal(t, []int64{20, 21}, got.GroupIDs)
			again, err := lockCandyMembership(ctx, tx, 10, tc.groupID)
			require.NoError(t, err)
			require.Equal(t, got, again)
			var budget, attempts string
			err = tx.QueryRowContext(ctx, `SELECT current_setting('lock_timeout'),
				COALESCE(string_agg(attempt,',' ORDER BY id),'') FROM attempts`).Scan(&budget, &attempts)
			require.NoError(t, err)
			require.Equal(t, tc.budget, budget)
			require.Equal(t, tc.attempts, attempts)
		})
	}
}

func TestCandyMonitorMembershipVersionLocks(t *testing.T) {
	ctx, db := t.Context(), candyGuardDatabase(t)
	_, err := db.ExecContext(ctx, "UPDATE candy_monitor_membership_versions SET generation=0")
	require.NoError(t, err)
	tx, other := candyGuardTestTx(t, db), candyGuardTestTx(t, db)
	_, err = lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	const share = "SELECT 1 FROM candy_monitor_membership_versions WHERE kind=$1 AND object_id=$2 FOR SHARE NOWAIT"
	requireCandyMembershipRejection(t, other, "55P03", share, "account", 10)
	requireCandyMembershipRejection(t, other, "55P03", share, "group", 20)
	require.NoError(t, tx.Rollback())

	_, err = other.ExecContext(ctx, share, "group", 20)
	require.NoError(t, err)
	tx = candyGuardTestTx(t, db)
	_, err = lockCandyMembership(ctx, tx, 10, 0)
	require.NoError(t, err, "account-only checks do not lock group versions")
	_, err = lockCandyMembership(ctx, tx, 10, 20)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.NoError(t, tx.Rollback())

	// Suppress initialization to keep the account absent across the reread.
	// The busy group must never be touched before the account is locked.
	tx = candyGuardTestTx(t, db)
	_, err = tx.ExecContext(ctx, `
		DELETE FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=10;
		CREATE FUNCTION skip_init() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER skip_init BEFORE INSERT ON candy_monitor_membership_versions
			FOR EACH ROW EXECUTE FUNCTION skip_init()`)
	require.NoError(t, err)
	_, err = lockCandyMembership(ctx, tx, 10, 20)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestCandyMonitorMembershipVersionInsertContention(t *testing.T) {
	ctx, db := t.Context(), candyGuardDatabase(t)
	_, err := db.ExecContext(ctx, "DELETE FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=10")
	require.NoError(t, err)
	writer := candyGuardTestTx(t, db)
	_, err = writer.ExecContext(ctx, "INSERT INTO candy_monitor_membership_versions(kind,object_id) VALUES ('account',10)")
	require.NoError(t, err)
	tx := candyGuardTestTx(t, db)
	_, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='0'")
	require.NoError(t, err)
	bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	_, err = lockCandyMembership(bounded, tx, 10, 20)
	require.ErrorIs(t, err, candy.ErrConflict, "an uncommitted unique key must hit the insert lock timeout")
}
