//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorGuardControlFleet(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{}, Replicas: 2, Attested: true}
	peer := local
	peer.ID = "peer"
	check := func(id int64, ready bool) {
		t.Helper()
		tx := candyGuardTestTx(t, db)
		err := RequireCandyControlTx(ctx, tx, id)
		require.NoError(t, tx.Rollback())
		if ready {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, candy.ErrConflict)
		}
	}
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.NoError(t, store.RegisterGuard(ctx, peer))
	check(10, false)
	_, err := db.ExecContext(ctx, "INSERT INTO candy_monitor_control_accounts(account_id) VALUES(10)")
	require.NoError(t, err)
	check(10, false)
	require.ErrorIs(t, store.RegisterGuard(ctx, local), candy.ErrConflict, "cannot acknowledge without publishing")
	var published []int64
	reject := true
	local.PublishControls = func(epoch int64, ids, affected []int64) bool {
		published = append(published, epoch)
		require.Empty(t, affected)
		require.Contains(t, ids, int64(10))
		return !reject
	}
	require.ErrorIs(t, store.RegisterGuard(ctx, local), candy.ErrConflict)
	reject = false
	require.NoError(t, store.RegisterGuard(ctx, local))
	local.ControlEpoch = 1
	check(10, false)
	peer.PublishControls = func(int64, []int64, []int64) bool { return true }
	require.NoError(t, store.RegisterGuard(ctx, peer))
	check(10, true)
	_, err = db.ExecContext(ctx, "INSERT INTO candy_monitor_control_accounts(account_id) VALUES(10) ON CONFLICT DO NOTHING")
	require.NoError(t, err)
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.Equal(t, []int64{1, 1}, published, "no retransmission on an unchanged heartbeat")

	// New members require independent enrollment. Changing the set must
	// not stall controls that every process has previously acknowledged.
	_, err = db.ExecContext(ctx, "INSERT INTO candy_monitor_control_accounts(account_id) VALUES(11)")
	require.NoError(t, err)
	require.NoError(t, store.RegisterGuard(ctx, local))
	check(10, true)
	check(11, false)
	require.NoError(t, store.RegisterGuard(ctx, peer))
	check(11, true)
	_, err = db.ExecContext(ctx, "UPDATE candy_monitor_guard_instances SET protocol='candy-admission-v3' WHERE instance_id='peer'")
	require.NoError(t, err)
	check(10, false)
	require.NoError(t, store.RemoveGuard(ctx, peer.ID))
	check(10, false)
	require.NoError(t, store.RegisterGuard(ctx, peer))
	check(10, true)

	// Even when the process published locally, a failed database write
	// must not leave a freshly renewed registration with a missing ID.
	local.ControlEpoch = 2
	_, err = db.ExecContext(ctx, "UPDATE candy_monitor_guard_instances SET control_epoch=1,control_ids='{10}' WHERE instance_id<>'peer'")
	require.NoError(t, err)
	check(11, false)
	require.NoError(t, store.RegisterGuard(ctx, local))
	check(11, true)
	require.Equal(t, []int64{1, 1, 2, 2}, published)
}

func TestCandyMonitorGuardRealRedisPauseProjection(t *testing.T) {
	exerciseCandyPauseProjection(t, testRedis(t))
}

