//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousSnapshotRechecksOptionalBindings(t *testing.T) {
	for _, kind := range []string{"move", "pause"} {
		for _, retest := range []bool{false, true} {
			name := kind + "/scheduled"
			if retest {
				name = kind + "/retest"
			}
			t.Run(name, func(t *testing.T) {
				f := newContinuousEvidenceFixture(t, kind, retest)
				f.terminal(0, "")
				check := f.preflight()
				require.NoError(t, readContinuousMembership(t.Context(), f.tx, f.job, nil))
				require.Equal(t, kind != "move" || !retest, check.Bound)
				reject := func(query string, args ...any) {
					t.Helper()
					f.exec("SAVEPOINT before_change")
					f.exec(query, args...)
					_, err := continuousSnapshot(t.Context(), f.tx, f.job)
					require.ErrorIs(t, err, candy.ErrConflict, query)
					require.ErrorIs(t, readContinuousMembership(t.Context(), f.tx, f.job, nil), candy.ErrConflict, query)
					f.exec("ROLLBACK TO SAVEPOINT before_change")
					f.exec("RELEASE SAVEPOINT before_change")
					require.Equal(t, check.Capacity.GroupGenerations, f.preflight().Capacity.GroupGenerations)
				}
				reject("UPDATE groups SET status='disabled' WHERE id=$1", f.job.GroupID)
				reject("UPDATE candy_monitor_targets SET manual_override=true")
				reject("UPDATE candy_monitor_membership_versions SET generation=generation+1 WHERE kind='account' AND object_id=$1", f.job.AccountID)
				reject("UPDATE candy_monitor_revisions SET run_mode='shared'")
				reject("UPDATE candy_monitor_revisions SET config=config || '{\"model\":\"other\"}'")
				reject("DELETE FROM candy_monitor_revisions")
				if kind == "move" {
					reject("UPDATE groups SET status='disabled' WHERE id=$1", f.job.Config.TargetGroupID)
				}
				if retest {
					reject("UPDATE candy_monitor_actions SET retest_until=clock_timestamp()-interval '1 second'")
					reject("UPDATE candy_monitor_actions SET auto_restore_until=NULL")
					reject("UPDATE candy_monitor_actions SET admin_id=$1", workerOther)
					reject("UPDATE candy_monitor_actions SET account_generation=account_generation+1")
				}
			})
		}
	}
}

func TestCandyMonitorHeartbeatLiveGenerations(t *testing.T) {
	for _, mode := range []string{"legacy", "continuous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f, j := newCandyHeartbeatFixture(t, mode)
			alive := func() {
				t.Helper()
				require.NoError(t, f.first.Heartbeat(ctx, j, false))
				require.NoError(t, f.second.Heartbeat(ctx, j, true))
			}
			reject := func() {
				t.Helper()
				require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
				require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
			}
			alive()
			// A different member changing the group revokes legacy snapshots
			// but must not invalidate a continuous target's own membership.
			f.exec("UPDATE candy_monitor_membership_versions SET generation=generation+1 WHERE kind='group' AND object_id=$1", j.GroupID)
			if mode == "legacy" {
				reject()
			} else {
				alive()
			}
			f.exec("UPDATE candy_monitor_membership_versions SET generation=generation-1 WHERE kind='group' AND object_id=$1", j.GroupID)
			alive()
			f.exec("UPDATE candy_monitor_membership_versions SET generation=generation+1 WHERE kind='account' AND object_id=$1", j.AccountID)
			reject()

			if mode == "continuous" {
				f.exec("UPDATE candy_monitor_membership_versions SET generation=generation-1 WHERE kind='account' AND object_id=$1", j.AccountID)
				alive()
				f.exec("UPDATE candy_monitor_revisions SET run_mode='shared' WHERE policy_id=$1", j.PolicyID)
				reject()
				f.exec("UPDATE candy_monitor_revisions SET run_mode='standard' WHERE policy_id=$1", j.PolicyID)
				alive()
			}

			// An old record without a version row denotes generation zero.
			f.exec("DELETE FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=$1", j.AccountID)
			f.exec("UPDATE candy_monitor_targets SET account_generation=1 WHERE policy_id=$1", j.PolicyID)
			reject()
			f.exec("UPDATE candy_monitor_targets SET account_generation=0 WHERE policy_id=$1", j.PolicyID)
			alive()
			if mode == "continuous" {
				f.exec("DELETE FROM candy_monitor_revisions WHERE policy_id=$1", j.PolicyID)
				reject()
			}
		})
	}
}

