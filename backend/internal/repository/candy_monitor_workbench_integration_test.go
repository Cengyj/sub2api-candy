//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func workbenchAction(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob, state string, evidence ...int64) int64 {
	t.Helper()
	var id int64
	require.NoError(t, tx.QueryRowContext(t.Context(), `
		INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
			state,sync,original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind,target_group_id)
		VALUES($1,$2,$3,$4,$5,1,1,$6,'synced',0,NOW(),COALESCE($7::bigint[],'{}'),'{}',$8,$9) RETURNING id`,
		j.PolicyID, j.Config.Name, j.AdminID, j.AccountID, j.GroupID, state,
		pq.Array(evidence), j.Config.FailureAction, j.Config.TargetGroupID).Scan(&id))
	return id
}

func TestCandyMonitorWorkbenchNamesAndPaging(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, destination, second := candyMembershipFixture(t)
	source := "东区_Main%" + uuid.NewString()
	target := "西区_Backup" + uuid.NewString()
	readMonitorExec(t, tx, "UPDATE groups SET name=$2 WHERE id=$1", m.GroupID, source)
	readMonitorExec(t, tx, "UPDATE groups SET name=$2 WHERE id=$1", destination, target)
	readMonitorExec(t, tx, "UPDATE accounts SET name=$2 WHERE id IN ($1,$3)", m.AccountID, "测试A_%\\7", second)
	first := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "move", destination)
	next := monitorReadFixture(t, tx, owner.AdminID, m)
	monitorReadFixture(t, tx, other.AdminID, m)
	// Two matching targets on the same policy must not move the page boundary.
	readMonitorExec(t, tx, `INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model)
		VALUES($1,$2,1,1,'gpt-6.1-sol')`, first.PolicyID, second)
	filter := candy.MonitorCommand{Op: "policies", AccountName: "a_%\\7", GroupName: "区_main%", PolicyName: "NER Po", Page: 1, PageSize: 1}
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	list := func(c candy.MonitorCommand) *candy.MonitorPage[candy.MonitorPolicy] {
		return readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, q, owner.AdminID, c)
	}
	page := list(filter)
	require.Equal(t, 4, q.calls, "one authorization, count, page and batched targets")
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 1)
	require.Equal(t, next.PolicyID, page.Items[0].ID)
	filter.Page++
	page = list(filter)
	require.Equal(t, 2, page.Total)
	require.Len(t, page.Items, 1)
	require.Equal(t, first.PolicyID, page.Items[0].ID)
	require.Equal(t, source, page.Items[0].GroupName)
	require.Equal(t, target, page.Items[0].TargetGroupName)
	require.Len(t, page.Items[0].Targets, 2)
	filter.Page++
	page = list(filter)
	require.Equal(t, 2, page.Total)
	require.Empty(t, page.Items)

	for _, name := range []string{"a%7", "试_A", "' OR TRUE --", "a_%7"} {
		c := filter
		c.AccountName = name
		require.Zero(t, list(c).Total, "literal account filter %q", name)
	}
	filter.GroupName = target
	require.Zero(t, list(filter).Total, "destination is not the source")
	filter.GroupName = source
	filter.PolicyName = "owner_policy"
	require.Zero(t, list(filter).Total)
	filter.AccountID = m.AccountID
	_, err := readMonitor(t.Context(), tx, owner.AdminID, filter)
	require.ErrorIs(t, err, candy.ErrInvalid)
}

