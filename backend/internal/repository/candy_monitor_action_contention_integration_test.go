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
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func candyActionContentionDatabase(t *testing.T) (*sql.DB, service.CandyMonitorGuardStore) {
	t.Helper()
	db := candyGuardDatabase(t)
	db.SetMaxOpenConns(2)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `
        ALTER TABLE accounts ADD PRIMARY KEY(id);
        ALTER TABLE groups ADD PRIMARY KEY(id);
        ALTER TABLE account_groups ADD FOREIGN KEY(account_id) REFERENCES accounts(id) ON DELETE CASCADE;
        ALTER TABLE account_groups ADD FOREIGN KEY(group_id) REFERENCES groups(id) ON DELETE CASCADE;
        CREATE TABLE usage_logs (LIKE public.usage_logs INCLUDING DEFAULTS);
        CREATE TABLE api_keys (LIKE public.api_keys INCLUDING DEFAULTS);
        CREATE TABLE ops_system_metrics (LIKE public.ops_system_metrics);
        CREATE TABLE channel_groups (LIKE public.channel_groups INCLUDING DEFAULTS);
        CREATE TABLE composite_model_routes (LIKE public.composite_model_routes INCLUDING DEFAULTS);
        CREATE TABLE ops_error_logs (LIKE public.ops_error_logs);
        CREATE TABLE settings (LIKE public.settings);
        CREATE TABLE ops_job_heartbeats (LIKE public.ops_job_heartbeats);
        INSERT INTO accounts(id,name,platform,type) VALUES(12,'C','openai','apikey');
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (12,20,1)`)
	require.NoError(t, err)
	script, err := migrations.FS.ReadFile("259_candy_monitor_dependency_locks.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.ExecContext(ctx, string(script))
		require.NoError(t, err)
	}
	store := NewCandyMonitorGuardStore(db)
	require.NoError(t, store.RegisterGuard(ctx, service.CandyGuardInstance{
		ID: service.RequestIDPrefix(), GroupIDs: []int64{20, 21}, Replicas: 1, Attested: true,
	}))
	return db, store
}

func candyContentionCheck(t *testing.T, tx *sql.Tx) service.CandyMonitorCheck {
	t.Helper()
	f := candyActionFixture{t: t, tx: tx, initial: candyMembership{AccountID: 10, GroupID: 20, GroupIDs: []int64{20, 21}}, ids: []int64{10, 11, 12}}
	return f.check()
}

func TestCandyMonitorActionContentionAdmission(t *testing.T) {
	ctx := t.Context()
	db, store := candyActionContentionDatabase(t)
	admit := func(group, account int64) {
		t.Helper()
		bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()
		require.NoError(t, store.AdmitGuardedAccount(bounded, group, account), "group %d, account %d", group, account)
	}
	tx := candyGuardTestTx(t, db)
	initial, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	require.NoError(t, lockCandyActionCapacity(ctx, tx, candyContentionCheck(t, tx), 10, 20, "gpt-5.4", true))
	armed, err := guardCandyMembership(ctx, tx, initial, 1)
	require.NoError(t, err)
	// Keep every preflight lock until each real gateway transaction finishes.
	admit(20, 10)
	admit(21, 10)
	admit(20, 11)
	admit(20, 12)

	other := candyGuardTestTx(t, db)
	_, err = other.ExecContext(ctx, "SET LOCAL lock_timeout='50ms'")
	require.NoError(t, err)
	for _, stmt := range []string{
		"UPDATE accounts SET priority=priority+1 WHERE id=11",
		"UPDATE groups SET status='disabled' WHERE id=21",
		"UPDATE account_groups SET priority=priority+1 WHERE account_id=12 AND group_id=20",
		"SELECT 1 FROM candy_monitor_membership_versions WHERE kind='group' AND object_id=21 FOR SHARE NOWAIT",
		"SELECT 1 FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=12 FOR SHARE NOWAIT",
	} {
		requireCandyMembershipRejection(t, other, "55P03", stmt)
	}
	require.NoError(t, other.Rollback())

	removed, err := changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	admit(21, 10)
	admit(20, 11)
	admit(20, 12)
	other = candyGuardTestTx(t, db)
	requireCandyMembershipRejection(t, other, "55P03", "SELECT 1 FROM account_groups WHERE account_id=10 AND group_id=20 FOR SHARE NOWAIT")
	require.NoError(t, other.Rollback())
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, store.AdmitGuardedAccount(ctx, 20, 10), sql.ErrNoRows)

	tx = candyGuardTestTx(t, db)
	_, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='350ms'")
	require.NoError(t, err)
	restored, err := changeCandyMembership(ctx, tx, removed, 1, true)
	require.NoError(t, err)
	require.Equal(t, initial.Priority, restored.Priority)
	require.Equal(t, initial.CreatedAt, restored.CreatedAt)
	var budget string
	require.NoError(t, tx.QueryRowContext(ctx, "SHOW lock_timeout").Scan(&budget))
	require.Equal(t, "350ms", budget)
	admit(21, 10)
	admit(20, 11)
	require.NoError(t, tx.Commit())
	admit(20, 10)
}

