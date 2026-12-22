//go:build integration

package repository

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Use committed transactions and independent connections, but isolate the
// fleet and queue from all other repositories sharing the integration DB.
func candyGuardDatabase(t *testing.T) *sql.DB {
	t.Helper()
	ctx := t.Context()
	schema := "candy_guard_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := integrationDB.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE")
		require.NoError(t, err)
	})
	u, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(ctx, `
        CREATE TABLE accounts (LIKE public.accounts INCLUDING DEFAULTS);
        CREATE TABLE groups (LIKE public.groups INCLUDING DEFAULTS);
        CREATE TABLE account_groups (LIKE public.account_groups INCLUDING ALL);
        CREATE TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL);
        CREATE TABLE candy_monitor_actions (LIKE public.candy_monitor_actions INCLUDING ALL);
        CREATE TABLE candy_monitor_events (LIKE public.candy_monitor_events INCLUDING ALL)`)
	require.NoError(t, err)
	for _, name := range []string{
		"256_candy_monitor_memberships.sql",
		"257_candy_monitor_guard.sql", "257_candy_monitor_guard.sql",
		"258_candy_monitor_guard_history.sql", "258_candy_monitor_guard_history.sql",
		"262_candy_continuous_guard.sql", "262_candy_continuous_guard.sql",
	} {
		script, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(script))
		require.NoError(t, err, name)
	}
	_, err = db.ExecContext(ctx, `
        INSERT INTO accounts(id,name,platform,type) VALUES(10,'A','openai','apikey'),(11,'B','openai','apikey');
        INSERT INTO groups(id,name,platform) VALUES(20,'G','openai'),(21,'H','openai');
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,20,14),(10,21,36),(11,20,48)`)
	require.NoError(t, err)
	return db
}

func candyGuardTestTx(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestCandyMonitorGuardFleetAndFinalAdmission(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{20, 21}, Replicas: 2, Attested: true}
	peer := local
	peer.ID = "peer"
	ready := func(want bool) {
		t.Helper()
		ok, err := store.GuardReady(ctx, 20)
		require.NoError(t, err)
		require.Equal(t, want, ok)
		tx := candyGuardTestTx(t, db)
		if want {
			require.NoError(t, RequireCandyMonitorGuardTx(ctx, tx, 20))
		} else {
			require.ErrorIs(t, RequireCandyMonitorGuardTx(ctx, tx, 20), candy.ErrConflict)
		}
		require.NoError(t, tx.Rollback())
	}
	ready(false)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.NoError(t, store.RegisterGuard(ctx, local))
	ready(false)
	require.NoError(t, store.RegisterGuard(ctx, peer))
	ready(true)
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 10))
	ok, err := store.GuardReady(ctx, 22)
	require.NoError(t, err)
	require.False(t, ok)
	for _, update := range []string{
		"protocol='older'", "protocol='candy-admission-v2'", "protocol='candy-admission-v3'",
		"protocol='candy-admission-v4'", "protocol='candy-admission-v5'", "protocol='candy-admission-v6'", "protocol='candy-admission-v7'",
		"protocol='candy-admission-v8'",
		"attested=FALSE", "replicas=1", "group_ids=ARRAY[21]::bigint[]",
		"expires_at=clock_timestamp()-interval '1 minute'",
	} {
		_, err = db.ExecContext(ctx, "UPDATE candy_monitor_guard_instances SET "+update+" WHERE instance_id='peer'")
		require.NoError(t, err)
		ready(false)
		require.NoError(t, store.RemoveGuard(ctx, peer.ID))
		require.NoError(t, store.RegisterGuard(ctx, peer))
		ready(true)
	}
	tx := candyGuardTestTx(t, db)
	_, err = tx.ExecContext(ctx, "SELECT 1 FROM account_groups WHERE account_id=10 AND group_id=20 FOR UPDATE")
	require.NoError(t, err)
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	require.Error(t, store.AdmitGuardedAccount(short, 20, 10), "cannot admit based on an unlocked old membership")
	require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
	require.NoError(t, tx.Rollback())
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra='{"quota_limit":1,"quota_used":2}' WHERE id=10`)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra='{}',rate_limit_reset_at=clock_timestamp()+interval '1 hour' WHERE id=10`)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET rate_limit_reset_at=NULL WHERE id=10; UPDATE groups SET require_privacy_set=true WHERE id=20`)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
	_, err = db.ExecContext(ctx, `UPDATE groups SET require_privacy_set=false WHERE id=20`)
	require.NoError(t, err)
	tx = candyGuardTestTx(t, db)
	before, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, before, 1)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 10))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET priority=priority+1 WHERE id=10`)
	require.NoError(t, err)
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 10), "priority edits do not remove the binding")
	tx = candyGuardTestTx(t, db)
	_, err = changeCandyMembership(ctx, tx, armed, 1, false)
	require.ErrorIs(t, err, candy.ErrConflict, "the stale automatic removal must still fail")
	require.NoError(t, tx.Rollback())
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 11))
	_, err = db.ExecContext(ctx, `UPDATE candy_monitor_guard_instances SET expires_at=clock_timestamp()-interval '1 minute' WHERE instance_id=$1`, local.ID)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 21, 10))
	require.ErrorIs(t, store.RegisterGuard(ctx, service.CandyGuardInstance{ID: "unprotected", GroupIDs: []int64{}}), candy.ErrConflict)
}

