//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func recoveryPolicyRevision(t *testing.T, f *continuousEvidenceFixture, mode string, enabled bool) {
	t.Helper()
	j := &f.job
	j.Config.RecoveryMode = mode
	cmd := candy.MonitorCommand{ID: j.PolicyID, Version: j.Version, Config: j.Config, Start: enabled}
	plan := service.CandyMonitorPlan{Mode: j.RunMode, Config: j.Config, Start: enabled, Preview: &candy.MonitorPreview{Config: j.Config}}
	id, err := saveContinuousPolicy(t.Context(), f.tx, j.AdminID, cmd, plan, f.site, j.GroupID)
	require.NoError(t, err)
	require.Equal(t, j.PolicyID, id)
	j.Version++
}

func TestCandyContinuousRecoveryModeHistory(t *testing.T) {
	for _, tc := range []struct {
		kind, mode, want string
		count            int
	}{
		{"move", "next_pass", "next_pass", 1},
		{"move", "after_2_passes", "after_2_passes", 2},
		{"pause", "after_5_passes", "after_5_passes", 5},
		{"pause", "three_passes", "three_passes", 3},
		{"pause", "", "three_passes", 3},
	} {
		t.Run(tc.kind+"_"+tc.mode, func(t *testing.T) {
			ctx := t.Context()
			f := newContinuousEvidenceFixture(t, tc.kind, true)
			if tc.mode != "" {
				recoveryPolicyRevision(t, f, tc.mode, true)
			}
			f.terminal(tc.count, "timeout")
			a := readRecoveryAction(t, f)
			require.Equal(t, tc.want, a.RecoveryMode)
			require.Zero(t, a.Streak)
			require.Nil(t, a.StreakExpiresAt)
			require.Empty(t, a.RecoveryRunIDs)
			var ids []int64
			for i := tc.count - 1; i >= 0; i-- {
				ids = append(ids, f.terminal(i, ""))
				f.check("SELECT streak=$1 AND (decision='none')=$2 FROM candy_monitor_actions", len(ids), i > 0)
			}
			a = readRecoveryAction(t, f)
			require.Equal(t, ids, a.RecoveryRunIDs)
			require.Equal(t, candy.DecisionSuggestRestore, a.Decision)
			require.Equal(t, "removed", a.State)
			require.Equal(t, "synced", a.Sync)
			require.Equal(t, "enabled", a.PolicyState)
			require.False(t, a.PolicyDeleted)
			require.Equal(t, tc.kind, a.ControlKind)
			require.Equal(t, tc.want, a.RecoveryMode)
			require.Equal(t, tc.count, a.Streak)
			require.NotNil(t, a.StreakExpiresAt)
			check := f.preflight()
			require.NoError(t, continuousDecision(ctx, f.tx, f.job, f.site, check))
			f.check("SELECT schedulable FROM accounts WHERE id=$1", f.job.AccountID)
			f.check("SELECT EXISTS(SELECT 1 FROM account_groups WHERE group_id=$1 AND account_id=$2)", f.job.GroupID, f.job.AccountID)
			require.ErrorIs(t, continuousDecision(ctx, f.tx, f.job, f.site, check), candy.ErrConflict)
			// The new revision and its deletion must leave the old event,
			// recovery mode and evidence addressable but not the policy link.
			recoveryPolicyRevision(t, f, "manual", false)
			f.exec("UPDATE candy_monitor_control_sync SET confirmed_at=NOW()")
			require.NoError(t, deleteCandyPolicy(ctx, f.tx, f.job.AdminID, candy.MonitorCommand{
				ID: f.job.PolicyID, Version: f.job.Version,
			}))
			a = readRecoveryAction(t, f)
			require.Equal(t, "restored", a.State)
			require.Equal(t, tc.want, a.RecoveryMode)
			require.Nil(t, a.StreakExpiresAt)
			require.True(t, a.PolicyDeleted)
			require.Empty(t, a.PolicyState)
			require.Equal(t, ids, a.RecoveryRunIDs)
			page := readMonitorAs[candy.MonitorPage[candy.MonitorAction]](t, f.tx, f.job.AdminID,
				candy.MonitorCommand{Op: "actions", Page: 1, PageSize: 10})
			require.Len(t, page.Items, 1)
			require.Equal(t, tc.want, page.Items[0].RecoveryMode)
			require.True(t, page.Items[0].PolicyDeleted)
			require.Empty(t, page.Items[0].RecoveryRunIDs)
			f.exec(`UPDATE candy_monitor_events SET detail=jsonb_set(detail,'{revision}','9223372036854775808')
				WHERE kind='restored'`)
			a = readRecoveryAction(t, f)
			require.Empty(t, a.RecoveryMode)
			require.Empty(t, a.RecoveryRunIDs)
		})
	}
}