// Neither an existing group nor a matching generation proves the binding.
// Give a different account that binding and keep the original account in a
// different group. The live pair must still be verified at every gate.
func TestCandyContinuousMembershipRequiresExactSource(t *testing.T) {
	ctx := t.Context()
	f, j := newCandyHeartbeatFixture(t, "continuous")
	require.NoError(t, f.first.Heartbeat(ctx, j, false))
	f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'other','openai','apikey')", j.AccountID+1)
	f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'other','openai')", j.GroupID+1)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2),($3,$4)",
		j.AccountID, j.GroupID+1, j.AccountID+1, j.GroupID)
	f.exec("DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", j.AccountID, j.GroupID)
	f.exec(`UPDATE candy_monitor_targets t SET account_generation=v.generation
		FROM candy_monitor_membership_versions v WHERE v.kind='account' AND v.object_id=t.account_id
		AND t.policy_id=$1 AND t.account_id=$2`, j.PolicyID, j.AccountID)
	_, err := continuousSnapshot(ctx, f.db, j)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.ErrorIs(t, readContinuousMembership(ctx, f.db, j, nil), candy.ErrConflict)
	require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
}

// A job can select a smaller statement but cannot establish its own origin,
// lack of an action, or absence of a destination requirement.
func TestCandyContinuousHeartbeatScheduledMembership(t *testing.T) {
	for _, kind := range []string{"none", "pause"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := newCandyWorkerFixture(t)
			cfg := continuousEvidenceJob(1, kind, 1, false).Config
			f.policy = f.apply(f.continuousPreview(cfg, true))
			f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
				control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
			jobs, err := f.first.Due(ctx, 8)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			j := f.continuousClaim(jobs[0], cfg.Model)
			reject := func() {
				t.Helper()
				require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
				require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
				_, err := continuousSnapshot(ctx, f.db, j)
				require.ErrorIs(t, err, candy.ErrConflict)
				require.ErrorIs(t, readContinuousMembership(ctx, f.db, j, nil), candy.ErrConflict)
			}
			f.exec("UPDATE candy_monitor_runs SET origin='retest' WHERE id=$1", j.ID)
			reject()
			f.exec("UPDATE candy_monitor_runs SET origin='scheduled' WHERE id=$1", j.ID)
			require.NoError(t, f.first.Heartbeat(ctx, j, false))
			// Give both target and run the same invalid action. Checking just
			// that their action IDs match cannot identify a scheduled check.
			f.exec("UPDATE candy_monitor_runs SET action_id=95 WHERE id=$1", j.ID)
			f.exec("UPDATE candy_monitor_targets SET action_id=95 WHERE policy_id=$1", j.PolicyID)
			reject()
			f.exec("UPDATE candy_monitor_runs SET action_id=NULL WHERE id=$1", j.ID)
			f.exec("UPDATE candy_monitor_targets SET action_id=NULL WHERE policy_id=$1", j.PolicyID)
			require.NoError(t, f.first.Heartbeat(ctx, j, false))
			// A stale worker snapshot must not turn a move with a missing
			// destination into an ordinary scheduled check.
			f.exec(`UPDATE candy_monitor_policies SET config=config || '{"failure_action":"move","target_group_id":999}' WHERE id=$1`, j.PolicyID)
			f.exec(`UPDATE candy_monitor_revisions SET config=config || '{"failure_action":"move","target_group_id":999}' WHERE policy_id=$1`, j.PolicyID)
			reject()
		})
	}
}
