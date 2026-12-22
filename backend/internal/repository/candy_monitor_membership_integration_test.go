//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Create real, committed pre-edit rows. Mutations in each test are isolated
// in rollback-only transactions, including the guards and all outbox events.
func candyMembershipFixture(t *testing.T) (tx *sql.Tx, initial candyMembership, keep, other int64) {
	t.Helper()
	client := testEntClient(t)
	account := func() int64 {
		a := mustCreateAccount(t, client, &service.Account{Name: uuid.NewString(), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
		t.Cleanup(func() {
			_, err := integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id=$1", a.ID)
			require.NoError(t, err)
		})
		return a.ID
	}
	group := func() int64 {
		g := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
		t.Cleanup(func() {
			_, err := integrationDB.ExecContext(context.Background(), "DELETE FROM groups WHERE id=$1", g.ID)
			require.NoError(t, err)
		})
		return g.ID
	}
	a, b, g, h := account(), account(), group(), group()
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO account_groups(account_id,group_id,priority,created_at) VALUES
        ($1,$3,17,'2024-05-06 12:34:56.456789+00'),
        ($1,$4,82,'2024-05-07 12:34:56.123456+00'),
        ($2,$3,44,'2024-05-08 12:34:56.123456+00')`, a, b, g, h)
	require.NoError(t, err)
	tx = testTx(t)
	initial, err = lockCandyMembership(t.Context(), tx, a, g)
	require.NoError(t, err)
	require.True(t, initial.Bound)
	require.Equal(t, 17, initial.Priority)
	require.Equal(t, 456789000, initial.CreatedAt.Nanosecond())
	require.Equal(t, []int64{g, h}, initial.GroupIDs)
	return tx, initial, h, b
}

func requireCandyMembershipRejection(t *testing.T, tx *sql.Tx, code string, statement string, args ...any) {
	t.Helper()
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, "SAVEPOINT protected_edit")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, statement, args...)
	var pg *pq.Error
	require.ErrorAs(t, err, &pg)
	require.Equal(t, code, string(pg.Code))
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT protected_edit")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT protected_edit")
	require.NoError(t, err)
}

func TestCandyMonitorMembershipExactChange(t *testing.T) {
	ctx := t.Context()
	tx, initial, h, b := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	observed, err := lockCandyMembership(ctx, tx, a, 0)
	require.NoError(t, err)
	require.False(t, observed.Bound)
	require.Equal(t, initial.GroupIDs, observed.GroupIDs)
	require.Equal(t, initial.AccountGeneration, observed.AccountGeneration)
	armed, err := guardCandyMembership(ctx, tx, initial, 91)
	require.NoError(t, err)
	require.Equal(t, initial.AccountGeneration+1, armed.AccountGeneration)
	require.Equal(t, initial.GroupGeneration+1, armed.GroupGeneration)
	for _, pair := range [][2]int64{{a, g}, {a, h}, {b, g}} {
		competing, err := lockCandyMembership(ctx, tx, pair[0], pair[1])
		require.NoError(t, err)
		_, err = guardCandyMembership(ctx, tx, competing, 92)
		require.ErrorIs(t, err, candy.ErrConflict)
	}
	_, err = releaseCandyMembership(ctx, tx, armed, 92)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = changeCandyMembership(ctx, tx, armed, 92, false)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = changeCandyMembership(ctx, tx, initial, 91, false)
	require.ErrorIs(t, err, candy.ErrConflict)
	changed := armed
	changed.Priority++
	_, err = changeCandyMembership(ctx, tx, changed, 91, false)
	require.ErrorIs(t, err, candy.ErrConflict)

	removed, err := changeCandyMembership(ctx, tx, armed, 91, false)
	require.NoError(t, err)
	require.False(t, removed.Bound)
	require.Equal(t, []int64{h}, removed.GroupIDs)
	require.Equal(t, initial.Priority, removed.Priority)
	require.Equal(t, initial.CreatedAt, removed.CreatedAt)
	require.Equal(t, armed.AccountGeneration+1, removed.AccountGeneration)
	require.Equal(t, armed.GroupGeneration+1, removed.GroupGeneration)
	_, err = changeCandyMembership(ctx, tx, armed, 91, false)
	require.ErrorIs(t, err, candy.ErrConflict, "a decision cannot be replayed")

	requireCandyMembershipRejection(t, tx, "CM001", "DELETE FROM account_groups WHERE group_id=$1", g)
	requireCandyMembershipRejection(t, tx, "CM001", "UPDATE account_groups SET priority=1 WHERE group_id=$1 AND account_id=$2", h, a)
	requireCandyMembershipRejection(t, tx, "CM001", "INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)", a, g)
	requireCandyMembershipRejection(t, tx, "CM001", "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", a)
	requireCandyMembershipRejection(t, tx, "CM001", "DELETE FROM groups WHERE id=$1", g)
	requireCandyMembershipRejection(t, tx, "CM001", "SELECT candy_monitor_prepare_membership_edit('account',$1,$2)", a, removed.AccountGeneration)
	requireCandyMembershipRejection(t, tx, "CM001", "SELECT candy_monitor_prepare_membership_edit('group',$1,$2)", g, removed.GroupGeneration)

	missing, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.False(t, missing.Bound)
	missing.Priority, missing.CreatedAt = removed.Priority, removed.CreatedAt.Add(time.Microsecond)
	_, err = changeCandyMembership(ctx, tx, missing, 91, true)
	require.ErrorIs(t, err, candy.ErrConflict)
	missing.CreatedAt = removed.CreatedAt
	restored, err := changeCandyMembership(ctx, tx, missing, 91, true)
	require.NoError(t, err)
	require.True(t, restored.Bound)
	require.Equal(t, initial.GroupIDs, restored.GroupIDs)
	require.Equal(t, initial.Priority, restored.Priority)
	require.Equal(t, initial.CreatedAt, restored.CreatedAt)
	_, err = changeCandyMembership(ctx, tx, restored, 91, false)
	require.ErrorIs(t, err, candy.ErrConflict, "a restored guard has spent its removal permission")
	closed, err := releaseCandyMembership(ctx, tx, restored, 91)
	require.NoError(t, err)
	after, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.Equal(t, closed, after)
	require.Equal(t, initial.AccountGeneration+4, after.AccountGeneration)
	require.Equal(t, initial.GroupGeneration+4, after.GroupGeneration)
	keep, err := lockCandyMembership(ctx, tx, a, h)
	require.NoError(t, err)
	require.Equal(t, 82, keep.Priority)
	require.True(t, keep.CreatedAt.Equal(time.Date(2024, 5, 7, 12, 34, 56, 123456000, time.UTC)))

	var total, withBoth int
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (
         WHERE payload->'group_ids' @> to_jsonb(ARRAY[$3::bigint,$4::bigint])
           AND jsonb_array_length(payload->'group_ids')=2)
        FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`,
		a, service.SchedulerOutboxEventAccountGroupsChanged, g, h).Scan(&total, &withBoth)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Equal(t, total, withBoth)
}

func TestCandyMonitorMembershipTakeover(t *testing.T) {
	ctx := t.Context()
	tx, initial, h, _ := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	armed, err := guardCandyMembership(ctx, tx, initial, 1)
	require.NoError(t, err)
	removed, err := changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	taken, err := releaseCandyMembership(ctx, tx, removed, 1)
	require.NoError(t, err)
	require.False(t, taken.Bound, "takeover does not restore")
	const prepareAccount = "SELECT candy_monitor_prepare_membership_edit('account',$1,$2)"
	const prepareGroup = "SELECT candy_monitor_prepare_membership_edit('group',$1,$2)"
	requireCandyMembershipRejection(t, tx, "CM002", prepareAccount, a, nil)
	requireCandyMembershipRejection(t, tx, "CM002", prepareAccount, a, initial.AccountGeneration)
	requireCandyMembershipRejection(t, tx, "CM002", prepareGroup, g, removed.GroupGeneration)
	requireCandyMembershipRejection(t, tx, "CM003", prepareGroup, -1, nil)
	requireCandyMembershipRejection(t, tx, "CM002", "INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)", a, g)
	requireCandyMembershipRejection(t, tx, "CM002", "UPDATE groups SET deleted_at=NOW() WHERE id=$1", g)

	_, err = tx.ExecContext(ctx, prepareAccount, a, taken.AccountGeneration)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)", a, g)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", a, g)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE account_groups SET priority=priority+1 WHERE account_id=$1 AND group_id=$2", a, h)
	require.NoError(t, err)
	now, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.False(t, now.Bound)
	require.Equal(t, taken.AccountGeneration+4, now.AccountGeneration)
	require.Equal(t, taken.GroupGeneration+2, now.GroupGeneration)
	_, err = changeCandyMembership(ctx, tx, removed, 1, true)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = tx.ExecContext(ctx, prepareGroup, g, now.GroupGeneration)
	require.NoError(t, err)
	result, err := tx.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", a, g)
	require.NoError(t, err)
	n, err := result.RowsAffected()
	require.NoError(t, err)
	require.Zero(t, n)
	after, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.Equal(t, now.GroupGeneration+1, after.GroupGeneration, "zero matched rows must still record edit intent")
	require.Equal(t, now.AccountGeneration, after.AccountGeneration)
}

