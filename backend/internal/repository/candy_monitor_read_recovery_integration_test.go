//go:build integration

package repository

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorReadRecoveryRevisionModes(t *testing.T) {
	// Check the SQL projection against the parser for the entire range and
	// noncanonical spellings. No stored value is ever converted to an integer.
	modes := []string{"", "next_pass", "three_passes", "manual", "after_02_passes",
		"after_2_passes\n", "after_+4_passes", "after_9999999999999999999999999_passes"}
	for n := 0; n <= candy.ContinuousMaxThreshold+1; n++ {
		modes = append(modes, "after_"+strconv.Itoa(n)+"_passes")
	}
	rows, err := integrationDB.QueryContext(t.Context(), `
		SELECT mode,COALESCE(`+monitorRevisionRecoveryMode+`,'')
		FROM (SELECT mode,jsonb_build_object('recovery_mode',mode) AS config FROM unnest($1::text[]) AS mode) v`,
		pq.Array(modes))
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	checked := 0
	for rows.Next() {
		var mode, got string
		require.NoError(t, rows.Scan(&mode, &got))
		want := mode
		if mode == "" {
			want = "three_passes"
		} else if mode != "manual" && (candy.MonitorConfig{RecoveryMode: mode}).RecoveryThreshold() == 0 {
			want = ""
		}
		require.Equalf(t, want, got, "revision mode %q", mode)
		checked++
	}
	require.NoError(t, rows.Err())
	require.Equal(t, len(modes), checked)
}

func TestCandyMonitorReadRecoveryPartialCustomChain(t *testing.T) {
	const mode = "after_100_passes"
	f := newContinuousEvidenceFixture(t, "move", true)
	recoveryPolicyRevision(t, f, mode, true)
	// Remain below the recovery threshold but already above both the old
	// three-pass rule and this policy's independent two-failure threshold.
	ids := []int64{f.terminal(3, ""), f.terminal(2, ""), f.terminal(1, ""), f.terminal(0, "")}
	a := readRecoveryAction(t, f)
	require.Equal(t, mode, a.RecoveryMode)
	require.False(t, a.RecoveryUnverified)
	require.Equal(t, ids, a.RecoveryRunIDs)
	require.Equal(t, len(ids), a.Streak)
	require.Equal(t, candy.DecisionNone, a.Decision)
	require.NotNil(t, a.StreakExpiresAt)
	require.False(t, a.CanRestore)
	require.Equal(t, len(ids), readRecoveryTarget(t, f).Streak)
	require.Equal(t, len(ids), readMonitorAccount(t, f.tx, f.job).Streak)
	readRun := func() *candy.MonitorRun {
		return readMonitorAs[candy.MonitorRun](t, f.tx, f.job.AdminID, candy.MonitorCommand{Op: "run", ID: f.job.ID})
	}
	run := readRun()
	require.Equal(t, mode, run.RecoveryMode)
	require.Equal(t, len(ids), run.Streak)
	require.Equal(t, len(ids), run.RecordedStreak)
	require.Equal(t, a.ID, run.ActionID)
	require.Equal(t, 2, run.FailureThreshold)

	f.exec("SAVEPOINT stale_revision")
	f.exec(`UPDATE candy_monitor_revisions SET config=jsonb_set(config,'{recovery_mode}','"three_passes"') WHERE policy_id=$1 AND version=$2`, f.job.PolicyID, f.job.Version)
	stale := readRecoveryAction(t, f)
	require.True(t, stale.RecoveryUnverified)
	require.Empty(t, stale.RecoveryMode)
	require.Zero(t, stale.Streak)
	require.Nil(t, stale.StreakExpiresAt)
	require.Empty(t, stale.RecoveryRunIDs)
	f.exec("ROLLBACK TO SAVEPOINT stale_revision")

	f.exec("SAVEPOINT repeated_progress")
	// Each individual count still fits the range 1..4. The chain 1,3,3,4
	// cannot be an uninterrupted set of four passing retests.
	f.exec("UPDATE candy_monitor_runs SET streak=3 WHERE id=$1", ids[1])
	require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
	f.exec("ROLLBACK TO SAVEPOINT repeated_progress")

	f.exec("SAVEPOINT expired_grant")
	f.exec("UPDATE candy_monitor_actions SET auto_restore_until=NOW()")
	expired := readRecoveryAction(t, f)
	require.Zero(t, expired.Streak)
	require.Nil(t, expired.StreakExpiresAt)
	require.Empty(t, expired.RecoveryRunIDs)
	require.Zero(t, readRecoveryTarget(t, f).Streak)
	require.Zero(t, readRun().Streak)
	f.exec("ROLLBACK TO SAVEPOINT expired_grant")

	require.NoError(t, takeOverContinuousControl(t.Context(), f.tx, a.ID, "manual_override"))
	recoveryPolicyRevision(t, f, "after_2_passes", false)
	closed := readRecoveryAction(t, f)
	require.Equal(t, "taken_over", closed.State)
	require.Equal(t, mode, closed.RecoveryMode)
	require.Empty(t, closed.RecoveryRunIDs)
	require.Nil(t, closed.StreakExpiresAt)
	history := readRun()
	require.Equal(t, mode, history.RecoveryMode)
	require.Equal(t, len(ids), history.RecordedStreak)
	require.Zero(t, history.Streak)
}

