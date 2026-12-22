//go:build integration

package repository

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Site-wide scans stay on one rollback-only connection with isolated tables.
func candyLifecycleFixture(t *testing.T) *candyScheduleFixture {
	t.Helper()
	f := newCandyScheduleFixture(t)
	for _, name := range []string{"candy_monitor_events", "candy_monitor_membership_guards",
		"candy_monitor_reservations", "candy_monitor_previews", "candy_monitor_operations",
		"candy_monitor_guard_sync", "candy_evaluation_rounds", "candy_monitor_authority"} {
		id := pq.QuoteIdentifier(name)
		f.exec("CREATE TEMP TABLE " + id + " (LIKE public." + id + " INCLUDING ALL) ON COMMIT DROP")
	}
	f.exec(`CREATE TEMP TABLE users(id bigint,role text,status text,deleted_at timestamptz) ON COMMIT DROP;
		CREATE TEMP TABLE settings(key text,value text) ON COMMIT DROP;
		INSERT INTO users VALUES(9,'admin','active',NULL);
		UPDATE candy_monitor_settings SET allow_removal=true, allow_auto_restore=true`)
	f.exec(`INSERT INTO settings VALUES('admin_compliance_acknowledgement:9',
		jsonb_build_object('version',$1::text,'admin_user_id',9)::text)`, service.AdminComplianceVersion)
	return f
}

func checkCandyLifecycle(t *testing.T, tx *sql.Tx, q string, args ...any) {
	t.Helper()
	var ok bool
	require.NoError(t, tx.QueryRowContext(t.Context(), q, args...).Scan(&ok))
	require.True(t, ok, q)
}