func TestCandyMonitorWorkbenchInactivePolicies(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	add := func() int64 {
		t.Helper()
		return monitorReadFixture(t, tx, owner.AdminID, m).PolicyID
	}
	draft := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "pause", 0).PolicyID
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='draft',expires_at=NULL WHERE id=$1", draft)
	enabled := add()
	revoked := add()
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET grant_epoch=grant_epoch+1 WHERE id=$1", revoked)
	expired := add()
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='expired' WHERE id=$1", expired)
	paused := add()
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='paused',expires_at=NULL WHERE id=$1", paused)
	// Expiry takes precedence over revocation at the exact deadline.
	lapsed := add()
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET expires_at=NOW(),grant_epoch=grant_epoch+1 WHERE id=$1", lapsed)
	stale := add()
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET compliance_version='stale' WHERE id=$1", stale)
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='paused',expires_at=NULL,deleted_at=NOW() WHERE id=$1", add())
	foreign := monitorReadFixture(t, tx, other.AdminID, m).PolicyID
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='draft' WHERE id=$1", foreign)

	cmd := candy.MonitorCommand{Op: "policies", AccountID: m.AccountID, GroupID: m.GroupID, Page: 1, PageSize: 2, Status: "inactive"}
	states := map[int64]string{
		draft: "draft", paused: "paused", revoked: "paused", stale: "paused",
		enabled: "enabled", expired: "expired", lapsed: "expired",
	}
	check := func(total int, ids ...int64) {
		t.Helper()
		page := readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, tx, owner.AdminID, cmd)
		require.Equal(t, total, page.Total)
		require.Equal(t, cmd.Page, page.Page)
		require.Equal(t, cmd.PageSize, page.PageSize)
		require.Len(t, page.Items, len(ids))
		for i, id := range ids {
			require.Equal(t, id, page.Items[i].ID)
			require.Equal(t, states[id], page.Items[i].State)
		}
	}
	check(4, stale, paused)
	cmd.Page = 2
	check(4, revoked, draft)
	cmd.Page = 3
	check(4)
	cmd.Page, cmd.PageSize = 1, 10
	cmd.PolicyID = revoked
	check(1, revoked)
	cmd.PolicyID = enabled
	check(0)
	cmd.PolicyID, cmd.Status = 0, "draft"
	check(1, draft)
	cmd.Status = "paused"
	check(3, stale, paused, revoked)
	cmd.Status = "expired"
	check(2, lapsed, expired)
	cmd.Status = "enabled"
	check(1, enabled)
	cmd.Status = ""
	check(7, stale, lapsed, paused, expired, revoked, enabled, draft)

	var stored string
	require.NoError(t, tx.QueryRowContext(t.Context(), "SELECT state FROM candy_monitor_policies WHERE id=$1", revoked).Scan(&stored))
	require.Equal(t, "enabled", stored, "the read-time grant check must not update the policy")
}