func TestCandyMonitorMembershipConfigurationDrift(t *testing.T) {
	ctx := t.Context()
	tx, initial, _, _ := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	armed, err := guardCandyMembership(ctx, tx, initial, 1)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE accounts SET last_used_at=NOW(),updated_at=NOW(),notes='annotation',
        extra=extra || '{"quota_used":1,"codex_5h_used_percent":12,"codex_usage_updated_at":"2024-01-01"}'::jsonb WHERE id=$1`, a)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE groups SET description='annotation',updated_at=NOW() WHERE id=$1", g)
	require.NoError(t, err)
	clean, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.Equal(t, armed, clean)
	removed, err := changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	for _, query := range []string{
		"UPDATE accounts SET schedulable=false WHERE id=$1",
		"UPDATE accounts SET schedulable=true WHERE id=$1",
		`UPDATE accounts SET extra=extra || '{"openai_passthrough":true}'::jsonb WHERE id=$1`,
		`UPDATE accounts SET credentials=credentials || '{"model_mapping":{"a":"b"}}'::jsonb WHERE id=$1`,
	} {
		_, err = tx.ExecContext(ctx, query, a)
		require.NoError(t, err)
	}
	_, err = tx.ExecContext(ctx, "UPDATE groups SET model_routing_enabled=NOT model_routing_enabled WHERE id=$1", g)
	require.NoError(t, err)
	changed, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	require.Equal(t, removed.AccountGeneration+4, changed.AccountGeneration)
	require.Equal(t, removed.GroupGeneration+1, changed.GroupGeneration)
	changed.Priority, changed.CreatedAt = removed.Priority, removed.CreatedAt
	_, err = changeCandyMembership(ctx, tx, removed, 1, true)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = changeCandyMembership(ctx, tx, changed, 1, true)
	require.ErrorIs(t, err, candy.ErrConflict, "a new preview cannot revive an old disposition")
	_, err = releaseCandyMembership(ctx, tx, changed, 1)
	require.NoError(t, err, "takeover is still possible")
}

func TestCandyMonitorMembershipRollbackAndContention(t *testing.T) {
	ctx := t.Context()
	tx, initial, h, b := candyMembershipFixture(t)
	armed, err := guardCandyMembership(ctx, tx, initial, 23)
	require.NoError(t, err)
	competitor := testTx(t)
	_, err = lockCandyMembership(ctx, competitor, initial.AccountID, h)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = lockCandyMembership(ctx, competitor, b, initial.GroupID)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.NoError(t, competitor.Rollback())
	_, err = tx.ExecContext(ctx, `SAVEPOINT action;
        CREATE TEMP TABLE scheduler_outbox (event_type text CHECK (false),account_id bigint,group_id bigint,payload jsonb) ON COMMIT DROP`)
	require.NoError(t, err)
	_, err = changeCandyMembership(ctx, tx, armed, 23, false)
	var pg *pq.Error
	require.ErrorAs(t, err, &pg)
	require.Equal(t, "23514", string(pg.Code))
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT action")
	require.NoError(t, err)
	after, err := lockCandyMembership(ctx, tx, initial.AccountID, initial.GroupID)
	require.NoError(t, err)
	require.Equal(t, armed, after)
	_, err = tx.ExecContext(ctx, "UPDATE groups SET status='disabled' WHERE id=$1", h)
	require.NoError(t, err)
	_, err = changeCandyMembership(ctx, tx, armed, 23, false)
	require.ErrorIs(t, err, candy.ErrConflict, "disabled retained group is not a viable binding")
}

func TestCandyMonitorMembershipMigration(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	_, err := tx.ExecContext(ctx, `CREATE SCHEMA candy_membership_upgrade;
        SET LOCAL search_path TO candy_membership_upgrade;
        CREATE TABLE accounts (LIKE public.accounts INCLUDING DEFAULTS);
        CREATE TABLE groups (LIKE public.groups INCLUDING DEFAULTS);
        CREATE TABLE account_groups (LIKE public.account_groups INCLUDING ALL);
        INSERT INTO accounts(id,name,platform,type) VALUES(10,'legacy','openai','apikey'),(11,'replacement','openai','apikey');
        INSERT INTO groups(id,name,platform) VALUES(20,'old','openai'),(21,'new','openai');
        INSERT INTO account_groups(account_id,group_id,priority) VALUES(10,20,61)`)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("256_candy_monitor_memberships.sql")
	require.NoError(t, err)
	for pass := range 2 {
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
		before, err := lockCandyMembership(ctx, tx, 10, 20)
		require.NoError(t, err)
		require.EqualValues(t, pass*2, before.AccountGeneration)
		require.EqualValues(t, pass*2, before.GroupGeneration)
		require.Equal(t, 61, before.Priority)
		_, err = tx.ExecContext(ctx, `UPDATE account_groups SET account_id=11,group_id=21 WHERE account_id=10 AND group_id=20`)
		require.NoError(t, err)
		moved, err := lockCandyMembership(ctx, tx, 11, 21)
		require.NoError(t, err)
		require.Equal(t, before.AccountGeneration+1, moved.AccountGeneration)
		require.Equal(t, before.GroupGeneration+1, moved.GroupGeneration)
		old, err := lockCandyMembership(ctx, tx, 10, 20)
		require.NoError(t, err)
		require.False(t, old.Bound)
		require.Equal(t, moved.AccountGeneration, old.AccountGeneration)
		require.Equal(t, moved.GroupGeneration, old.GroupGeneration)
		_, err = tx.ExecContext(ctx, "UPDATE account_groups SET account_id=10,group_id=20 WHERE account_id=11 AND group_id=21")
		require.NoError(t, err)
	}
}

func TestCandyMonitorMembershipOrdinaryEditScope(t *testing.T) {
	ctx := t.Context()
	tx, initial, h, b := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	// Legacy callers can still edit objects that have never been managed.
	_, err := tx.ExecContext(ctx, "SELECT candy_monitor_prepare_membership_edit('account',$1,NULL)", b)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", b, h)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, initial, 8)
	require.NoError(t, err)
	var newAccount, newGroup int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO accounts(name,platform,type) VALUES($1,'openai','apikey') RETURNING id", uuid.NewString()).Scan(&newAccount))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id", uuid.NewString()).Scan(&newGroup))
	const add = "INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)"
	const remove = "DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2"
	requireCandyMembershipRejection(t, tx, "CM001", add, newAccount, g)
	requireCandyMembershipRejection(t, tx, "CM001", add, a, newGroup)
	_, err = releaseCandyMembership(ctx, tx, armed, 8)
	require.NoError(t, err)
	// Only fresh inserts of a newly created endpoint qualify. Neither a
	// legacy edit nor the new endpoint may authorize a wholesale overwrite.
	_, err = tx.ExecContext(ctx, add, newAccount, g)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, add, a, newGroup)
	require.NoError(t, err)
	requireCandyMembershipRejection(t, tx, "CM002", remove, newAccount, g)
	requireCandyMembershipRejection(t, tx, "CM002", remove, b, g)
	requireCandyMembershipRejection(t, tx, "CM002", remove, a, h)
	fresh, err := lockCandyMembership(ctx, tx, b, h)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "SELECT candy_monitor_prepare_membership_edit('account',$1,$2)", b, fresh.AccountGeneration)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, remove, b, g)
	require.NoError(t, err)
	requireCandyMembershipRejection(t, tx, "CM002", remove, a, h)
	_, err = tx.ExecContext(ctx, "SELECT candy_monitor_prepare_membership_edit('group',$1,$2)", h, fresh.GroupGeneration)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, remove, a, h)
	require.NoError(t, err)
}
