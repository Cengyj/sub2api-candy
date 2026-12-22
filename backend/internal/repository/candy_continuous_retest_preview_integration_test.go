//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousPreviewRetestsAfterPause(t *testing.T) {
	for _, kind := range []string{"move", "pause"} {
		t.Run(kind, func(t *testing.T) {
			ctx, f := t.Context(), newCandyWorkerFixture(t)
			f.exec("CREATE TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL)")
			j := continuousEvidenceJob(1, kind, 1, false)
			j.Config.AccountType = "apikey"
			if kind == "move" {
				f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'destination','openai')", j.Config.TargetGroupID)
			}
			f.policy = f.apply(f.continuousPreview(j.Config, true))
			f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
				control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
			j.AdminID, j.AccountID, j.PolicyID = workerOwner, f.account, f.policy
			tx, err := f.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			require.NoError(t, applyContinuousControl(ctx, tx, j, []int64{j.ID}, f.now()))
			require.NoError(t, tx.Commit())
			f.apply(candy.MonitorCommand{Op: "pause", OperationID: uuid.NewString(), ID: f.policy, Version: 1})
			f.continuousQuery("SELECT state='removed' AND retest_until IS NULL FROM candy_monitor_actions")
			cmd := candy.MonitorCommand{Op: "preview", ID: f.policy, Version: 2, Config: j.Config, Start: true}
			source := f.first.(service.CandyContinuousPreviewSource)
			_, err = source.ContinuousScope(ctx, workerOther, cmd)
			require.ErrorIs(t, err, candy.ErrNotFound)
			snap, err := source.ContinuousScope(ctx, workerOwner, cmd)
			require.NoError(t, err)
			require.Equal(t, 1, snap.RetestTargets)
			if kind == "move" {
				require.Zero(t, snap.Members)
				require.Empty(t, snap.Checks)
				require.Equal(t, 1, snap.RetestsOutsideScope)
				require.Empty(t, snap.PausedRetestIDs)
			} else {
				require.Equal(t, 1, snap.Members)
				require.Zero(t, snap.RetestsOutsideScope)
				require.Equal(t, []int64{f.account}, snap.PausedRetestIDs)
			}
			// A paused account falling beyond the first 100 is still a
			// member. Only the move represents one additional call per tick.
			f.exec(`INSERT INTO accounts(id,name,platform,type)
				SELECT $1::bigint-i,'new','openai','apikey' FROM generate_series(1,100) i`, f.account)
			f.exec(`INSERT INTO account_groups(account_id,group_id)
				SELECT $1::bigint-i,$2 FROM generate_series(1,100) i`, f.account, workerGroup)
			snap, err = source.ContinuousScope(ctx, workerOwner, cmd)
			require.NoError(t, err)
			require.Len(t, snap.Checks, 100)
			require.Empty(t, snap.PausedRetestIDs)
			require.Equal(t, 1, snap.RetestTargets)
			require.Equal(t, 101, snap.Members+snap.RetestsOutsideScope)
			f.exec("UPDATE accounts SET type='oauth' WHERE id=$1", f.account)
			snap, err = source.ContinuousScope(ctx, workerOwner, cmd)
			require.NoError(t, err)
			require.Zero(t, snap.RetestTargets)
			require.Zero(t, snap.RetestsOutsideScope)
			f.continuousQuery("SELECT state='removed' AND retest_until IS NULL FROM candy_monitor_actions")
			f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_runs")
		})
	}
}