func TestCandyContinuousRecoveryCustomProgress(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "move", true)
	recoveryPolicyRevision(t, f, "after_5_passes", true)
	var ids []int64
	for n := 3; n >= 0; n-- {
		ids = append(ids, f.terminal(n, ""))
	}
	a := readRecoveryAction(t, f)
	require.Equal(t, "after_5_passes", a.RecoveryMode)
	require.Equal(t, 4, a.Streak)
	require.NotNil(t, a.StreakExpiresAt)
	require.Equal(t, ids, a.RecoveryRunIDs)
	require.Equal(t, candy.DecisionNone, a.Decision)
	target := readRecoveryTarget(t, f)
	require.Equal(t, a.Streak, target.Streak)
	require.Equal(t, candy.DecisionNone, target.Decision)
	check := f.preflight()
	require.ErrorIs(t, continuousDecision(t.Context(), f.tx, f.job, f.site, check), candy.ErrConflict)
	require.ErrorIs(t, applyContinuousControl(t.Context(), f.tx, f.job, ids, f.site.AsOf), candy.ErrConflict)
	// Four passes fit this shorter rule, but the locked revision requires five.
	shorter := f.job
	shorter.Config.RecoveryMode = "after_4_passes"
	require.True(t, validContinuousControl(shorter, ids))
	require.ErrorIs(t, continuousDecision(t.Context(), f.tx, shorter, f.site, check), candy.ErrConflict)
	require.ErrorIs(t, applyContinuousControl(t.Context(), f.tx, shorter, ids, f.site.AsOf), candy.ErrConflict)
	f.check("SELECT state='removed' AND streak=4 FROM candy_monitor_actions")
	f.check("SELECT NOT EXISTS (SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)", f.job.AccountID, f.job.GroupID)
}

func TestCandyContinuousRecoveryCustomReplay(t *testing.T) {
	ctx := t.Context()
	f := newContinuousEvidenceFixture(t, "pause", true)
	recoveryPolicyRevision(t, f, "after_5_passes", true)
	// The first decision was delayed by a tick. The newest five passes
	// retain the original recorded counts 2, 3, 4, 5, 5.
	f.terminal(5, "")
	var ids []int64
	for n := 4; n >= 0; n-- {
		ids = append(ids, f.terminal(n, ""))
	}
	require.Equal(t, ids, readRecoveryAction(t, f).RecoveryRunIDs)
	j := f.job
	check := f.preflight()
	f.exec("SAVEPOINT before_recovery")
	f.exec("UPDATE candy_monitor_actions SET auto_restore_until=NOW()-interval '1 minute'")
	require.ErrorIs(t, continuousDecision(ctx, f.tx, j, f.site, check), candy.ErrConflict)
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", j.AccountID)
	f.exec("ROLLBACK TO SAVEPOINT before_recovery")

	// A discarded revision's proof cannot resume a manual-only policy.
	recoveryPolicyRevision(t, f, "manual", true)
	require.ErrorIs(t, continuousDecision(ctx, f.tx, j, f.site, check), candy.ErrConflict)
	require.ErrorIs(t, applyContinuousControl(ctx, f.tx, j, ids, f.site.AsOf), candy.ErrConflict)
	f.check("SELECT state='removed' AND auto_restore_until IS NULL AND streak=0 FROM candy_monitor_actions")
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", j.AccountID)
	f.exec("ROLLBACK TO SAVEPOINT before_recovery")
	f.job = j

	// Repeating three instead of advancing to four would meet the old
	// per-row bounds, despite breaking the sequence.
	f.exec("UPDATE candy_monitor_runs SET streak=3 WHERE id=$1", ids[2])
	check = f.preflight()
	require.NoError(t, continuousDecision(ctx, f.tx, j, f.site, check))
	f.check("SELECT state='removed' AND reason='invalidated' FROM candy_monitor_actions")
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", j.AccountID)
	f.exec("ROLLBACK TO SAVEPOINT before_recovery")

	check = f.preflight()
	require.NoError(t, continuousDecision(ctx, f.tx, j, f.site, check))
	f.check("SELECT schedulable FROM accounts WHERE id=$1", j.AccountID)
	a := readRecoveryAction(t, f)
	require.Equal(t, "restored", a.State)
	require.Equal(t, ids, a.RecoveryRunIDs)
}