func readRecoveryAction(t *testing.T, f *continuousEvidenceFixture) *candy.MonitorAction {
	t.Helper()
	db := &candySummaryQueryCounter{sqlQueryer: f.tx}
	a := readMonitorAs[candy.MonitorAction](t, db, f.job.AdminID, candy.MonitorCommand{Op: "action", ID: f.job.ActionID})
	require.LessOrEqual(t, db.calls, 4, "one detail batch regardless of streak length")
	return a
}

func readRecoveryTarget(t *testing.T, f *continuousEvidenceFixture) candy.MonitorTarget {
	t.Helper()
	db := &candySummaryQueryCounter{sqlQueryer: f.tx}
	p := readMonitorAs[candy.MonitorPolicy](t, db, f.job.AdminID, candy.MonitorCommand{Op: "policy", ID: f.job.PolicyID})
	require.Equal(t, 3, db.calls)
	require.Len(t, p.Targets, 1)
	return p.Targets[0]
}

func TestCandyMonitorRecoveryLinksTargets(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, keep, _ := candyMembershipFixture(t)
	j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "pause", 0)
	foreign := monitorReadFixture(t, tx, other.AdminID, m)
	target := func() candy.MonitorTarget {
		t.Helper()
		page := readMonitorAs[candy.MonitorPage[candy.MonitorPolicy]](t, tx, j.AdminID, candy.MonitorCommand{
			Op: "policies", Page: 1, PageSize: 10, PolicyID: j.PolicyID,
		})
		require.Len(t, page.Items, 1)
		require.Len(t, page.Items[0].Targets, 1)
		return page.Items[0].Targets[0]
	}
	require.Empty(t, target().LastAttemptOrigin)
	scheduled := monitorReadStreak(t, tx, j, 1)
	require.Equal(t, "scheduled", target().LastAttemptOrigin)
	open := func(admin, policy, group int64, state string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, tx.QueryRowContext(t.Context(), `INSERT INTO candy_monitor_actions
			(admin_id,policy_id,policy_name,account_id,group_id,account_generation,group_generation,
			 state,sync,original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind)
			VALUES($1,$2,'private marker',$3,$4,1,1,$5,'synced',1,NOW(),'{}','{}','pause') RETURNING id`,
			admin, policy, m.AccountID, group, state).Scan(&id))
		return id
	}
	history := open(j.AdminID, j.PolicyID, m.GroupID, "restored")
	open(j.AdminID, j.PolicyID, keep, "taken_over")
	hidden := open(foreign.AdminID, foreign.PolicyID, m.GroupID, "taken_over")
	require.Equal(t, history, target().ActionID)
	require.Equal(t, "restored", target().Membership)
	readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET action_id=$1 WHERE policy_id=$2", hidden, j.PolicyID)
	require.Zero(t, target().ActionID)
	openID := open(j.AdminID, j.PolicyID, m.GroupID, "conflict")
	readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET action_id=$1 WHERE policy_id=$2", openID, j.PolicyID)
	open(j.AdminID, j.PolicyID, m.GroupID, "restored")
	require.Equal(t, openID, target().ActionID)
	require.Equal(t, "conflict", target().Membership)
	// The status of a disposition alone never turns its triggering
	// scheduled failure into a successful retest of this action.
	require.Equal(t, "scheduled", target().LastAttemptOrigin)
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET origin='retest',action_id=$1 WHERE id=$2", history, scheduled)
	require.Empty(t, target().LastAttemptOrigin)
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET action_id=$1 WHERE id=$2", openID, scheduled)
	require.Equal(t, "retest", target().LastAttemptOrigin)
	readMonitorExec(t, tx, "UPDATE candy_evaluation_reports SET admin_id=$1 WHERE monitor_run_id=$2", other.AdminID, scheduled)
	require.Empty(t, target().LastAttemptOrigin)
	readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE id=$1", scheduled)
	require.Nil(t, target().LastAttempt)
	require.Empty(t, target().LastAttemptOrigin)
}

