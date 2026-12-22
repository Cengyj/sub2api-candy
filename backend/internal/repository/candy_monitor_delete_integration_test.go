//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func candyDeleteCommand(id, version int64) candy.MonitorCommand {
	return candy.MonitorCommand{Op: "delete", ID: id, Version: version, OperationID: uuid.NewString()}
}

func TestCandyMonitorDeleteAtomicAndReplay(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.activate()
	pending := f.due()
	save := f.preview("save-policy")
	cmd := candyDeleteCommand(f.policy, pending.Version)
	_, err := f.first.Apply(ctx, workerOther, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrNotFound)
	stale := cmd
	stale.Version--
	_, err = f.first.Apply(ctx, workerOwner, stale, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)

	// Force the last revision write to fail after the job has been stopped.
	// The pending job, policy and operation key must all roll back together.
	f.exec(`INSERT INTO candy_monitor_revisions(policy_id,version,config,run_mode)
		SELECT id,version+1,config,run_mode FROM candy_monitor_policies WHERE id=$1`, f.policy)
	_, err = f.first.Apply(ctx, workerOwner, cmd, f.plan)
	require.Error(t, err)
	f.status(pending.ID, "pending", "")
	_, found, err := f.second.Replay(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.False(t, found)
	f.exec("DELETE FROM candy_monitor_revisions WHERE policy_id=$1 AND version=$2", f.policy, cmd.Version+1)

	require.Equal(t, f.policy, f.apply(cmd)) // Replay and Apply from a second connection.
	f.status(pending.ID, "cancelled", "paused")
	_, err = f.second.Claim(ctx, pending, f.check(), "")
	require.ErrorIs(t, err, candy.ErrNotFound)
	due, err := f.first.Due(ctx, 8)
	require.NoError(t, err)
	require.Empty(t, due)
	_, err = f.first.Read(ctx, workerOwner, candy.MonitorCommand{Op: "policy", ID: f.policy})
	require.ErrorIs(t, err, candy.ErrNotFound)
	history, err := f.second.Read(ctx, workerOwner, candy.MonitorCommand{Op: "run", ID: pending.ID})
	require.NoError(t, err)
	require.True(t, history.(*candy.MonitorRun).PolicyDeleted)
	_, err = f.first.Apply(ctx, workerOwner, stale, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict, "operation ID reused with a different digest")
	_, err = f.first.Apply(ctx, workerOwner, save, f.plan)
	require.ErrorIs(t, err, candy.ErrNotFound, "a pending preview cannot restore a deleted policy")
	for _, op := range []string{"pause", "observe-once", "delete"} {
		next := candyDeleteCommand(f.policy, cmd.Version+1)
		next.Op = op
		_, err = f.first.Apply(ctx, workerOwner, next, f.plan)
		require.ErrorIs(t, err, candy.ErrNotFound, op)
	}
	var ok bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT p.state='paused' AND p.version=$2::bigint+1
		AND p.deleted_at IS NOT NULL AND p.expires_at IS NULL AND p.removal_until IS NULL
		AND (SELECT count(*)=2 FROM candy_monitor_revisions v
		     WHERE v.policy_id=p.id AND v.version IN ($2,$2+1) AND v.config=p.config)
		AND (SELECT count(*)=1 FROM candy_monitor_events WHERE policy_id=p.id AND kind='delete')
		AND (SELECT next_due IS NULL FROM candy_monitor_targets WHERE policy_id=p.id)
		FROM candy_monitor_policies p WHERE p.id=$1`, f.policy, cmd.Version).Scan(&ok))
	require.True(t, ok)
}

func TestCandyMonitorDeleteInactive(t *testing.T) {
	f := candyLifecycleFixture(t)
	for i, state := range []string{"draft", "paused", "expired"} {
		id := int64(i + 1)
		f.add(id, f.now, id+100)
		f.exec("UPDATE candy_monitor_policies SET state=$2 WHERE id=$1", id, state)
		cmd := candyDeleteCommand(id, 1)
		require.NoError(t, deleteCandyPolicy(t.Context(), f.tx, 9, cmd))
		checkCandyLifecycle(t, f.tx, "SELECT deleted_at IS NOT NULL AND version=2 FROM candy_monitor_policies WHERE id=$1", id)
	}
}

func TestCandyMonitorDeleteInFlight(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	j := f.claim()
	f.dispatched(j, false)
	f.budget(0, 1, 1, 1)
	f.apply(candyDeleteCommand(j.PolicyID, j.Version))
	f.status(j.ID, "cancelling", "paused")
	f.budget(0, 0, 1, 1)
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, false), candy.ErrCancelled)
	reports := NewCandyEvaluationRepository(f.db)
	auto, key := candy.WithMonitorRun(ctx, j.ID), workerKey(j)
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	_, err := reports.Finish(auto, key, candy.Round{Number: 1, Status: "failed", Called: true})
	require.NoError(t, err)
	decide, err := f.second.Complete(ctx, j, "")
	require.NoError(t, err)
	require.False(t, decide)
	f.status(j.ID, "cancelled", "paused")
	f.budget(1, 0, 0, 0)
}

func TestCandyMonitorDeleteKeepsEvidence(t *testing.T) {
	ctx, f := t.Context(), newCandyActionFixture(t)
	j := f.evidence(time.Minute)
	require.NoError(t, deleteCandyPolicy(ctx, f.tx, f.owner, candyDeleteCommand(f.policy, j.Version)))
	checkCandyLifecycle(t, f.tx, `SELECT next_due IS NULL AND evidence IS NOT NULL AND streak=3
		AND (last_valid->>'run_id')::bigint=$2 AND last_attempt=last_valid
		FROM candy_monitor_targets WHERE policy_id=$1`, f.policy, j.ID)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=6 FROM candy_monitor_runs r
		JOIN candy_evaluation_reports e ON e.id=r.report_id AND e.monitor_run_id=r.id
		JOIN candy_evaluation_rounds q ON q.report_id=e.id
		WHERE r.policy_id=$1 AND r.status='completed'`, f.policy)
	checkCandyLifecycle(t, f.tx, "SELECT count(*)=0 FROM candy_monitor_membership_guards WHERE owner_id=$1", f.policy)
	after, err := lockCandyMembership(ctx, f.tx, j.AccountID, j.GroupID)
	require.NoError(t, err)
	require.True(t, after.Bound)
	require.Equal(t, f.initial.GroupIDs, after.GroupIDs)
	require.Equal(t, f.initial.AccountGeneration+1, after.AccountGeneration)
}