func TestCandyMonitorGuardSyncAcrossReplicas(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	me := service.RequestIDPrefix()
	for _, id := range []string{me, "peer"} {
		require.NoError(t, store.RegisterGuard(ctx, service.CandyGuardInstance{ID: id, GroupIDs: []int64{20, 21}, Replicas: 2, Attested: true}))
	}
	tx := candyGuardTestTx(t, db)
	require.NoError(t, RequireCandyMonitorGuardTx(ctx, tx, 20))
	before, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, before, 1)
	require.NoError(t, err)
	removed, err := changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	var actionID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_actions
        (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,
         original_priority,original_created_at,evidence_run_ids,retained_group_ids)
        VALUES(1,'fixture',1,10,20,$1,$2,'removed',14,$3,'{1,2,3}','{21}') RETURNING id`,
		removed.AccountGeneration, removed.GroupGeneration, removed.CreatedAt).Scan(&actionID)
	require.NoError(t, err)
	require.NoError(t, EnqueueCandyMonitorGuardSync(ctx, tx, actionID))
	require.NoError(t, tx.Commit())
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 11))
	status := func(want string) {
		t.Helper()
		var got string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT sync FROM candy_monitor_actions WHERE id=$1", actionID).Scan(&got))
		require.Equal(t, want, got)
		ready, err := store.GuardReady(ctx, 20)
		require.NoError(t, err)
		require.Equal(t, want == "synced", ready)
	}
	claim := func(id string) *service.CandyGuardSync {
		t.Helper()
		job, err := store.ClaimGuardSync(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, job)
		require.Equal(t, actionID, job.ActionID)
		require.Equal(t, []int64{20, 21}, job.Affected)
		return job
	}
	status("pending")
	first := claim(me)
	next, err := store.ClaimGuardSync(ctx, "peer")
	require.NoError(t, err)
	require.Nil(t, next)
	tx = candyGuardTestTx(t, db)
	require.ErrorIs(t, RetryCandyMonitorGuardSyncTx(ctx, tx, actionID), candy.ErrConflict)
	require.NoError(t, tx.Rollback())
	require.NoError(t, store.FinishGuardSync(ctx, me, *first, true))
	status("snapshot")
	next, err = store.ClaimGuardSync(ctx, me)
	require.NoError(t, err)
	require.Nil(t, next, "allow the unconfirmed replica to run")
	peer := claim("peer")
	require.Equal(t, first.Revision, peer.Revision)
	require.NoError(t, store.FinishGuardSync(ctx, "peer", *peer, true))
	status("synced")

	tx = candyGuardTestTx(t, db)
	require.NoError(t, RequireCandyMonitorGuardTx(ctx, tx, 20))
	restored, err := changeCandyMembership(ctx, tx, removed, 1, true)
	require.NoError(t, err)
	_, err = releaseCandyMembership(ctx, tx, restored, 1)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET state='restored',version=version+1 WHERE id=$1`, actionID)
	require.NoError(t, err)
	require.NoError(t, EnqueueCandyMonitorGuardSync(ctx, tx, actionID))
	require.NoError(t, tx.Commit())
	status("pending")
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 10))
	restore := claim(me)
	require.Greater(t, restore.Revision, first.Revision)
	require.ErrorIs(t, store.FinishGuardSync(ctx, me, *first, true), candy.ErrConflict)
	require.NoError(t, store.FinishGuardSync(ctx, me, *restore, true))
	status("snapshot")
	stale := claim("peer")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET priority=priority+1 WHERE id=10`)
	require.NoError(t, err)
	require.NoError(t, store.FinishGuardSync(ctx, "peer", *stale, true))
	status("pending")
	retry := claim("peer")
	require.Greater(t, retry.Revision, stale.Revision)
	require.NoError(t, store.FinishGuardSync(ctx, "peer", *retry, false))
	_, err = db.ExecContext(ctx, `UPDATE candy_monitor_guard_sync SET started_at=clock_timestamp()-interval '1 minute',
        due_at=clock_timestamp()+interval '1 minute' WHERE action_id=$1`, actionID)
	require.NoError(t, err)
	next, err = store.ClaimGuardSync(ctx, me)
	require.NoError(t, err)
	require.Nil(t, next)
	status("timeout")
	tx = candyGuardTestTx(t, db)
	require.NoError(t, RetryCandyMonitorGuardSyncTx(ctx, tx, actionID))
	require.NoError(t, tx.Commit())
	status("pending")
	lost := claim(me)
	_, err = db.ExecContext(ctx, `UPDATE candy_monitor_guard_sync SET lease_until=clock_timestamp()-interval '1 minute' WHERE action_id=$1`, actionID)
	require.NoError(t, err)
	resumed := claim(me)
	require.ErrorIs(t, store.FinishGuardSync(ctx, me, *lost, true), candy.ErrConflict)
	require.NoError(t, store.FinishGuardSync(ctx, me, *resumed, true))
	status("snapshot")
	require.NoError(t, store.FinishGuardSync(ctx, "peer", *claim("peer"), true))
	status("synced")
	var events int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_outbox").Scan(&events))
	require.Equal(t, 2, events, "retries must never repeat the removal or restoration")
}

func TestCandyMonitorGuardArmedCredentialRefresh(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{20, 21}, Replicas: 1, Attested: true}
	require.NoError(t, store.RegisterGuard(ctx, local))
	_, err := db.ExecContext(ctx, `UPDATE accounts SET type='oauth',credentials='{"expires_at":1}' WHERE id=10`)
	require.NoError(t, err)
	tx := candyGuardTestTx(t, db)
	before, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, before, 22)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials='{"expires_at":2}' WHERE id=10`)
	require.NoError(t, err)
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
	tx = candyGuardTestTx(t, db)
	latest, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	require.Greater(t, latest.AccountGeneration, armed.AccountGeneration)
	require.Equal(t, armed.GroupGeneration, latest.GroupGeneration)
	require.Equal(t, armed.Priority, latest.Priority)
	require.Equal(t, armed.CreatedAt, latest.CreatedAt)
	require.True(t, latest.Bound)
	for _, state := range []candyMembership{armed, latest} {
		_, err = changeCandyMembership(ctx, tx, state, 22, false)
		require.ErrorIs(t, err, candy.ErrConflict, "a re-read must not silently reauthorize a stale guard")
	}
	require.NoError(t, tx.Rollback())
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=10`)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.Error(t, store.AdmitGuardedAccount(ctx, 21, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 20, 11))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=10;UPDATE groups SET status='disabled' WHERE id=20`)
	require.NoError(t, err)
	require.Error(t, store.AdmitGuardedAccount(ctx, 20, 10))
	require.NoError(t, store.AdmitGuardedAccount(ctx, 21, 10))
}

