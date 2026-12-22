//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

// Existing fixture assertions start at the head of the retention indexes.
func pruneCandyMonitorHistory(ctx context.Context, db candyMaintenanceStore) error {
	return new(candyHistoryProgress).prune(ctx, db)
}

// Keep all effects in the lifecycle fixture's temporary tables. The account
// is already under control, has one passing retest and another pending.
func candyContinuousLifecycleFixture(t *testing.T, move bool) *candyScheduleFixture {
	t.Helper()
	f := candyLifecycleFixture(t)
	f.addContinuous(11, f.now, candy.ContinuousDefaultSeconds, 21)
	f.exec(`CREATE TEMP TABLE accounts(id bigint PRIMARY KEY,schedulable boolean NOT NULL) ON COMMIT DROP;
		INSERT INTO accounts VALUES(21,false);
		INSERT INTO account_groups(account_id,group_id) VALUES(21,2020)`)
	if move {
		f.exec(`UPDATE accounts SET schedulable=true;
			UPDATE account_groups SET group_id=2222 WHERE group_id=1011;
			UPDATE candy_monitor_policies SET config=config||'{"failure_action":"move","target_group_id":2222}'::jsonb;
			UPDATE candy_monitor_revisions SET config=(SELECT config FROM candy_monitor_policies)`)
	}
	f.exec(`INSERT INTO candy_monitor_actions(id,admin_id,policy_id,policy_name,account_id,group_id,
			account_generation,group_generation,state,sync,original_priority,original_created_at,retest_until,
			auto_restore_until,evidence_run_ids,retained_group_ids,control_kind,target_group_id,streak)
		SELECT 55,9,id,name,21,group_id,1,1,'removed','synced',4,NOW(),expires_at,expires_at,'{1,2,3}',
			ARRAY(SELECT group_id FROM account_groups ORDER BY group_id),config->>'failure_action',
			COALESCE((config->>'target_group_id')::bigint,0),1 FROM candy_monitor_policies;
		UPDATE candy_monitor_targets SET action_id=55,sequence=2,last_sequence=1,streak=1,evidence='{"run_ids":[4]}';
		INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			action_id,sequence,origin,scheduled_for,window_end,latest_start,retry_at,status)
		VALUES(5,9,11,'test',1,21,1011,55,2,'retest',NOW(),NOW()+interval '3 minutes',NOW(),NOW(),'pending')`)
	return f
}