func TestCandyMonitorLifecycleCancel(t *testing.T) {
	ctx, f := t.Context(), candyLifecycleFixture(t)
	f.add(10, f.now, 21, 22, 23, 24)
	f.exec(`UPDATE candy_monitor_targets SET streak=2,evidence='{}',last_valid='{"run_id":1}',sequence=3,last_sequence=2`)
	token := uuid.NewString()
	f.exec(`INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,
		sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,report_id,token,lease_until)
		SELECT a,9,10,'test',1,a,1010,3,CASE WHEN a=21 THEN 'once' ELSE 'scheduled' END,
		    NOW(),NOW()+interval '10 minutes',NOW(),NOW(),
		    CASE WHEN a>=23 THEN 'running' ELSE 'pending' END,
		    CASE WHEN a>=23 THEN md5(a::text)::uuid END,
		    CASE WHEN a>=23 THEN $1::uuid END,
		    CASE WHEN a>=23 THEN NOW()+interval '2 minutes' END
		FROM generate_series(21,24) a`, token)
	f.exec(`INSERT INTO candy_evaluation_reports(id,monitor_run_id,account_id,admin_id,model,upstream_model,
		effort,mode,planned,status,lease_until) SELECT report_id,id,account_id,9,'m','m','high','random',3,
		'running',lease_until FROM candy_monitor_runs WHERE status='running';
		INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,dispatch_uncertain)
		SELECT report_id,2,'random','v','{7,9,8,7,6,4}','q',21,9,12,'running',true FROM candy_monitor_runs WHERE id=23;
		INSERT INTO candy_monitor_reservations(run_id,number,account_id,policy_id,state,release_at)
		VALUES (23,1,23,10,'confirmed',NOW()+interval '1 day'),(23,2,23,10,'uncertain',NOW()+interval '1 day'),
		       (23,3,23,10,'reserved',NOW()+interval '1 day')`)
	require.ErrorIs(t, cancelCandyRun(ctx, f.tx, 8, 23), candy.ErrNotFound)
	checkCandyLifecycle(t, f.tx, `SELECT status='running' FROM candy_monitor_runs WHERE id=23`)
	for id := int64(21); id <= 24; id++ {
		require.NoError(t, cancelCandyRun(ctx, f.tx, 9, id))
		require.NoError(t, cancelCandyRun(ctx, f.tx, 9, id))
	}
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=4 FROM candy_monitor_events WHERE kind='cancel'`)
	checkCandyLifecycle(t, f.tx, `SELECT streak=2 AND evidence IS NOT NULL AND last_sequence=2 FROM candy_monitor_targets WHERE account_id=21`)
	checkCandyLifecycle(t, f.tx, `SELECT streak=0 AND evidence IS NULL AND last_valid IS NOT NULL AND last_sequence=3
	    AND last_attempt->>'status'='cancelled' AND last_attempt->>'planned'='2' AND last_attempt->>'run_id'='22'
	    FROM candy_monitor_targets WHERE account_id=22`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_runs WHERE status='cancelling'
	    AND token=$1 AND lease_until=NOW()+interval '2 minutes' AND finished_at IS NULL`, token)
	checkCandyLifecycle(t, f.tx, `SELECT status='cancelling' AND lease_until IS NOT NULL FROM candy_evaluation_reports WHERE monitor_run_id=23`)
	checkCandyLifecycle(t, f.tx, `SELECT status='cancelled' AND lease_until IS NULL FROM candy_evaluation_reports WHERE monitor_run_id=24`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(state ORDER BY number)=ARRAY['confirmed','uncertain'] FROM candy_monitor_reservations`)
}

func TestCandyMonitorLifecycleStop(t *testing.T) {
	ctx := t.Context()
	tx, m, _, _ := candyMembershipFixture(t)
	job := monitorReadFixture(t, tx, 9, m)
	_ = monitorReadFixture(t, tx, 10, m)
	_, err := tx.ExecContext(ctx, `UPDATE candy_monitor_settings SET allow_removal=true,allow_auto_restore=true`)
	require.NoError(t, err)
	site, err := monitorSettingsTx(ctx, tx, true)
	require.NoError(t, err)
	change := candy.MonitorCommand{Op: "update-settings", Settings: site}
	require.ErrorIs(t, updateMonitorSettings(ctx, tx, 9, change, site), candy.ErrConflict)
	change.Version = site.Version
	require.NoError(t, updateMonitorSettings(ctx, tx, 9, change, site))
	checkCandyLifecycle(t, tx, `SELECT version=1 AND state='enabled' FROM candy_monitor_policies WHERE id=$1`, job.PolicyID)
	armed, err := guardCandyMembership(ctx, tx, m, job.PolicyID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "SAVEPOINT unspent")
	require.NoError(t, err)
	stop := candy.MonitorCommand{Op: "emergency-stop"}
	require.NoError(t, updateMonitorSettings(ctx, tx, 9, stop, site))
	after, err := lockCandyMembership(ctx, tx, m.AccountID, m.GroupID)
	require.NoError(t, err)
	require.True(t, after.Bound)
	require.Equal(t, armed.AccountGeneration+1, after.AccountGeneration)
	checkCandyLifecycle(t, tx, `SELECT count(*)=0 FROM candy_monitor_membership_guards WHERE owner_id=$1`, job.PolicyID)
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT unspent")
	require.NoError(t, err)
	_, err = changeCandyMembership(ctx, tx, armed, job.PolicyID, false)
	require.NoError(t, err)
	require.NoError(t, updateMonitorSettings(ctx, tx, 9, stop, site))
	disabled, err := monitorSettingsTx(ctx, tx, true)
	require.NoError(t, err)
	require.False(t, disabled.Enabled || disabled.AllowRemoval || disabled.AllowAutoRestore)
	change.Version = disabled.Version
	require.NoError(t, updateMonitorSettings(ctx, tx, 9, change, disabled))
	checkCandyLifecycle(t, tx, `SELECT phase='removed' FROM candy_monitor_membership_guards WHERE owner_id=$1`, job.PolicyID)
	checkCandyLifecycle(t, tx, `SELECT version=2 AND state='paused' AND removal_until IS NULL FROM candy_monitor_policies WHERE id=$1`, job.PolicyID)
	checkCandyLifecycle(t, tx, `SELECT count(*)=0 FROM account_groups WHERE account_id=$1 AND group_id=$2`, m.AccountID, m.GroupID)
}

func TestCandyMonitorLifecycleMaintenance(t *testing.T) {
	ctx, f := t.Context(), candyLifecycleFixture(t)
	// The first batch is healthy. Never starve a later expired policy.
	f.exec(`INSERT INTO candy_monitor_policies(id,admin_id,group_id,name,state,config,run_mode,expires_at)
	    SELECT n,9,0,'test','enabled','{}','standard',NOW()+interval '2 days' FROM generate_series(1,16) n`)
	f.add(17, f.now, 77)
	f.add(18, f.now, 78)
	f.add(19, f.now.Add(2*time.Hour), 79)
	f.add(20, f.now.Add(2*time.Hour), 80)
	f.add(21, f.now, 81)
	// The same currently authorized administrator owns a pre-revocation
	// policy. Rechecking the administrator alone must not revive that grant.
	f.exec(`INSERT INTO candy_monitor_authority(admin_id,epoch) VALUES(9,7)`)
	f.exec(`UPDATE candy_monitor_policies SET grant_epoch=CASE WHEN id=21 THEN 6 ELSE 7 END,compliance_version=$1`,
		service.AdminComplianceVersion)
	f.exec(`UPDATE candy_monitor_policies SET expires_at=NOW() WHERE id=17;
	    UPDATE candy_monitor_policies SET removal_until=NOW() WHERE id=18;
	    UPDATE candy_monitor_targets SET action_id=account_id WHERE policy_id IN (19,20);
	    INSERT INTO candy_monitor_actions(id,admin_id,policy_id,policy_name,account_id,group_id,account_generation,group_generation,
		  state,sync,original_priority,original_created_at,retest_until,auto_restore_until,evidence_run_ids,retained_group_ids)
	    SELECT a,9,a-60,'test',a,a+940,1,1,'removed','synced',4,NOW(),CASE WHEN a=79 THEN NOW() ELSE NOW()+interval '1 day' END,
	        NOW(),'{100,101,102}','{11}' FROM generate_series(79,80) a`)
	cursor, err := maintainCandyAuthorizations(ctx, f.tx, 0)
	require.NoError(t, err)
	require.EqualValues(t, 16, cursor)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=16 FROM candy_monitor_policies WHERE id<=16 AND state='enabled' AND version=1`)
	cursor, err = maintainCandyAuthorizations(ctx, f.tx, cursor)
	require.NoError(t, err)
	require.Zero(t, cursor)
	checkCandyLifecycle(t, f.tx, `SELECT state='expired' FROM candy_monitor_policies WHERE id=17`)
	checkCandyLifecycle(t, f.tx, `SELECT state='paused' AND removal_until IS NULL FROM candy_monitor_policies WHERE id=18`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_policies WHERE id IN (19,20) AND state='enabled' AND version=2`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_actions WHERE version=2 AND state='removed'
	    AND auto_restore_until IS NULL AND (retest_until IS NOT NULL)=(id=80)`)
	checkCandyLifecycle(t, f.tx, `SELECT state='paused' AND version=2 FROM candy_monitor_policies WHERE id=21`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=1 FROM candy_monitor_events WHERE policy_id=21 AND reason='authorization_revoked'`)
	f.exec(`DELETE FROM settings`)
	_, err = maintainCandyAuthorizations(ctx, f.tx, 18)
	require.NoError(t, err)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_events WHERE policy_id IN (19,20) AND reason='authorization_revoked'`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=2 FROM candy_monitor_actions WHERE state='removed' AND retest_until IS NULL`)
}

func TestCandyMonitorLifecycleRetention(t *testing.T) {
	ctx, f := t.Context(), candyLifecycleFixture(t)
	f.add(10, f.now, 21)
	f.exec(`INSERT INTO candy_monitor_runs(id,admin_id,policy_id,policy_name,version,account_id,group_id,action_id,
	    sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,report_id,finished_at)
	    SELECT i,9,10,'test',1,21,1010,CASE WHEN i=6 THEN 55 END,i,
	    CASE WHEN i=6 THEN 'retest' ELSE 'scheduled' END, NOW()-interval '92 days'+i*interval '1 minute',
	    NOW(),NOW(),NOW(),'completed',md5(i::text)::uuid,
	    CASE WHEN i=5 THEN NOW()-interval '89 days' ELSE NOW()-interval '91 days' END FROM generate_series(1,6) i;
	    INSERT INTO candy_evaluation_reports(id,admin_id,account_id,monitor_run_id,model,upstream_model,effort,mode,
	        planned,status,created_at,lease_until)
	    SELECT md5(i::text)::uuid,9,21,NULLIF(i,0),'m','m','high','random',2,
	        CASE WHEN i=3 THEN 'running' ELSE 'completed' END,NOW()-interval '91 days',
	        CASE WHEN i=3 THEN NOW()+interval '1 minute' END FROM generate_series(0,6) i;
	    INSERT INTO candy_monitor_reservations(run_id,number,account_id,policy_id,state,release_at) VALUES(4,1,21,10,'uncertain',NOW()+interval '1 hour');
	    INSERT INTO candy_monitor_actions(id,admin_id,policy_id,policy_name,account_id,group_id,account_generation,group_generation,
	        state,sync,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
	    VALUES(55,9,10,'test',21,1010,1,1,'removed','synced',4,NOW(),'{2}','{11}');
	    INSERT INTO candy_monitor_events(id,admin_id,policy_id,account_id,action_id,run_id,kind,created_at)
	    VALUES (1,9,10,21,NULL,1,'done',NOW()-interval '91 days'),
	           (2,9,10,21,NULL,2,'done',NOW()-interval '400 days'),
	           (3,9,10,21,55,6,'removed',NOW()-interval '400 days'),
	           (4,9,NULL,NULL,NULL,NULL,'pause',NOW()-interval '89 days');
	    INSERT INTO candy_monitor_previews(id,admin_id,digest,grant_epoch,expires_at) VALUES(md5('preview')::uuid,9,'digest',7,NOW());
	    INSERT INTO candy_monitor_operations(operation_id,admin_id,digest,object_id,created_at) VALUES(md5('operation')::uuid,9,'digest',10,NOW()-interval '91 days')`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[2,3,4,5,6]::bigint[] FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=6 AND count(monitor_run_id)=5 FROM candy_evaluation_reports`)
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[2,3,4]::bigint[] FROM candy_monitor_events`)
	checkCandyLifecycle(t, f.tx, `SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_previews) AND NOT EXISTS(SELECT 1 FROM candy_monitor_operations)`)
	f.exec(`UPDATE candy_monitor_actions SET state='taken_over',sync='pending';
	    INSERT INTO candy_monitor_guard_sync(action_id,account_id,group_id,affected,account_generation,group_generation)
	    VALUES(55,21,1010,'{1010}',1,1)`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=5 FROM candy_monitor_runs`)
	f.exec(`UPDATE candy_monitor_actions SET sync='synced';
	    UPDATE candy_monitor_guard_sync SET synced_at=NOW()-interval '364 days'`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT array_agg(id ORDER BY id)=ARRAY[3,4,5]::bigint[] FROM candy_monitor_runs`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=3 FROM candy_monitor_events`)
	f.exec(`UPDATE candy_monitor_guard_sync SET synced_at=NOW()-interval '366 days'`)
	require.NoError(t, pruneCandyMonitorHistory(ctx, f.tx))
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=1 AND min(id)=4 FROM candy_monitor_events`)
	checkCandyLifecycle(t, f.tx, `SELECT count(*)=1 FROM candy_monitor_actions`)
}