func TestCandyMonitorGuardObservationFleet(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	check := func(want bool) {
		t.Helper()
		ok, err := store.FleetReady(ctx)
		require.NoError(t, err)
		require.Equal(t, want, ok)
		tx := candyGuardTestTx(t, db)
		if want {
			require.NoError(t, RequireCandyMonitorFleetTx(ctx, tx))
		} else {
			require.ErrorIs(t, RequireCandyMonitorFleetTx(ctx, tx), candy.ErrConflict)
		}
		require.ErrorIs(t, RequireCandyMonitorGuardTx(ctx, tx, 20), candy.ErrConflict)
		require.NoError(t, tx.Rollback())
	}
	check(false)
	for _, mode := range []string{"standard", "simple_shared", "simple_isolated"} {
		local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), RunMode: mode, GroupIDs: []int64{}, Replicas: 2, Attested: true}
		peer := local
		peer.ID = "peer"
		require.NoError(t, store.RegisterGuard(ctx, local))
		check(false)
		require.NoError(t, store.RegisterGuard(ctx, peer))
		check(true)
		for _, update := range []string{
			"protocol='candy-admission-v1'", "protocol='candy-admission-v2'", "protocol='candy-admission-v3'",
			"protocol='candy-admission-v4'", "protocol='candy-admission-v5'", "protocol='candy-admission-v6'", "protocol='candy-admission-v7'",
			"protocol='candy-admission-v8'",
			"attested=false", "replicas=0",
			"run_mode=CASE WHEN run_mode='simple_shared' THEN 'simple_isolated' ELSE 'simple_shared' END",
			"expires_at=clock_timestamp()-interval '1 minute'"} {
			_, err := db.ExecContext(ctx, "UPDATE candy_monitor_guard_instances SET "+update+" WHERE instance_id='peer'")
			require.NoError(t, err)
			check(false)
			require.NoError(t, store.RemoveGuard(ctx, peer.ID))
			require.NoError(t, store.RegisterGuard(ctx, peer))
			check(true)
		}
		require.NoError(t, store.RemoveGuard(ctx, peer.ID))
		require.NoError(t, store.RemoveGuard(ctx, local.ID))
	}
}