func TestCandyMonitorLifecycleContinuousStop(t *testing.T) {
	for _, stop := range []string{"emergency-stop", "disable", "revoke"} {
		t.Run(stop, func(t *testing.T) {
			ctx := t.Context()
			move := stop == "revoke"
			f := candyContinuousLifecycleFixture(t, move)
			f.add(12, f.now, 22)
			site, err := monitorSettingsTx(ctx, f.tx, true)
			require.NoError(t, err)
			changed := site
			changed.AllowRemoval, changed.AllowAutoRestore = false, false
			changed.DailyBudget++
			change := candy.MonitorCommand{Op: "update-settings", Version: site.Version, Settings: changed}
			require.NoError(t, updateMonitorSettings(ctx, f.tx, 9, change, site))
			_, err = maintainCandyAuthorizations(ctx, f.tx, 0)
			require.NoError(t, err)
			checkCandyLifecycle(t, f.tx, `SELECT state='paused' AND version=2 FROM candy_monitor_policies WHERE id=12`)
			checkCandyLifecycle(t, f.tx, `SELECT state='enabled' AND version=1 FROM candy_monitor_policies WHERE id=11`)
			checkCandyLifecycle(t, f.tx, `SELECT state='removed' AND version=1 AND retest_until>NOW()
				AND auto_restore_until>NOW() AND streak=1 FROM candy_monitor_actions WHERE id=55`)
			checkCandyLifecycle(t, f.tx, `SELECT status='pending' FROM candy_monitor_runs WHERE id=5`)

			site, err = monitorSettingsTx(ctx, f.tx, true)
			require.NoError(t, err)
			switch stop {
			case "revoke":
				f.exec("INSERT INTO candy_monitor_authority(admin_id,epoch) VALUES(9,1)")
				_, err = maintainCandyAuthorizations(ctx, f.tx, 0)
			case "disable":
				change.Version, change.Settings.Enabled = site.Version, false
				err = updateMonitorSettings(ctx, f.tx, 9, change, site)
			default:
				err = updateMonitorSettings(ctx, f.tx, 9, candy.MonitorCommand{Op: stop}, site)
			}
			require.NoError(t, err)
			if stop != "revoke" {
				// Turning the site back on cannot restore a previous delegation.
				site, err = monitorSettingsTx(ctx, f.tx, true)
				require.NoError(t, err)
				change.Version, change.Settings.Enabled = site.Version, true
				require.NoError(t, updateMonitorSettings(ctx, f.tx, 9, change, site))
			}
			checkCandyLifecycle(t, f.tx, `SELECT state='paused' AND version=2 FROM candy_monitor_policies WHERE id=11`)
			checkCandyLifecycle(t, f.tx, `SELECT action_id=55 AND next_due IS NULL AND streak=0 AND evidence IS NULL
				FROM candy_monitor_targets WHERE policy_id=11`)
			checkCandyLifecycle(t, f.tx, `SELECT state='removed' AND version=2 AND retest_until IS NULL
				AND auto_restore_until IS NULL AND streak=0 FROM candy_monitor_actions WHERE id=55`)
			checkCandyLifecycle(t, f.tx, `SELECT status='cancelled' AND finished_at IS NOT NULL
				FROM candy_monitor_runs WHERE id=5`)
			checkCandyLifecycle(t, f.tx, `SELECT schedulable=$1 FROM accounts WHERE id=21`, move)
			checkCandyLifecycle(t, f.tx, `SELECT retained_group_ids=ARRAY(SELECT group_id FROM account_groups
				WHERE account_id=21 ORDER BY group_id) FROM candy_monitor_actions WHERE id=55`)
		})
	}
}

