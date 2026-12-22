//go:build integration

package repository

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorOverviewRunAction(t *testing.T) {
	ctx, owner, other := t.Context(), candyFixture(t), candyFixture(t)
	tx, member, destination, second := candyMembershipFixture(t)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, member, "move", destination)
	monitorReadStreak(t, tx, j, 3)
	var ids []int64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT array_agg(id ORDER BY id)
		FROM candy_monitor_runs WHERE policy_id=$1`, j.PolicyID).Scan(pq.Array(&ids)))
	require.Len(t, ids, 3)
	trigger, unrelated, retest := ids[0], ids[1], ids[2]
	action := workbenchAction(t, tx, j, "removed", trigger)
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET origin='retest',action_id=$2 WHERE id=$1", retest, action)
	// A more recent, unrelated action has no effect on the old trigger or
	// its explicit retest. Foreign claims cannot supply the missing parent.
	workbenchAction(t, tx, j, "taken_over")
	foreign := j
	foreign.AdminID = other.AdminID
	foreignAction := workbenchAction(t, tx, foreign, "restored", trigger, unrelated)
	mismatch := j
	mismatch.AccountID = second
	workbenchAction(t, tx, mismatch, "restored", trigger, unrelated)
	detail := func(id int64) *candy.MonitorRun {
		t.Helper()
		return readMonitorAs[candy.MonitorRun](t, tx, owner.AdminID, candy.MonitorCommand{Op: "run", ID: id})
	}
	unlinked := func(row *candy.MonitorRun) {
		t.Helper()
		raw, err := json.Marshal(row)
		require.NoError(t, err)
		for _, field := range []string{"action_id", "action_state", "action_control_kind", "action_sync"} {
			require.NotContains(t, string(raw), field)
		}
	}
	check := func(state, sync string) {
		t.Helper()
		q := &candySummaryQueryCounter{sqlQueryer: tx}
		page := readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, q, owner.AdminID,
			candy.MonitorCommand{Op: "runs", PolicyID: j.PolicyID, Page: 1, PageSize: 10})
		require.Equal(t, 3, q.calls, "one access check, count and page")
		require.Len(t, page.Items, 3)
		unlinked(&page.Items[1])
		for _, row := range []*candy.MonitorRun{&page.Items[0], &page.Items[2], detail(trigger), detail(retest)} {
			require.Equal(t, action, row.ActionID)
			require.Equal(t, state, row.ActionState)
			require.Equal(t, "move", row.ActionControlKind)
			require.Equal(t, sync, row.ActionSync)
		}
	}
	check("removed", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET grant_epoch=grant_epoch+1 WHERE id=$1", j.PolicyID)
	check("conflict", "synced")
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET state='restored',sync='pending' WHERE id=$1", action)
	check("restored", "pending")
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET sync='synced' WHERE id=$1", action)
	readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET state='paused',expires_at=NULL,deleted_at=NOW()
		WHERE id=$1`, j.PolicyID)
	check("restored", "synced")
	workbenchAction(t, tx, j, "taken_over", trigger)
	unlinked(detail(trigger))
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET action_id=$2 WHERE id=$1", retest, foreignAction)
	unlinked(detail(retest))
	_, err := readMonitor(ctx, tx, other.AdminID, candy.MonitorCommand{Op: "run", ID: trigger})
	require.ErrorIs(t, err, candy.ErrNotFound)
}

func TestCandyMonitorOverviewLegacyAction(t *testing.T) {
	f := newCandyActionFixture(t)
	action := f.remove()
	cmd := candy.MonitorCommand{Op: "run"}
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT evidence_run_ids[1] FROM candy_monitor_actions WHERE id=$1", action.ID).Scan(&cmd.ID))
	for _, sync := range []string{"pending", "snapshot", "timeout", "synced"} {
		f.exec("UPDATE candy_monitor_actions SET sync=$2 WHERE id=$1", action.ID, sync)
		row := readMonitorAs[candy.MonitorRun](t, f.tx, f.owner, cmd)
		require.Equal(t, action.ID, row.ActionID)
		require.Equal(t, "removed", row.ActionState)
		require.Equal(t, sync, row.ActionSync)
		raw, err := json.Marshal(row)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "action_control_kind")
	}
	require.NoError(t, f.command("take-over"))
	row := readMonitorAs[candy.MonitorRun](t, f.tx, f.owner, cmd)
	require.Equal(t, "taken_over", row.ActionState)
	require.Equal(t, "pending", row.ActionSync)
}

func TestCandyMonitorOverviewAdminSettings(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	internal, err := f.first.Settings(ctx, true)
	require.NoError(t, err)
	require.Nil(t, internal.VisiblePolicies)
	require.Nil(t, internal.EnabledPolicies)
	raw, err := json.Marshal(candy.MonitorCommand{Op: "update-settings", Settings: internal})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "visible_policies")
	require.NotContains(t, string(raw), "enabled_policies")
	check := func(admin int64, visible, enabled int) {
		t.Helper()
		s, err := f.second.AdminSettings(ctx, admin)
		require.NoError(t, err)
		require.Equal(t, &visible, s.VisiblePolicies)
		require.Equal(t, &enabled, s.EnabledPolicies)
		require.Equal(t, internal.Version, s.Version)
		data, err := json.Marshal(s)
		require.NoError(t, err)
		require.Contains(t, string(data), `"visible_policies":`)
		require.Contains(t, string(data), `"enabled_policies":`)
		for _, filter := range []struct {
			status string
			count  int
		}{{"", visible}, {"enabled", enabled}} {
			page, err := f.first.Read(ctx, admin, candy.MonitorCommand{
				Op: "policies", Page: 1, PageSize: 1, Status: filter.status,
			})
			require.NoError(t, err)
			require.Equal(t, filter.count, page.(*candy.MonitorPage[candy.MonitorPolicy]).Total)
		}
	}
	check(workerOwner, 0, 0)
	f.exec(`INSERT INTO candy_monitor_policies(admin_id,group_id,name,config,run_mode,state,expires_at,
			deleted_at,grant_epoch,compliance_version)
		SELECT CASE WHEN i=19 THEN $2::bigint ELSE $1::bigint END,0,'sample','{}','standard',
			CASE WHEN i=1 THEN 'draft' WHEN i=2 THEN 'expired' WHEN i IN (3,18) THEN 'paused' ELSE 'enabled' END,
			CASE WHEN i=4 THEN NOW()-interval '1 minute' WHEN i<>18 THEN NOW()+interval '1 day' END,
			CASE WHEN i=18 THEN NOW() END,CASE WHEN i=5 THEN 1 ELSE 0 END,
			CASE WHEN i=6 THEN 'stale' ELSE $3::text END
		FROM generate_series(1,19) i`, workerOwner, workerOther, service.AdminComplianceVersion)
	check(workerOwner, 17, 11)
	check(workerOther, 1, 1)
	f.exec("INSERT INTO candy_monitor_authority(admin_id,epoch) VALUES($1,1)", workerOwner)
	check(workerOwner, 17, 1)
	f.exec("UPDATE users SET role='user' WHERE id=$1", workerOther)
	for _, admin := range []int64{0, workerOther, workerOther + 1} {
		_, err = f.first.AdminSettings(ctx, admin)
		require.ErrorIs(t, err, candy.ErrNotFound)
	}
	_, err = f.first.AdminSettings(candy.WithMonitorRun(ctx, 1), workerOwner)
	require.ErrorIs(t, err, candy.ErrNotFound)
}