func TestCandyMonitorWorkbenchRunLinksAndNames(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, destination, second := candyMembershipFixture(t)
	readMonitorExec(t, tx, "UPDATE accounts SET name='Alpha_100%' WHERE id=$1", m.AccountID)
	source := "北京_One-" + uuid.NewString()
	readMonitorExec(t, tx, "UPDATE groups SET name=$2 WHERE id=$1", m.GroupID, source)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "move", destination)
	last := monitorReadStreak(t, tx, j, 2)
	var first int64
	require.NoError(t, tx.QueryRowContext(t.Context(), "SELECT min(id) FROM candy_monitor_runs WHERE policy_id=$1", j.PolicyID).Scan(&first))
	action := workbenchAction(t, tx, j, "restored", first, last)
	// Neither another administrator nor a different target can claim this page's evidence.
	foreign := j
	foreign.AdminID = other.AdminID
	workbenchAction(t, tx, foreign, "restored", first, last)
	mismatch := j
	mismatch.AccountID = second
	wrong := workbenchAction(t, tx, mismatch, "restored", last)
	readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET name='New name',
		config=jsonb_set(config,'{name}','"New name"'),version=version+1 WHERE id=$1`, j.PolicyID)
	filter := candy.MonitorCommand{Op: "runs", AccountName: "HA_100%", GroupName: "京_one", PolicyName: "owner P", Page: 1, PageSize: 10}
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	runs := readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, q, j.AdminID, filter)
	require.Equal(t, 3, q.calls)
	require.Equal(t, 2, runs.Total)
	require.Len(t, runs.Items, 2)
	for _, item := range runs.Items {
		require.Equal(t, "Alpha_100%", item.AccountName)
		require.Equal(t, source, item.GroupName)
		require.Equal(t, j.Version, item.PolicyVersion)
		require.Equal(t, action, item.ActionID)
		require.Nil(t, item.Report)
	}
	filter.PolicyName = "New name"
	require.Zero(t, readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, tx, j.AdminID, filter).Total)
	detail := func() *candy.MonitorRun {
		return readMonitorAs[candy.MonitorRun](t, tx, j.AdminID, candy.MonitorCommand{Op: "run", ID: last})
	}
	evidence := func(actionID int64) []int64 {
		return readMonitorAs[candy.MonitorAction](t, tx, j.AdminID, candy.MonitorCommand{Op: "action", ID: actionID}).EvidenceRunIDs
	}
	require.Equal(t, action, detail().ActionID)
	require.Equal(t, []int64{first, last}, evidence(action))
	require.Empty(t, evidence(wrong), "another account's action cannot borrow a run")
	duplicate := workbenchAction(t, tx, j, "restored", last)
	require.Zero(t, detail().ActionID, "ambiguous evidence is not a link")
	require.Equal(t, []int64{first}, evidence(action))
	require.Empty(t, evidence(duplicate))
	actions := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, tx, j.AdminID, candy.MonitorCommand{
		Op: "actions", PolicyID: j.PolicyID, AccountID: j.AccountID, Page: 1, PageSize: 10,
	})
	require.Len(t, actions.Items, 2)
	require.Empty(t, actions.Items[0].EvidenceRunIDs)
	require.True(t, actions.Items[0].TriggerEvidenceIncomplete)
	require.Equal(t, []int64{first}, actions.Items[1].EvidenceRunIDs)
	require.True(t, actions.Items[1].TriggerEvidenceIncomplete)
	// Remove the conflict so each invalid run is rejected on its own merits.
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET evidence_run_ids='{}' WHERE id=$1", duplicate)
	require.Equal(t, []int64{first, last}, evidence(action))
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET status='failed' WHERE id=$1", last)
	require.Equal(t, []int64{first}, evidence(action))
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET status='completed',action_id=$2 WHERE id=$1", last, action)
	require.Equal(t, []int64{first}, evidence(action), "a scheduled failure cannot already have an action")
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET origin='retest',action_id=$2 WHERE id=$1", last, action)
	require.Equal(t, action, detail().ActionID)
	require.Equal(t, []int64{first}, evidence(action), "a retest must never appear as trigger evidence, even for its own parent")
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET action_id=$2 WHERE id=$1", last, wrong)
	require.Zero(t, detail().ActionID)
	require.Empty(t, evidence(wrong))
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET origin='once',action_id=$2 WHERE id=$1", last, action)
	require.Zero(t, detail().ActionID, "an immediate observation cannot cause an action")
	require.Equal(t, []int64{first}, evidence(action))
	readMonitorExec(t, tx, "UPDATE groups SET deleted_at=NOW() WHERE id=$1", m.GroupID)
	require.Empty(t, detail().GroupName)
}

func TestCandyMonitorWorkbenchIncompleteTriggerEvidence(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "pause", 0)
	monitorReadStreak(t, tx, j, j.Config.FailureThreshold)
	var ids []int64
	require.NoError(t, tx.QueryRowContext(t.Context(), `
		SELECT array_agg(id ORDER BY id) FROM candy_monitor_runs WHERE policy_id=$1`, j.PolicyID).Scan(pq.Array(&ids)))
	require.Len(t, ids, j.Config.FailureThreshold)
	action := workbenchAction(t, tx, j, "removed", ids...)
	check := func(admin int64, expected []int64, incomplete bool) {
		t.Helper()
		q := &candySummaryQueryCounter{sqlQueryer: tx}
		page := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, q, admin, candy.MonitorCommand{
			Op: "actions", PolicyID: j.PolicyID, AccountID: j.AccountID, Page: 1, PageSize: 10,
		})
		require.Equal(t, 3, q.calls, "count and page require no extra evidence query")
		require.Len(t, page.Items, 1)
		detail := readMonitorAs[candy.MonitorAction](t, tx, admin, candy.MonitorCommand{Op: "action", ID: action})
		for _, row := range []*candy.MonitorAction{&page.Items[0], detail} {
			require.Equal(t, expected, row.EvidenceRunIDs)
			require.Equal(t, incomplete, row.TriggerEvidenceIncomplete)
			raw, err := json.Marshal(row)
			require.NoError(t, err)
			if incomplete {
				require.Contains(t, string(raw), `"trigger_evidence_incomplete":true`)
			} else {
				require.NotContains(t, string(raw), "trigger_evidence_incomplete")
			}
		}
	}
	check(owner.AdminID, ids, false)
	// A duplicate within one chain must neither invalidate the whole page
	// nor make the same round appear to count twice.
	readMonitorExec(t, tx, "SAVEPOINT repeated_trigger")
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET evidence_run_ids=array_prepend($2::bigint,evidence_run_ids) WHERE id=$1", action, ids[0])
	check(owner.AdminID, ids, true)
	readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT repeated_trigger")
	// The exact cutoff is still visible. More recent links stay in evidence order.
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET finished_at=NOW()-interval '90 days' WHERE id=$1`, ids[0])
	check(owner.AdminID, ids, false)
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET finished_at=finished_at-interval '1 microsecond' WHERE id=$1`, ids[0])
	check(owner.AdminID, ids[1:], true)
	readMonitorExec(t, tx, "SAVEPOINT foreign_takeover")
	readMonitorExec(t, tx, "UPDATE users SET role='user' WHERE id=$1", owner.AdminID)
	check(other.AdminID, []int64{}, false)
	readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT foreign_takeover")
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE policy_id=$1`, j.PolicyID)
	check(owner.AdminID, []int64{}, true)
}