func TestCandyMonitorGuardExpiredReplicaCannotPassNewlyProtectedGroup(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	old := service.CandyGuardInstance{ID: "suspended", GroupIDs: []int64{}, Replicas: 1, Attested: true}
	require.NoError(t, store.RegisterGuard(ctx, old))
	_, err := db.ExecContext(ctx, `UPDATE candy_monitor_guard_instances SET expires_at=clock_timestamp()-interval '1 minute'`)
	require.NoError(t, err)
	replacement := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{20}, Replicas: 1, Attested: true}
	require.NoError(t, store.RegisterGuard(ctx, replacement))
	unknown := func(g int64, want bool) {
		t.Helper()
		ok, err := store.UnmanagedGuardAllowed(ctx, g)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	unknown(20, false)
	unknown(21, true)
	tx := candyGuardTestTx(t, db)
	require.NoError(t, RequireCandyMonitorGuardTx(ctx, tx, 20))
	current, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, current, 1)
	require.NoError(t, err)
	_, err = changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, store.RegisterGuard(ctx, old), candy.ErrConflict)
	unknown(20, false)
	unknown(21, true)
	require.NoError(t, store.RemoveGuard(ctx, replacement.ID))
	unknown(20, false)
	unknown(21, true)
}

func TestCandyMonitorGuardRealRedisProjectionInterleaving(t *testing.T) {
	exerciseCandyMonitorProjectionInterleaving(t, testRedis(t))
}

func TestCandyMonitorGuardRegistrationDependencyLocks(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	old := service.CandyGuardInstance{ID: "unmanaged", GroupIDs: []int64{}}
	require.NoError(t, store.RegisterGuard(ctx, old))
	check := func(t *testing.T, wantG bool) {
		t.Helper()
		for _, table := range []string{
			"candy_monitor_guard_instances",
			"candy_monitor_membership_guards",
			"candy_monitor_guard_sync",
			"candy_monitor_actions",
		} {
			t.Run(table, func(t *testing.T) {
				tx := candyGuardTestTx(t, db)
				_, err := tx.ExecContext(ctx, "LOCK TABLE "+pq.QuoteIdentifier(table)+" IN ACCESS EXCLUSIVE MODE")
				require.NoError(t, err)
				// Reproduce a failed heartbeat without delaying the test for the
				// full renewal timeout. Keep the table locked across both reads.
				beat, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
				defer cancel()
				require.Error(t, store.RegisterGuard(beat, old))
				require.ErrorIs(t, beat.Err(), context.DeadlineExceeded)
				for _, group := range []int64{21, 20} {
					bounded, done := context.WithTimeout(ctx, 750*time.Millisecond)
					allowed, err := store.UnmanagedGuardAllowed(bounded, group)
					done()
					require.NoError(t, err, "group %d", group)
					require.Equal(t, group == 21 || wantG, allowed, "group %d", group)
					err = store.AdmitControlAccount(ctx, group, 10, true)
					if group == 21 || wantG {
						require.NoError(t, err, "expired replica with unrelated account")
					} else {
						require.ErrorIs(t, err, candy.ErrConflict, "static protection still applies")
					}
				}
			})
		}
	}
	t.Run("default", func(t *testing.T) { check(t, true) })
	// A replacement deployment removed A from G while the old replica
	// was disconnected. H remains unrelated, even though A is in H.
	require.NoError(t, store.RemoveGuard(ctx, old.ID))
	replacement := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{20}, Replicas: 1, Attested: true}
	require.NoError(t, store.RegisterGuard(ctx, replacement))
	tx := candyGuardTestTx(t, db)
	require.NoError(t, RequireCandyMonitorGuardTx(ctx, tx, 20))
	current, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, current, 1)
	require.NoError(t, err)
	_, err = changeCandyMembership(ctx, tx, armed, 1, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, store.RemoveGuard(ctx, replacement.ID))
	t.Run("removed", func(t *testing.T) { check(t, false) })
}