func TestCandyMonitorGuardDurableControlSync(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	wakes := 0
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{}, Attested: true, Replicas: 2,
		PublishControls: func(int64, []int64, []int64) bool { return true }}
	peer := local
	peer.ID = "peer"
	local.ControlSyncDue = func() { wakes++ }
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		require.NoError(t, err)
	}
	claim := func(owner string) service.CandyGuardSync {
		t.Helper()
		job, err := store.ClaimControlSync(ctx, owner)
		require.NoError(t, err)
		require.NotNil(t, job)
		require.True(t, job.Control)
		require.EqualValues(t, 10, job.AccountID)
		return *job
	}
	pending := func(reason string) {
		t.Helper()
		var failure string
		require.NoError(t, db.QueryRowContext(ctx, `
            SELECT last_failure FROM candy_monitor_control_sync
             WHERE account_id=10 AND confirmed_at IS NULL AND lease_until IS NULL`).Scan(&failure))
		require.Equal(t, reason, failure)
		exec("UPDATE candy_monitor_control_sync SET due_at=now()")
	}
	exec("INSERT INTO candy_monitor_control_accounts(account_id) VALUES (10)")
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.NoError(t, store.RegisterGuard(ctx, peer))
	require.Zero(t, wakes, "enrollment alone does not start a repair poll")
	exec(`
        UPDATE accounts SET schedulable=false WHERE id=10;
        INSERT INTO candy_monitor_actions
            (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,sync,
             original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind)
        VALUES(1,'test',1,10,0,1,0,'removed','synced',0,now(),'{1,2,3}','{20,21}','pause')`)
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.Equal(t, 1, wakes)
	first := claim(local.ID)
	require.Equal(t, []int64{0, 20, 21}, first.Affected)
	require.NoError(t, store.FinishControlSync(ctx, local.ID, first, true))
	pending("replicas_pending")
	require.NoError(t, store.RegisterGuard(ctx, peer))
	busy := claim(peer.ID)
	require.NoError(t, store.FinishControlSync(ctx, peer.ID, busy, false))
	pending("snapshot_unconfirmed")
	edited := claim(peer.ID)
	exec("UPDATE accounts SET priority=priority+1 WHERE id=10")
	require.NoError(t, store.FinishControlSync(ctx, peer.ID, edited, true))
	pending("version_changed")
	old := claim(local.ID)
	next, err := store.ClaimControlSync(ctx, peer.ID)
	require.NoError(t, err)
	require.Nil(t, next)
	exec("UPDATE candy_monitor_control_sync SET lease_until=now()-interval '1 second'")
	leased := claim(peer.ID)
	require.ErrorIs(t, store.FinishControlSync(ctx, local.ID, old, true), candy.ErrConflict)
	// A new state supersedes the leased revision. Keep all dirty groups,
	// including a previous group that the administrator has just detached.
	exec(`
        DELETE FROM account_groups WHERE account_id=10 AND group_id=21;
        UPDATE accounts SET schedulable=true WHERE id=10;
        UPDATE candy_monitor_actions SET state='taken_over',retained_group_ids='{20}' WHERE account_id=10`)
	require.ErrorIs(t, store.FinishControlSync(ctx, peer.ID, leased, true), candy.ErrConflict)
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.NoError(t, store.RegisterGuard(ctx, peer))
	current := claim(local.ID)
	require.Greater(t, current.Revision, leased.Revision)
	require.Equal(t, []int64{0, 20, 21}, current.Affected)
	require.NoError(t, store.FinishControlSync(ctx, local.ID, current, true))
	var confirmed bool
	require.NoError(t, db.QueryRowContext(ctx, `
        SELECT confirmed_at IS NOT NULL AND lease_until IS NULL AND last_failure=''
          FROM candy_monitor_control_sync WHERE account_id=10`).Scan(&confirmed))
	require.True(t, confirmed)
	wakes = 0
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.Zero(t, wakes, "an idle deployment must not wake the worker")
	next, err = store.ClaimControlSync(ctx, peer.ID)
	require.NoError(t, err)
	require.Nil(t, next)
}

func TestCandyMonitorGuardControlPauseMoveRestore(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	var invalidated []int64
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{}, Replicas: 1, Attested: true}
	local.PublishControls = func(epoch int64, ids, affected []int64) bool {
		local.ControlEpoch = epoch
		invalidated = affected
		return true
	}
	_, err := db.ExecContext(ctx, `
        INSERT INTO groups(id,name,platform) VALUES(22,'T','openai');
        INSERT INTO candy_monitor_control_accounts(account_id) VALUES(10)`)
	require.NoError(t, err)
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.Empty(t, invalidated)
	check := func(group int64, allow bool) {
		t.Helper()
		for _, stale := range []bool{false, true} {
			err := store.AdmitControlAccount(ctx, group, 10, stale)
			if allow {
				require.NoError(t, err, "group %d, stale %t", group, stale)
			} else {
				require.Error(t, err, "group %d, stale %t", group, stale)
			}
		}
	}
	for _, g := range []int64{0, 20, 21, 22} {
		check(g, true)
	}
	_, err = db.ExecContext(ctx, `
        UPDATE accounts SET schedulable=false WHERE id=10;
        INSERT INTO candy_monitor_actions
            (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,sync,
             original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind)
        VALUES(1,'fixture',1,10,0,1,0,'removed','synced',0,now(),'{1,2,3}','{20,21}','pause')`)
	require.NoError(t, err)
	require.NoError(t, store.RegisterGuard(ctx, local), "a pause requires no static guarded group")
	require.Equal(t, []int64{0, 20, 21}, invalidated)
	for _, g := range []int64{0, 20, 21, 22} {
		check(g, false)
		require.NoError(t, store.AdmitControlAccount(ctx, g, 11, true), "an unrelated account remains available")
	}
	_, err = db.ExecContext(ctx, `
        UPDATE accounts SET schedulable=true WHERE id=10;
        UPDATE candy_monitor_actions SET state='restored' WHERE account_id=10`)
	require.NoError(t, err)
	check(0, true)
	check(20, true)

	tx := candyGuardTestTx(t, db)
	require.NoError(t, RequireCandyControlTx(ctx, tx, 10))
	_, err = tx.ExecContext(ctx, `
        SELECT 1 FROM accounts WHERE id=10 FOR UPDATE;
        DELETE FROM account_groups WHERE account_id=10 AND group_id=20;
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,22,14);
        INSERT INTO candy_monitor_actions
            (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,sync,
             original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind,
             target_group_id,target_added,target_priority,target_created_at)
        VALUES(2,'fixture',1,10,20,2,1,'removed','synced',14,now(),'{4,5,6}','{21,22}','move',22,true,14,now())`)
	require.NoError(t, err)
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	require.Error(t, store.AdmitControlAccount(short, 20, 10, false))
	require.ErrorIs(t, short.Err(), context.DeadlineExceeded, "must wait for the account lock even on the very first move")
	require.NoError(t, tx.Commit())
	check(20, false)
	check(21, true)
	check(22, true)
	check(0, true)
	require.NoError(t, store.RegisterGuard(ctx, local))
	require.Equal(t, []int64{0, 20, 21, 22}, invalidated)
	_, err = db.ExecContext(ctx, `
        DELETE FROM account_groups WHERE account_id=10 AND group_id=22;
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,20,14);
        UPDATE candy_monitor_actions SET state='restored' WHERE account_id=10 AND state='removed'`)
	require.NoError(t, err)
	check(20, true)
	check(21, true)
	check(22, false)
	// The current administrator's binding wins over stale action history.
	_, err = db.ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,22,34)")
	require.NoError(t, err)
	check(22, true)
	_, err = db.ExecContext(ctx, "INSERT INTO candy_monitor_guard_history(group_id) VALUES(20)")
	require.NoError(t, err)
	require.Error(t, store.AdmitControlAccount(ctx, 20, 10, true))
	require.Error(t, store.AdmitControlAccount(ctx, 20, 11, true))
	require.NoError(t, store.AdmitControlAccount(ctx, 21, 11, true))
}