func TestCandyContinuousRecoveryManualRetests(t *testing.T) {
	ctx := t.Context()
	f := newContinuousEvidenceFixture(t, "pause", true)
	recoveryPolicyRevision(t, f, "next_pass", true)
	// The recommendation must still be live when the operator changes the
	// policy. terminal(0) finishes two seconds before this transaction's NOW.
	id := f.terminal(0, "")
	old, check := f.job, f.preflight()
	a := readRecoveryAction(t, f)
	require.Equal(t, candy.DecisionSuggestRestore, a.Decision)
	require.Equal(t, []int64{id}, a.RecoveryRunIDs)
	// Apply the exact same proof first with its authorization intact.
	f.exec("SAVEPOINT authorized")
	require.NoError(t, continuousDecision(ctx, f.tx, old, f.site, check))
	a = readRecoveryAction(t, f)
	require.Equal(t, "restored", a.State)
	require.Equal(t, "next_pass", a.RecoveryMode)
	require.Equal(t, []int64{id}, a.RecoveryRunIDs)
	f.check("SELECT schedulable FROM accounts WHERE id=$1", old.AccountID)
	f.exec("ROLLBACK TO SAVEPOINT authorized")

	recoveryPolicyRevision(t, f, "manual", true)
	require.ErrorIs(t, continuousDecision(ctx, f.tx, old, f.site, check), candy.ErrConflict)
	f.check("SELECT retest_until>NOW() AND auto_restore_until IS NULL FROM candy_monitor_actions")
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", old.AccountID)
	a = readRecoveryAction(t, f)
	require.Equal(t, "removed", a.State)
	require.Equal(t, "manual", a.RecoveryMode)
	require.Equal(t, candy.DecisionNone, a.Decision)
	require.Empty(t, a.RecoveryRunIDs)
}

func TestCandyContinuousRecoveryManualRetestHistory(t *testing.T) {
	ctx := t.Context()
	// Use a separate clock for four full periods of manual-only retests.
	f := newContinuousEvidenceFixture(t, "pause", true)
	recoveryPolicyRevision(t, f, "manual", true)
	for n := 3; n >= 0; n-- {
		f.terminal(n, "")
	}
	check := f.preflight()
	require.NoError(t, continuousDecision(ctx, f.tx, f.job, f.site, check))
	require.ErrorIs(t, applyContinuousControl(ctx, f.tx, f.job, nil, f.site.AsOf), candy.ErrConflict)
	a := readRecoveryAction(t, f)
	require.Equal(t, "removed", a.State)
	require.Equal(t, "manual", a.RecoveryMode)
	require.Zero(t, a.Streak)
	require.Nil(t, a.StreakExpiresAt)
	require.Equal(t, candy.DecisionNone, a.Decision)
	require.Empty(t, a.RecoveryRunIDs)
	target := readRecoveryTarget(t, f)
	require.NotNil(t, target.NextDue)
	require.NotNil(t, target.LastValid)
	require.Equal(t, f.job.ID, target.LastValid.RunID)
	require.Equal(t, 1, target.LastValid.Correct)
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", f.job.AccountID)
	recoveryPolicyRevision(t, f, "manual", false)
	require.Equal(t, "manual", readRecoveryAction(t, f).RecoveryMode)
	require.Nil(t, readRecoveryTarget(t, f).NextDue)
	f.exec("SAVEPOINT orphan")
	f.exec("UPDATE users SET role='user' WHERE id=$1", f.job.AdminID)
	other := readMonitorAs[candy.MonitorAction](t, f.tx, workerOther, candy.MonitorCommand{Op: "action", ID: a.ID})
	require.Empty(t, other.RecoveryMode)
	require.Empty(t, other.RecoveryRunIDs)
	require.Empty(t, other.Events)
	f.exec("ROLLBACK TO SAVEPOINT orphan")
	require.NoError(t, takeOverContinuousControl(ctx, f.tx, a.ID, "manual_override"))
	recoveryPolicyRevision(t, f, "next_pass", true)
	a = readRecoveryAction(t, f)
	require.Equal(t, "taken_over", a.State)
	require.Equal(t, "manual", a.RecoveryMode)
	require.Empty(t, a.RecoveryRunIDs)
	f.check("SELECT NOT schedulable FROM accounts WHERE id=$1", f.job.AccountID)
}