func TestCandyMonitorGuardHeartbeatLockDoesNotBlockUnmanagedAdmission(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	unmanaged := service.CandyGuardInstance{ID: "unmanaged", GroupIDs: []int64{}}
	require.NoError(t, store.RegisterGuard(ctx, unmanaged))
	check := func(group int64, want bool) {
		t.Helper()
		bounded, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()
		got, err := store.UnmanagedGuardAllowed(bounded, group)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	stall := func() *sql.Tx {
		t.Helper()
		tx := candyGuardTestTx(t, db)
		_, err := tx.ExecContext(ctx, `LOCK TABLE candy_monitor_guard_instances IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)
		return tx
	}
	// The registration table is deliberately unavailable on a default site.
	tx := stall()
	check(20, true)
	check(21, true)
	require.NoError(t, tx.Rollback())
	replacement := service.CandyGuardInstance{ID: "replacement", GroupIDs: []int64{20}, Replicas: 1, Attested: true}
	require.NoError(t, store.RegisterGuard(ctx, replacement))
	// A heartbeat upsert must not remove a group from the durable set.
	require.NoError(t, store.RegisterGuard(ctx, replacement))
	tx = stall()
	check(20, false)
	check(21, true)
	require.NoError(t, tx.Rollback())
	require.NoError(t, store.RemoveGuard(ctx, replacement.ID))
	check(20, false)
	check(21, true)
	// Rolling back a registration cannot leave a spurious marker.
	tx = candyGuardTestTx(t, db)
	_, err := tx.ExecContext(ctx, `UPDATE candy_monitor_guard_instances SET group_ids=ARRAY[21]::bigint[] WHERE instance_id='unmanaged'`)
	require.NoError(t, err)
	check(21, true)
	require.NoError(t, tx.Rollback())
	check(21, true)
}

func TestCandyMonitorGuardHistoryUpgrade(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	// Recreate the state before 258. Only group 21 still has a registration.
	_, err := db.ExecContext(ctx, `
        DROP TRIGGER candy_monitor_remember_groups ON candy_monitor_guard_instances;
        DROP TABLE candy_monitor_guard_history;
        INSERT INTO candy_monitor_guard_instances(instance_id,protocol,group_ids,replicas,attested,expires_at)
            VALUES ('legacy','candy-admission-v2','{21}',1,true,now()-interval '1 minute');
        INSERT INTO candy_monitor_actions(id,policy_id,policy_name,admin_id,account_id,group_id,
            account_generation,group_generation,state,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
            VALUES (1,1,'legacy',1,11,22,1,1,'removed',14,now(),'{1,2,3}','{24}'),
                   (2,2,'legacy',1,12,23,1,1,'restored',14,now(),'{1,2,3}','{24}');
        INSERT INTO candy_monitor_guard_sync(action_id,account_id,group_id,affected,account_generation,group_generation)
            VALUES (1,11,22,'{22,24}',1,1)`)
	require.NoError(t, err)
	tx := candyGuardTestTx(t, db)
	current, err := lockCandyMembership(ctx, tx, 10, 20)
	require.NoError(t, err)
	_, err = guardCandyMembership(ctx, tx, current, 1)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	allowed, err := store.UnmanagedGuardAllowed(ctx, 24)
	require.Error(t, err, "missing history must fail closed")
	require.False(t, allowed)
	script, err := migrations.FS.ReadFile("258_candy_monitor_guard_history.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)
	// The retained group is affected by projection updates but was never protected.
	for _, group := range []int64{20, 21, 22, 23, 24} {
		allowed, err := store.UnmanagedGuardAllowed(ctx, group)
		require.NoError(t, err)
		require.Equal(t, group == 24, allowed, "group %d", group)
	}
}