func TestCandyMonitorRecoveryLinksLive(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", true)
	// Include a prior success that was interrupted by a technical issue.
	// Only the two current retests may be linked.
	f.terminal(3, "")
	f.terminal(2, "rate_limited")
	ids := []int64{f.terminal(1, ""), f.terminal(0, "")}
	a := readRecoveryAction(t, f)
	require.Equal(t, "removed", a.State)
	require.Equal(t, 2, a.Streak)
	require.Equal(t, ids, a.RecoveryRunIDs)
	require.False(t, a.CanRestore)
	target := readRecoveryTarget(t, f)
	require.Equal(t, a.ID, target.ActionID)
	require.Equal(t, "retest", target.LastAttemptOrigin)
	require.Equal(t, ids[1], target.LastAttempt.RunID)
	require.NotNil(t, a.StreakExpiresAt)
	expires := target.LastAttempt.At.Add(time.Duration(f.job.Config.IntervalSeconds) * time.Second)
	require.True(t, a.StreakExpiresAt.Equal(expires))

	// The list must not expand restoration evidence per row.
	db := &candySummaryQueryCounter{sqlQueryer: f.tx}
	page := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, db, workerOwner,
		candy.MonitorCommand{Op: "actions", Page: 1, PageSize: 100})
	require.Equal(t, 3, db.calls)
	require.Len(t, page.Items, 1)
	require.Empty(t, page.Items[0].RecoveryRunIDs)
	require.Equal(t, a.StreakExpiresAt, page.Items[0].StreakExpiresAt)
	raw, err := json.Marshal(page.Items[0])
	require.NoError(t, err)
	require.Contains(t, string(raw), `"streak_expires_at":"`+expires.UTC().Format(time.RFC3339Nano)+`"`)

	for name, statement := range map[string]string{
		"disabled":           "UPDATE candy_monitor_settings SET enabled=false",
		"operator takeover":  "UPDATE candy_monitor_targets SET manual_override=true",
		"generation changed": "UPDATE accounts SET priority=priority+1",
		"another cycle":      "UPDATE candy_monitor_targets SET sequence=sequence+1",
		"proof expired":      `UPDATE candy_monitor_targets SET evidence=jsonb_set(evidence,'{expires_at}',to_jsonb(NOW()))`,
		"streak mismatch":    `UPDATE candy_monitor_actions SET streak=1`,
		"sync pending":       `UPDATE candy_monitor_actions SET sync='pending'`,
		"missing head":       `UPDATE candy_monitor_targets SET evidence=evidence-'run_ids'`,
	} {
		t.Run(name, func(t *testing.T) {
			readMonitorExec(t, f.tx, "SAVEPOINT invalid_current")
			defer readMonitorExec(t, f.tx, "ROLLBACK TO SAVEPOINT invalid_current")
			readMonitorExec(t, f.tx, statement)
			inactive := readRecoveryAction(t, f)
			require.Zero(t, inactive.Streak)
			require.Nil(t, inactive.StreakExpiresAt)
			require.Empty(t, inactive.RecoveryRunIDs)
		})
	}
	t.Run("orphaned disposition", func(t *testing.T) {
		readMonitorExec(t, f.tx, "SAVEPOINT lost_owner")
		defer readMonitorExec(t, f.tx, "ROLLBACK TO SAVEPOINT lost_owner")
		cmd := candy.MonitorCommand{Op: "action", ID: a.ID}
		_, err := readMonitor(t.Context(), f.tx, workerOther, cmd)
		require.ErrorIs(t, err, candy.ErrNotFound)
		readMonitorExec(t, f.tx, "UPDATE users SET role='user' WHERE id=$1", workerOwner)
		orphan := readMonitorAs[candy.MonitorAction](t, f.tx, workerOther, cmd)
		require.Equal(t, "conflict", orphan.State)
		require.Nil(t, orphan.StreakExpiresAt)
		require.Empty(t, orphan.RecoveryRunIDs)
		require.Empty(t, orphan.EvidenceRunIDs)
		require.Empty(t, orphan.Events)
	})
	require.NoError(t, takeOverContinuousControl(t.Context(), f.tx, a.ID, "manual_override"))
	taken := readRecoveryTarget(t, f)
	require.Equal(t, "taken_over", taken.Membership)
	require.Equal(t, a.ID, taken.ActionID)
	require.Equal(t, "retest", taken.LastAttemptOrigin)
	closed := readRecoveryAction(t, f)
	require.Empty(t, closed.RecoveryRunIDs)
	require.Nil(t, closed.StreakExpiresAt)
}