func TestCandyMonitorDeleteProtectsLegacyControl(t *testing.T) {
	ctx, f := t.Context(), newCandyActionFixture(t)
	a := f.remove()
	f.sync(a.ID)
	cmd := candyDeleteCommand(f.policy, f.scope().job.Version)
	require.ErrorIs(t, deleteCandyPolicy(ctx, f.tx, f.owner, cmd), candy.ErrPolicyInUse)
	checkCandyLifecycle(t, f.tx, "SELECT phase='removed' FROM candy_monitor_membership_guards WHERE owner_id=$1", f.policy)
	require.NoError(t, f.command("take-over"))
	cmd.Version = f.scope().job.Version
	for _, sync := range []string{"pending", "snapshot", "timeout", "synced"} {
		f.exec("UPDATE candy_monitor_actions SET sync=$2 WHERE id=$1", a.ID, sync)
		require.ErrorIs(t, deleteCandyPolicy(ctx, f.tx, f.owner, cmd), candy.ErrPolicyInUse,
			"the guard sync is still pending even if the action reads %s", sync)
	}
	f.sync(a.ID)
	f.exec("UPDATE candy_monitor_actions SET state='conflict' WHERE id=$1", a.ID)
	require.ErrorIs(t, deleteCandyPolicy(ctx, f.tx, f.owner, cmd), candy.ErrPolicyInUse, "detached open action")
	f.exec("UPDATE candy_monitor_actions SET state='taken_over' WHERE id=$1", a.ID)
	require.NoError(t, deleteCandyPolicy(ctx, f.tx, f.owner, cmd))
	checkCandyLifecycle(t, f.tx, "SELECT count(*)=0 FROM account_groups WHERE account_id=$1 AND group_id=$2", a.AccountID, a.GroupID)
}

func TestCandyMonitorDeleteProtectsContinuousControl(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind, func(t *testing.T) {
			ctx, f := t.Context(), newContinuousControlFixture(t, kind, "standard", false, false)
			f.activate()
			j := f.job
			cmd := candyDeleteCommand(j.PolicyID, j.Version)
			f.exec("UPDATE candy_monitor_control_sync SET confirmed_at=NOW() WHERE action_id=$1", j.ActionID)
			require.ErrorIs(t, deleteCandyPolicy(ctx, f.tx, j.AdminID, cmd), candy.ErrPolicyInUse)
			f.check("SELECT deleted_at IS NULL AND state='enabled' AND version=1 FROM candy_monitor_policies WHERE id=$1", j.PolicyID)
			f.restore()
			require.ErrorIs(t, deleteCandyPolicy(ctx, f.tx, j.AdminID, cmd), candy.ErrPolicyInUse, "restore cache repair pending")
			if kind == "move" {
				f.exec("UPDATE candy_monitor_control_sync SET confirmed_at=NOW() WHERE action_id=$1", j.ActionID)
			} else {
				f.exec("UPDATE candy_monitor_control_sync SET action_id=action_id+1 WHERE action_id=$1", j.ActionID)
			}
			require.NoError(t, deleteCandyPolicy(ctx, f.tx, j.AdminID, cmd))
			require.NoError(t, refreshContinuousMembers(ctx, f.tx, j.PolicyID, f.now))
			f.check("SELECT count(*)=1 AND bool_and(next_due IS NULL) FROM candy_monitor_targets WHERE policy_id=$1", j.PolicyID)
			f.check("SELECT schedulable FROM accounts WHERE id=$1", j.AccountID)
			f.check("SELECT state='restored' FROM candy_monitor_actions WHERE id=$1", j.ActionID)
		})
	}
}