func TestCandyMonitorLifecycleContinuousRetention(t *testing.T) {
	ctx, f := t.Context(), candyLifecycleFixture(t)
	f.addContinuous(11, f.now, candy.ContinuousMaxInterval, 21)
	// Only runs 1 and 2 still form part of an active chain. Most old runs
	// have no report; a full batch of skipped work must not end the sweep.
	f.exec(`UPDATE candy_monitor_targets SET evidence='{"run_ids":[1,2]}',streak=2;
		INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,report_id,finished_at)
		SELECT i,9,11,'test',1,21,1011,i,'scheduled',NOW()-interval '100 days'+i*interval '1 minute',
			NOW(),NOW(),NOW(),CASE WHEN i<=3 THEN 'completed' ELSE 'skipped' END,
			CASE WHEN i<=3 THEN md5(i::text)::uuid END,NOW()-interval '99 days' FROM generate_series(1,150) i;
		INSERT INTO candy_evaluation_reports(id,admin_id,account_id,monitor_run_id,model,upstream_model,
			effort,mode,planned,status,created_at)
		SELECT report_id,admin_id,account_id,id,'m','m','medium','random',1,'completed',finished_at
		FROM candy_monitor_runs WHERE report_id IS NOT NULL;
		INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,run_id,kind,created_at)
		SELECT id,admin_id,policy_id,account_id,id,status,finished_at FROM candy_monitor_runs`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[1,2]::bigint[] FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(run_id ORDER BY run_id)=ARRAY[1,2]::bigint[] FROM candy_monitor_events`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(monitor_run_id ORDER BY monitor_run_id)=ARRAY[1,2]::bigint[]
		FROM candy_evaluation_reports`)
	f.exec(`UPDATE candy_monitor_targets SET evidence=NULL,streak=0`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_runs)
		AND NOT EXISTS(SELECT 1 FROM candy_monitor_events) AND NOT EXISTS(SELECT 1 FROM candy_evaluation_reports)`)
}

func TestCandyMonitorLifecycleContinuousAudit(t *testing.T) {
	ctx, f := t.Context(), candyContinuousLifecycleFixture(t, false)
	f.exec(`INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,run_id,kind,created_at)
		VALUES(1,9,11,21,NULL,1,'done',NOW()-interval '400 days'),
		      (2,9,11,21,55,3,'removed',NOW()-interval '400 days')`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_events`)
	f.exec(`UPDATE candy_monitor_actions SET state='restored',restored_at=NOW()-interval '364 days'`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_events`)
	f.exec(`SAVEPOINT restored;
		UPDATE candy_monitor_actions SET state='taken_over',restored_at=NULL;
		INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,kind,created_at)
		VALUES(3,9,11,21,55,'taken_over',NOW()-interval '364 days')`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=3 FROM candy_monitor_events`)
	f.exec(`UPDATE candy_monitor_events SET created_at=NOW()-interval '366 days' WHERE id=3`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=0 FROM candy_monitor_events`)
	f.exec(`ROLLBACK TO SAVEPOINT restored;
		UPDATE candy_monitor_actions SET restored_at=NOW()-interval '366 days'`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=0 FROM candy_monitor_events`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=1 FROM candy_monitor_actions`)
}

func TestCandyMonitorLifecycleContinuousOrdinaryRetests(t *testing.T) {
	ctx, f := t.Context(), candyContinuousLifecycleFixture(t, false)
	// 1..3 caused the pause. 4 is the current recovery proof, 5 is pending.
	// Old skipped, failed and successful retests carry no permanent grant.
	f.exec(`INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			action_id,sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,report_id,finished_at)
		SELECT i,9,11,'test',1,21,1011,CASE WHEN i>3 THEN 55 END,i,
			CASE WHEN i>3 THEN 'retest' ELSE 'scheduled' END,NOW()-interval '100 days'+i*interval '1 minute',
			NOW(),NOW(),NOW(),CASE i WHEN 6 THEN 'skipped' WHEN 7 THEN 'failed' ELSE 'completed' END,
			CASE WHEN i<>6 THEN md5(i::text)::uuid END,NOW()-interval '99 days' FROM generate_series(1,8) i WHERE i<>5;
		INSERT INTO candy_evaluation_reports(id,admin_id,account_id,monitor_run_id,model,upstream_model,
			effort,mode,planned,status,created_at)
		SELECT report_id,admin_id,account_id,id,'m','m','medium','random',1,'completed',finished_at
		FROM candy_monitor_runs WHERE report_id IS NOT NULL;
		INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,run_id,kind,created_at)
		SELECT id,admin_id,policy_id,account_id,action_id,id,status,finished_at
		FROM candy_monitor_runs WHERE finished_at IS NOT NULL;
		INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,run_id,kind,created_at)
		VALUES (9,9,11,21,55,8,'protected',NOW()-interval '99 days'),
		       (10,9,11,21,55,3,'removed',NOW()-interval '400 days')`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[1,2,3,4,5]::bigint[] FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[1,2,3,4,10]::bigint[] FROM candy_monitor_events`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(monitor_run_id ORDER BY monitor_run_id)=ARRAY[1,2,3,4]::bigint[]
		FROM candy_evaluation_reports`)
	f.exec(`UPDATE candy_monitor_targets SET evidence=NULL,streak=0`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[1,2,3,5]::bigint[] FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[1,2,3,10]::bigint[] FROM candy_monitor_events`)
}