func TestCandyMonitorWorkbenchAbnormal(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	// Two completed full scores, one rejected for a missing model echo.
	rejected := monitorReadRejectedCycle(t, tx, j)
	cmd := candy.MonitorCommand{Op: "runs", Page: 1, PageSize: 10, Status: "abnormal"}
	list := func() *candy.MonitorPage[candy.MonitorRun] {
		return readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, tx, owner.AdminID, cmd)
	}
	rows := list()
	require.Equal(t, 1, rows.Total)
	require.Len(t, rows.Items, 1)
	require.Equal(t, rejected, rows.Items[0].ID)
	require.Equal(t, "unverified_model", rows.Items[0].Reason)
	var passed int64
	require.NoError(t, tx.QueryRowContext(t.Context(), "SELECT min(id) FROM candy_monitor_runs WHERE policy_id=$1", j.PolicyID).Scan(&passed))
	for _, patch := range []string{
		`{"correct":1,"incorrect":1}`, `{"failed":1}`, `{"cancelled":1}`, `{"ungradable":1}`, `{"dispatch_uncertain":1}`,
		`{"calls":1}`, `{"scored":0}`, `{"reason":"duplicate_table"}`,
	} {
		readMonitorExec(t, tx, "SAVEPOINT abnormal")
		readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET result=result||$2::jsonb WHERE id=$1", passed, patch)
		require.Equal(t, 2, list().Total, patch)
		readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT abnormal")
	}
	readMonitorExec(t, tx, "UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE monitor_run_id=$1", passed)
	require.Equal(t, 2, list().Total, "an unlinked score cannot be trusted")
	readMonitorExec(t, tx, `INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
			scheduled_for,window_end,latest_start,retry_at,status,finished_at)
		SELECT $1,$2,'history',1,$3,$4,0,'once',NOW(),NOW(),NOW(),NOW(),s,
			CASE WHEN s='pending' THEN NULL ELSE NOW() END
		FROM unnest(ARRAY['pending','cancelled','failed','expired','skipped']) AS status(s)`,
		j.AdminID, j.PolicyID, j.AccountID, j.GroupID)
	foreign := monitorReadContinuousFixture(t, tx, other.AdminID, m, "none", 0)
	monitorReadStreak(t, tx, foreign, 1)
	wrong := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "none", 0)
	wrongID := monitorReadStreak(t, tx, wrong, 1)
	rows = list()
	require.Equal(t, 6, rows.Total)
	require.Equal(t, wrongID, rows.Items[0].ID)
	require.Equal(t, 1, rows.Items[0].Result.Incorrect)
	cmd.Status = "completed"
	require.Equal(t, 3, list().Total, "original raw status filter is unchanged")
	cmd.Status = "abnormal"
	cmd.Page, cmd.PageSize = 3, 2
	rows = list()
	require.Equal(t, 6, rows.Total)
	require.Len(t, rows.Items, 2)
	require.Equal(t, passed, rows.Items[1].ID)
}