func TestCandyMonitorRecoveryLinksRestored(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "move", true)
	ids := []int64{f.terminal(2, ""), f.terminal(1, ""), f.terminal(0, "")}
	require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
	check := f.preflight()
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, check))
	// The actual restore writer cleared the live proof and retained separate
	// failure evidence. The detail must use the restore event in this case.
	a := readRecoveryAction(t, f)
	require.Equal(t, "restored", a.State)
	require.Zero(t, a.Streak)
	require.Nil(t, a.StreakExpiresAt)
	raw, err := json.Marshal(a)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "streak_expires_at")
	require.Equal(t, ids, a.RecoveryRunIDs)
	require.NotEqual(t, a.EvidenceRunIDs, a.RecoveryRunIDs)
	target := readRecoveryTarget(t, f)
	require.Equal(t, a.ID, target.ActionID)
	require.Equal(t, "restored", target.Membership)
	require.Equal(t, "retest", target.LastAttemptOrigin)

	// A later policy edit and the 100-event display cap must not retarget
	// a stored restoration or expose the private event payload.
	f.exec(`UPDATE candy_monitor_policies SET version=version+1,config=jsonb_set(config,'{interval_seconds}','60')`)
	f.exec(`UPDATE candy_monitor_events SET detail=detail||'{"secret":"private marker"}' WHERE kind='restored'`)
	f.exec(`INSERT INTO candy_monitor_events(admin_id,policy_id,account_id,action_id,kind)
	   SELECT $1,$2,$3,$4,'synced' FROM generate_series(1,110)`, workerOwner, f.job.PolicyID, f.job.AccountID, a.ID)
	reloaded := readRecoveryAction(t, f)
	require.Len(t, reloaded.Events, 100)
	require.Equal(t, ids, reloaded.RecoveryRunIDs)
	for name, statement := range map[string]string{
		"missing event":         `DELETE FROM candy_monitor_events WHERE kind='restored'`,
		"foreign event":         `UPDATE candy_monitor_events SET admin_id=52 WHERE kind='restored'`,
		"other event account":   `UPDATE candy_monitor_events SET account_id=account_id+1 WHERE kind='restored'`,
		"other event action":    `UPDATE candy_monitor_events SET action_id=action_id+1 WHERE kind='restored'`,
		"stale event revision":  `UPDATE candy_monitor_events SET detail=jsonb_set(detail,'{revision}','2') WHERE kind='restored'`,
		"malformed array":       `UPDATE candy_monitor_events SET detail=jsonb_set(detail,'{evidence_run_ids}','{}') WHERE kind='restored'`,
		"oversized ID":          `UPDATE candy_monitor_events SET detail=jsonb_set(detail,'{evidence_run_ids,1}','9223372036854775808') WHERE kind='restored'`,
		"duplicate ID":          `UPDATE candy_monitor_events SET detail=jsonb_set(detail,'{evidence_run_ids,1}',detail#>'{evidence_run_ids,0}') WHERE kind='restored'`,
		"wrong last event":      `UPDATE candy_monitor_events SET run_id=run_id-1 WHERE kind='restored'`,
		"too old event":         `UPDATE candy_monitor_events SET created_at=NOW()-interval '91 days' WHERE kind='restored'`,
		"deleted account":       `UPDATE accounts SET deleted_at=NOW()`,
		"foreign policy":        `UPDATE candy_monitor_policies SET admin_id=52`,
		"missing middle report": `UPDATE candy_monitor_runs SET report_id=NULL WHERE id=$1`,
		"other run owner":       `UPDATE candy_monitor_runs SET admin_id=52 WHERE id=$1`,
		"other run account":     `UPDATE candy_monitor_runs SET account_id=account_id+1 WHERE id=$1`,
		"other run group":       `UPDATE candy_monitor_runs SET group_id=group_id+1 WHERE id=$1`,
		"other run action":      `UPDATE candy_monitor_runs SET action_id=action_id+1 WHERE id=$1`,
		"other revision":        `UPDATE candy_monitor_runs SET version=version+1 WHERE id=$1`,
		"other origin":          `UPDATE candy_monitor_runs SET origin='once' WHERE id=$1`,
		"missing period":        `UPDATE candy_monitor_runs SET sequence=sequence+10 WHERE id=$1`,
		"expired run":           `UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE id=$1`,
		"cached run mismatch":   `UPDATE candy_monitor_runs SET result=jsonb_set(result,'{run_id}','0') WHERE id=$1`,
		"mismatched report":     `UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE monitor_run_id=$1`,
		"expired report":        `UPDATE candy_evaluation_reports SET created_at=NOW()-interval '91 days' WHERE monitor_run_id=$1`,
		"foreign report":        `UPDATE candy_evaluation_reports SET admin_id=52 WHERE monitor_run_id=$1`,
		"unverified model":      `UPDATE candy_evaluation_rounds SET model='other' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
		"incorrect grade":       `UPDATE candy_evaluation_rounds SET status='incorrect',answer='0' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`,
	} {
		t.Run(name, func(t *testing.T) {
			readMonitorExec(t, f.tx, "SAVEPOINT broken_history")
			defer readMonitorExec(t, f.tx, "ROLLBACK TO SAVEPOINT broken_history")
			if strings.Contains(statement, "$1") {
				readMonitorExec(t, f.tx, statement, ids[1])
			} else {
				readMonitorExec(t, f.tx, statement)
			}
			require.Empty(t, readRecoveryAction(t, f).RecoveryRunIDs)
		})
	}
	require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
}