func TestCandyMonitorActionContentionConcurrentWriter(t *testing.T) {
	ctx := t.Context()
	db, _ := candyActionContentionDatabase(t)
	for _, stmt := range []string{
		"UPDATE accounts SET priority=priority+1 WHERE id=10",
		"UPDATE groups SET status='disabled' WHERE id=20",
		"UPDATE account_groups SET priority=priority+1 WHERE account_id=10 AND group_id=20",
	} {
		writer := candyGuardTestTx(t, db)
		_, err := writer.ExecContext(ctx, stmt)
		require.NoError(t, err)
		tx := candyGuardTestTx(t, db)
		check := candyContentionCheck(t, tx)
		bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		err = lockCandyActionCapacity(bounded, tx, check, 10, 20, "gpt-5.4", true)
		require.ErrorIs(t, err, candy.ErrConflict, stmt)
		require.NoError(t, tx.Rollback())
		tx = candyGuardTestTx(t, db)
		_, err = lockCandyMembership(bounded, tx, 10, 20)
		cancel()
		require.ErrorIs(t, err, candy.ErrConflict, stmt)
		require.NoError(t, tx.Rollback())
		require.NoError(t, writer.Rollback())
	}
	// An earlier admission protects only A/G. Preflight still succeeds,
	// but the exact delete must yield instead of waiting for a lock upgrade.
	reader := candyGuardTestTx(t, db)
	_, err := reader.ExecContext(ctx, "SELECT 1 FROM account_groups WHERE account_id=10 AND group_id=20 FOR SHARE")
	require.NoError(t, err)
	tx := candyGuardTestTx(t, db)
	initial, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, initial, 1)
	require.NoError(t, err)
	bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	_, err = changeCandyMembership(bounded, tx, armed, 1, false)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.NoError(t, tx.Rollback())
	require.NoError(t, reader.Rollback())
}

func TestCandyMonitorActionContentionRestoration(t *testing.T) {
	ctx := t.Context()
	db, store := candyActionContentionDatabase(t)
	tx := candyGuardTestTx(t, db)
	before, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, before, 1)
	require.NoError(t, err)
	removed, err := changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx = candyGuardTestTx(t, db)
	_, err = lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	writer := candyGuardTestTx(t, db)
	var pid int
	require.NoError(t, writer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	done := make(chan error, 1)
	writerCtx, cancelWriter := context.WithTimeout(ctx, 3*time.Second)
	defer cancelWriter()
	go func() {
		// This INSERT owns the missing key, but its membership trigger
		// cannot complete until the first connection releases the versions.
		_, err := writer.ExecContext(writerCtx, "INSERT INTO account_groups(account_id,group_id) VALUES(10,20)")
		done <- err
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", pid).Scan(&waiting)
		return err == nil && waiting
	}, time.Second, 10*time.Millisecond)
	bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	_, err = changeCandyMembership(bounded, tx, removed, 1, true)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.NoError(t, tx.Rollback())
	var pg *pq.Error
	require.ErrorAs(t, <-done, &pg)
	require.Equal(t, "CM001", string(pg.Code))
	require.NoError(t, writer.Rollback())
	require.ErrorIs(t, store.AdmitGuardedAccount(ctx, 20, 10), sql.ErrNoRows)
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
}