func TestCandyMonitorGuardSharedPoolAfterHistoricalMove(t *testing.T) {
	ctx := t.Context()
	db := candyGuardDatabase(t)
	store := NewCandyMonitorGuardStore(db)
	local := service.CandyGuardInstance{ID: service.RequestIDPrefix(), GroupIDs: []int64{}, Replicas: 1, Attested: true,
		PublishControls: func(int64, []int64, []int64) bool { return true }}
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		require.NoError(t, err)
	}
	restart := func(mode string) {
		t.Helper()
		require.NoError(t, store.RemoveGuard(ctx, local.ID))
		local.RunMode = mode
		require.NoError(t, store.RegisterGuard(ctx, local))
	}
	check := func(group int64, want bool) {
		t.Helper()
		err := store.AdmitControlAccount(ctx, group, 10, false)
		if want {
			require.NoError(t, err, "mode %s group %d", local.RunMode, group)
		} else {
			require.Error(t, err, "mode %s group %d", local.RunMode, group)
		}
	}
	exec(`
        INSERT INTO groups(id,name,platform) VALUES(22,'T','openai');
        INSERT INTO candy_monitor_control_accounts(account_id) VALUES(10)`)
	move := `
        DELETE FROM account_groups WHERE account_id=10 AND group_id=20;
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,22,14);
        INSERT INTO candy_monitor_actions
            (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,sync,
             original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind,
             target_group_id,target_added,target_priority,target_created_at)
        VALUES(2,'fixture',1,10,20,2,1,'removed','synced',14,now(),'{4,5,6}','{21,22}','move',22,true,14,now())`
	restart("standard")
	exec(move)
	check(20, false)
	check(22, true)
	exec(`
        DELETE FROM account_groups WHERE account_id=10 AND group_id=22;
        INSERT INTO account_groups(account_id,group_id,priority) VALUES (10,20,14);
        UPDATE candy_monitor_actions SET state='restored' WHERE account_id=10`)
	check(22, false)
	restart("simple_isolated")
	check(22, false)
	restart("simple_shared")
	check(22, true) // A shared pool must not require a historical target binding.
	check(20, true)
	check(0, true)
	require.Error(t, store.AdmitControlAccount(ctx, 22, 10, true), "a stale process must revalidate its mode")
	require.NoError(t, store.RemoveGuard(ctx, local.ID))
	check(22, false)

	// A mode switch cannot undo an outstanding move. Both endpoints remain
	// protected until recovery or explicit administrative takeover.
	restart("standard")
	exec(move)
	restart("simple_shared")
	check(20, false)
	check(21, true)
	check(22, true)
	exec(`
        DELETE FROM account_groups WHERE account_id=10 AND group_id=22;
        UPDATE candy_monitor_actions SET state='conflict' WHERE state='removed'`)
	check(20, false)
	check(22, false)
	exec("UPDATE candy_monitor_actions SET state='taken_over' WHERE state='conflict'")
	check(20, true)
	check(22, true)
	exec("UPDATE accounts SET schedulable=false WHERE id=10")
	for _, group := range []int64{0, 20, 21, 22} {
		check(group, false)
	}
	exec("UPDATE accounts SET schedulable=true WHERE id=10")
	local.GroupIDs = []int64{22}
	restart("standard")
	require.Error(t, store.AdmitGuardedAccount(ctx, 22, 10), "static protection still requires the current binding")
}