func TestCandyMonitorWorkbenchActionVisibilityAndSync(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, destination, _ := candyMembershipFixture(t)
	source := "生产Main-" + uuid.NewString()
	target := "待观察-" + uuid.NewString()
	readMonitorExec(t, tx, "UPDATE groups SET name=$2 WHERE id=$1", m.GroupID, source)
	readMonitorExec(t, tx, "UPDATE groups SET name=$2 WHERE id=$1", destination, target)
	readMonitorExec(t, tx, "UPDATE accounts SET name='测试-A_8' WHERE id=$1", m.AccountID)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "move", destination)
	action := workbenchAction(t, tx, j, "removed")
	cmd := candy.MonitorCommand{Op: "actions", Page: 1, PageSize: 10, AccountName: "a_8", PolicyName: "OWner", GroupName: "产mai"}
	q := &candySummaryQueryCounter{sqlQueryer: tx}
	list := func(admin int64, status string) *candy.MonitorPage[candy.MonitorAction] {
		c := cmd
		c.Status = status
		return readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, q, admin, c)
	}
	page := list(owner.AdminID, "sync_pending")
	require.Equal(t, 3, q.calls)
	require.Len(t, page.Items, 1)
	row := page.Items[0]
	require.Equal(t, "enabled", row.PolicyState)
	require.Equal(t, "测试-A_8", row.AccountName)
	require.Equal(t, source, row.GroupName)
	require.Equal(t, target, row.TargetGroupName)
	require.NotNil(t, row.TargetAdded)
	require.False(t, *row.TargetAdded)
	require.Equal(t, "synced", row.Sync)
	require.Equal(t, "pending", row.Projection)
	require.Equal(t, 1, list(owner.AdminID, "unresolved").Total)
	require.Zero(t, list(other.AdminID, "").Total)
	readMonitorExec(t, tx, "UPDATE candy_monitor_policies SET state='paused' WHERE id=$1", j.PolicyID)
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET target_added=TRUE WHERE id=$1", action)
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET started_at=NOW()-interval '31 seconds' WHERE action_id=$1", action)
	row = list(owner.AdminID, "sync_pending").Items[0]
	require.Equal(t, "timeout", row.Projection)
	require.Equal(t, "paused", row.PolicyState)
	require.True(t, *row.TargetAdded)
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET confirmed_at=NOW() WHERE action_id=$1", action)
	require.Zero(t, list(owner.AdminID, "sync_pending").Total)
	readMonitorExec(t, tx, "UPDATE candy_monitor_control_sync SET confirmed_at=NULL,action_id=action_id+1 WHERE action_id=$1", action)
	require.Zero(t, list(owner.AdminID, "sync_pending").Total, "superseded cache changes are not pending")
	readMonitorExec(t, tx, "UPDATE users SET role='user' WHERE id=$1", owner.AdminID)
	require.Zero(t, list(other.AdminID, "conflict").Total, "even a partial private policy name cannot be queried")
	cmd.PolicyName = ""
	page = list(other.AdminID, "conflict")
	require.Len(t, page.Items, 1)
	row = page.Items[0]
	require.Empty(t, row.PolicyName)
	require.Empty(t, row.PolicyState)
	require.Nil(t, row.TargetAdded)
	require.Empty(t, row.EvidenceRunIDs)
	require.Empty(t, row.RecoveryRunIDs)
	require.False(t, row.CanRestore)
	require.Equal(t, 1, list(other.AdminID, "unresolved").Total)
	require.Zero(t, list(other.AdminID, "removed").Total)
	readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET state='taken_over' WHERE id=$1", action)
	require.Zero(t, list(other.AdminID, "").Total)
}

func TestCandyMonitorWorkbenchLegacyUnresolved(t *testing.T) {
	owner := candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	action := workbenchAction(t, tx, j, "restored")
	total := func(status string) int {
		return readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, tx, j.AdminID, candy.MonitorCommand{
			Op: "actions", PolicyID: j.PolicyID, Page: 1, PageSize: 10, Status: status,
		}).Total
	}
	require.Zero(t, total("unresolved"))
	require.Zero(t, total("sync_pending"))
	for _, sync := range []string{"pending", "snapshot", "timeout"} {
		readMonitorExec(t, tx, "UPDATE candy_monitor_actions SET sync=$2 WHERE id=$1", action, sync)
		require.Equal(t, 1, total("unresolved"))
		require.Equal(t, 1, total("sync_pending"))
		require.Equal(t, 1, total("restored"))
	}
	readMonitorExec(t, tx, "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", j.AccountID)
	got := readMonitorAs[candy.MonitorAction](t, tx, j.AdminID, candy.MonitorCommand{Op: "action", ID: action})
	require.Empty(t, got.AccountName)
	require.Nil(t, got.TargetAdded)
	require.Equal(t, j.AccountID, got.AccountID)
}