func TestCandyMonitorActionContentionDependencies(t *testing.T) {
	ctx := t.Context()
	db, _ := candyActionContentionDatabase(t)
	_, err := db.ExecContext(ctx, `
        ALTER TABLE groups ADD FOREIGN KEY(fallback_group_id) REFERENCES groups(id);
        ALTER TABLE groups ADD FOREIGN KEY(fallback_group_id_on_invalid_request) REFERENCES groups(id);
        ALTER TABLE accounts ADD FOREIGN KEY(parent_account_id) REFERENCES accounts(id);
        ALTER TABLE api_keys ADD FOREIGN KEY(group_id) REFERENCES groups(id);
        ALTER TABLE channel_groups ADD FOREIGN KEY(group_id) REFERENCES groups(id);
        ALTER TABLE composite_model_routes ADD FOREIGN KEY(group_id) REFERENCES groups(id);
        ALTER TABLE usage_logs ADD FOREIGN KEY(group_id) REFERENCES groups(id);
        ALTER TABLE usage_logs ADD FOREIGN KEY(account_id) REFERENCES accounts(id);
        INSERT INTO groups(id,name,platform) VALUES(22,'other','openai');
        INSERT INTO accounts(id,name,platform,type) VALUES(13,'other','openai','apikey');
        INSERT INTO api_keys(id,user_id,key,name,group_id,deleted_at)
          VALUES(1,1,'other','other',22,NULL),(2,1,'old','old',21,now());
        INSERT INTO composite_model_routes(id,group_id,public_model,target_platform,enabled)
          VALUES(3,20,'model','openai',false)`)
	require.NoError(t, err)

	lock := func(tx *sql.Tx) error {
		t.Helper()
		check := candyContentionCheck(t, tx)
		bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()
		return lockCandyActionCapacity(bounded, tx, check, 10, 20, "gpt-5.4", true)
	}
	dependencies := []string{
		"INSERT INTO api_keys(id,user_id,key,name,group_id) VALUES(4,1,'test','test',20)",
		"UPDATE api_keys SET group_id=21 WHERE id=1",
		"UPDATE api_keys SET deleted_at=NULL WHERE id=2",
		"INSERT INTO channel_groups(id,channel_id,group_id) VALUES(4,1,20)",
		"INSERT INTO composite_model_routes(id,group_id,public_model,target_platform) VALUES(4,21,'test','openai')",
		"UPDATE composite_model_routes SET enabled=true WHERE id=3",
		"UPDATE groups SET fallback_group_id=20 WHERE id=22",
		"UPDATE groups SET fallback_group_id_on_invalid_request=21 WHERE id=22",
		"UPDATE accounts SET parent_account_id=10,quota_dimension='spark' WHERE id=13",
		"INSERT INTO accounts(id,name,platform,type,parent_account_id,quota_dimension) VALUES(14,'child','openai','apikey',11,'spark')",
	}
	for _, stmt := range dependencies {
		// The pending dependency is invisible to the snapshot. Its shared
		// advisory lock must still veto an otherwise eligible disposition.
		writer := candyGuardTestTx(t, db)
		_, err = writer.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
		tx := candyGuardTestTx(t, db)
		require.ErrorIs(t, lock(tx), candy.ErrConflict, stmt)
		require.NoError(t, tx.Rollback())
		require.NoError(t, writer.Rollback())
	}

	tx := candyGuardTestTx(t, db)
	require.NoError(t, lock(tx))
	for _, stmt := range dependencies {
		writer := candyGuardTestTx(t, db)
		bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		_, err = writer.ExecContext(bounded, stmt)
		cancel()
		var pg *pq.Error
		require.ErrorAs(t, err, &pg, stmt)
		require.Equal(t, "55P03", string(pg.Code), stmt)
		require.Equal(t, "capacity decision in progress", pg.Message, stmt)
		require.NoError(t, writer.Rollback())
	}
	// Inbound references to unrelated rows and live usage with foreign keys
	// must remain writable while capacity evidence is being rechecked.
	writer := candyGuardTestTx(t, db)
	_, err = writer.ExecContext(ctx, `SET LOCAL lock_timeout='100ms';
        INSERT INTO channel_groups(id,channel_id,group_id) VALUES(4,1,22);
        INSERT INTO accounts(id,name,platform,type,parent_account_id,quota_dimension)
          VALUES(14,'child','openai','apikey',13,'spark');
        INSERT INTO usage_logs(id,user_id,api_key_id,account_id,group_id,model)
          VALUES(1,1,1,11,20,'test')`)
	require.NoError(t, err)
	require.NoError(t, writer.Rollback())

	// Simulate the decision also covering a live key's group. Only editing
	// the binding should use the advisory lock, never normal quota updates.
	var locked bool
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(candy_monitor_dependency_key('group',22))").Scan(&locked))
	require.True(t, locked)
	writer = candyGuardTestTx(t, db)
	_, err = writer.ExecContext(ctx, `SET LOCAL lock_timeout='100ms';
        UPDATE api_keys SET last_used_at=now(),quota_used=quota_used+1,usage_5h=usage_5h+1 WHERE id=1`)
	require.NoError(t, err)
	require.NoError(t, writer.Rollback())
	require.NoError(t, tx.Rollback())
}