func TestCandyMonitorLifecycleHistoryCursor(t *testing.T) {
	ctx, f := t.Context(), candyLifecycleFixture(t)
	f.addContinuous(11, f.now, 1, 21)
	// Same-timestamp ties span more than an entire sweep. A protected
	// first page must not block later pages, even when it deletes no rows.
	f.exec(`INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,finished_at)
		SELECT i,9,11,'test',1,21,1011,i,'scheduled',NOW()-interval '100 days'+i*interval '1 second',
			NOW(),NOW(),NOW(),'skipped',NOW()-interval '99 days' FROM generate_series(1,4097) i;
		INSERT INTO candy_monitor_reservations(run_id,number,account_id,policy_id,state,release_at)
		SELECT i,1,21,11,'uncertain',NOW()+interval '1 hour' FROM generate_series(1,128) i;
		INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,kind,created_at)
		SELECT i,9,11,21,CASE WHEN i<=256 THEN 77 END,'done',NOW()-interval '99 days'
		FROM generate_series(1,8193) i`)
	var cursor candyHistoryProgress
	require.NoError(t, cursor.prune(ctx, f.tx))
	require.EqualValues(t, 4096, cursor.runs.id)
	require.EqualValues(t, 8192, cursor.events.id)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=129 AND max(id)=4097 FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=257 AND max(id)=8193 FROM candy_monitor_events`)
	f.exec(`DELETE FROM candy_monitor_reservations; UPDATE candy_monitor_events SET action_id=NULL`)
	require.NoError(t, cursor.prune(ctx, f.tx))
	require.Zero(t, cursor.runs)
	require.Zero(t, cursor.events)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=128 AND max(id)=128 FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=256 AND max(id)=256 FROM candy_monitor_events`)
	require.NoError(t, cursor.prune(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_runs)
		AND NOT EXISTS(SELECT 1 FROM candy_monitor_events)`)
}

func TestCandyMonitorLifecycleHistoryInterruptedPage(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.exec(`INSERT INTO candy_monitor_policies(id,admin_id,group_id,name,state,config,run_mode)
		VALUES(11,51,0,'history','paused','{}','standard');
		INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,finished_at)
		SELECT i,51,11,'history',1,21,0,i,'scheduled',NOW()-interval '100 days'+i*interval '1 second',
			NOW(),NOW(),NOW(),'skipped',NOW()-interval '99 days' FROM generate_series(1,130) i;
		CREATE FUNCTION fail_cleanup_page() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'simulated cleanup interruption'; END;
		$$;
		CREATE TRIGGER fail_cleanup BEFORE DELETE ON candy_monitor_runs
			FOR EACH ROW WHEN (OLD.id=130) EXECUTE FUNCTION fail_cleanup_page()`)
	require.ErrorContains(t, f.first.Maintain(ctx), "simulated cleanup interruption")
	var n int
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT count(*) FROM candy_monitor_runs").Scan(&n))
	require.Equal(t, 2, n, "the first page stays committed, the second rolls back as a unit")
	f.exec(`DROP TRIGGER fail_cleanup ON candy_monitor_runs`)
	require.NoError(t, f.first.Maintain(ctx))
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT count(*) FROM candy_monitor_runs").Scan(&n))
	require.Zero(t, n)
}

func TestCandyMonitorLifecycleHistoryLockedReport(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.exec(`INSERT INTO candy_monitor_policies(id,admin_id,group_id,name,state,config,run_mode)
		VALUES(11,51,0,'history','paused','{}','standard')`)
	f.exec(`INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
			sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,report_id,finished_at)
		SELECT i,51,11,'history',1,$1,0,i,'scheduled',NOW()-interval '100 days'+i*interval '1 second',
			NOW(),NOW(),NOW(),'completed',md5(i::text)::uuid,NOW()-interval '99 days'
		FROM generate_series(1,2) i`, f.account)
	f.exec(`INSERT INTO candy_evaluation_reports(id,admin_id,account_id,monitor_run_id,model,upstream_model,
			effort,mode,planned,status,created_at)
		SELECT report_id,admin_id,account_id,id,'m','m','medium','random',1,'completed',finished_at
		FROM candy_monitor_runs`)
	other, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = other.Rollback() }()
	checkCandyLifecycle(t, other, `SELECT true FROM candy_evaluation_reports WHERE monitor_run_id=1 FOR UPDATE`)
	// A busy report must not stall its entire page or lose its owning run.
	require.NoError(t, f.first.Maintain(ctx))
	checkCandyLifecycle(t, other, `SELECT count(*)=1 AND min(id)=1 FROM candy_monitor_runs`)
	checkCandyLifecycle(t, other, `SELECT count(*)=1 AND min(monitor_run_id)=1 FROM candy_evaluation_reports`)
	require.NoError(t, other.Rollback())
	require.NoError(t, f.second.Maintain(ctx))
	var cleared bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_runs)
		AND NOT EXISTS(SELECT 1 FROM candy_evaluation_reports)`).Scan(&cleared))
	require.True(t, cleared)
}
