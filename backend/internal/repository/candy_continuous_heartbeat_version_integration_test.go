//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousHeartbeatDispatchGroupVersions(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		destination  bool
	}{
		{"source", "pause", false},
		{"move source", "move", false},
		{"move destination", "move", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newCandyWorkerFixture(t)
			cfg := continuousEvidenceJob(1, tc.action, 1, false).Config
			if tc.action == "move" {
				// Distinct generations, with the destination sorting before the source.
				cfg.TargetGroupID = workerGroup - 1
				f.exec("INSERT INTO groups(id,name,platform,require_privacy_set) VALUES($1,'destination','openai',true)", cfg.TargetGroupID)
				f.exec("UPDATE groups SET require_privacy_set=false WHERE id=$1", cfg.TargetGroupID)
			}
			f.policy = f.apply(f.continuousPreview(cfg, true))
			f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
                control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
			jobs, err := f.first.Due(ctx, 8)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			j := f.continuousClaim(jobs[0], cfg.Model)
			repo := f.first.(*candyMonitorRepository)
			check, err := repo.ContinuousCheck(ctx, j)
			require.NoError(t, err)
			held := check.Capacity
			held.Allowed, held.UpstreamModel = true, cfg.Model
			want := map[int64]int64{cfg.GroupID: 0}
			if tc.action == "move" {
				want[cfg.TargetGroupID] = 1
			}
			require.Equal(t, want, held.GroupGenerations)
			require.NoError(t, repo.heartbeat(ctx, j, false, held))

			// Unrelated members advance generation but not config_generation.
			group := cfg.GroupID
			if tc.destination {
				group = cfg.TargetGroupID
			}
			f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'new','openai','apikey')", f.account+1)
			f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account+1, group)
			require.NoError(t, repo.heartbeat(ctx, j, false, held))

			// Between ArmDispatch and the final send, both groups are still
			// active and the held account retains its exact original bindings.
			if tc.destination {
				f.exec("UPDATE groups SET require_privacy_set=true WHERE id=$1", group)
			} else {
				f.exec("UPDATE groups SET require_oauth_only=true WHERE id=$1", group)
			}
			require.NoError(t, f.second.Heartbeat(ctx, j, false), "a preflight heartbeat has no pinned group configuration")
			require.NoError(t, f.second.Heartbeat(ctx, j, true), "ordinary lease renewal must still work")
			require.ErrorIs(t, repo.heartbeat(ctx, j, false, held), candy.ErrCancelled)
		})
	}
}

func TestCandyMonitorHeartbeatLegacyStillPinsMembership(t *testing.T) {
	ctx := t.Context()
	f, j := newCandyHeartbeatFixture(t, "legacy")
	repo := f.first.(*candyMonitorRepository)
	held := f.check().Capacity
	require.NoError(t, repo.heartbeat(ctx, j, false, held))
	f.exec("UPDATE candy_monitor_membership_versions SET generation=generation+1 WHERE kind='group' AND object_id=$1", j.GroupID)
	require.ErrorIs(t, repo.heartbeat(ctx, j, false, held), candy.ErrCancelled)
}

func TestCandyMonitorHeartbeatRequiresMatchingPolicyKind(t *testing.T) {
	for _, mode := range []string{"legacy", "continuous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f, j := newCandyHeartbeatFixture(t, mode)
			stale := j
			if mode == "legacy" {
				stale.Config.IntervalSeconds = 120
			} else {
				stale.Config.IntervalSeconds = 0
			}
			require.ErrorIs(t, f.first.Heartbeat(ctx, stale, false), candy.ErrCancelled)
			require.ErrorIs(t, f.second.Heartbeat(ctx, stale, true), candy.ErrConflict)
			require.NoError(t, f.first.Heartbeat(ctx, j, false))
			require.NoError(t, f.second.Heartbeat(ctx, j, true))
		})
	}
}

func TestCandyMonitorHeartbeatRequiresLiveAdministrator(t *testing.T) {
	for _, mode := range []string{"legacy", "continuous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f, j := newCandyHeartbeatFixture(t, mode)
			for _, change := range []string{"role='user'", "status='disabled'", "deleted_at=clock_timestamp()"} {
				require.NoError(t, f.first.Heartbeat(ctx, j, false))
				f.exec("UPDATE users SET "+change+" WHERE id=$1", j.AdminID)
				// Simulate an otherwise current grant in the private fixture.
				// The live owner predicate must independently block both paths.
				require.NoError(t, candyChanged(f.db.ExecContext(ctx, `UPDATE candy_monitor_policies p
					SET grant_epoch=g.epoch FROM candy_monitor_authority g
					WHERE p.id=$1 AND p.admin_id=g.admin_id AND p.grant_epoch<g.epoch`, j.PolicyID)))
				require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled, change)
				require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict, change)
				f.exec("UPDATE users SET role='admin',status='active',deleted_at=NULL WHERE id=$1", j.AdminID)
				require.NoError(t, f.second.Heartbeat(ctx, j, true))
			}
		})
	}
}
