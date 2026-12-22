//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func readTrend(t *testing.T, tx *sql.Tx, admin int64, ids ...int64) *candy.MonitorTrendPage {
	t.Helper()
	db := &candySummaryQueryCounter{sqlQueryer: tx}
	page := readMonitorAs[candy.MonitorTrendPage](t, db, admin, candy.MonitorCommand{
		Op: "summaries", SummaryView: "trend", AccountIDs: ids,
	})
	require.Equal(t, 2, db.calls, "one owner/clock query and one page query")
	require.False(t, page.AsOf.IsZero())
	for _, item := range page.Items {
		require.NotNil(t, item.RecentRounds)
		require.LessOrEqual(t, len(item.RecentRounds), 10)
		for _, status := range item.RecentRounds {
			require.Contains(t, []string{"correct", "incorrect", "failed", "ungradable", "cancelled", "uncertain", "unverified", "running"}, status)
		}
	}
	return page
}

func TestCandyMonitorTrendOrderAndPrivacy(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx := testTx(t)
	// 23 nonempty reports tie on creation time, but have deliberately
	// reversed update times. Another 25 empty reports are newer.
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at)
		SELECT ('e0000000-1234-4a12-8b34-'||lpad(i::text,12,'0'))::uuid,$1,$2,
		       'private-model','private-model','medium','fixed',CASE WHEN i=23 THEN 3 ELSE 1 END,
		       CASE WHEN i>23 THEN 'cancelled' ELSE 'completed' END,
		       CASE WHEN i>23 THEN NOW() ELSE NOW()-interval '1 day' END,
		       CASE WHEN i>23 THEN NOW() ELSE NOW()-i*interval '1 minute' END
		FROM generate_series(1,48) i`, owner.AccountID, owner.AdminID)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output)
		SELECT ('e0000000-1234-4a12-8b34-'||lpad(i::text,12,'0'))::uuid,n,
		       'fixed',$1,'{7,9,8,7,6,4}','private marker',21,9,12,
		       CASE WHEN n=2 THEN 'ungradable' WHEN n>=3 THEN 'failed'
		            WHEN i%2=0 THEN 'correct' ELSE 'incorrect' END,TRUE,
		       CASE WHEN n=1 THEN CASE WHEN i%2=0 THEN '21' ELSE '22' END END,'private marker'
		FROM generate_series(1,23) i CROSS JOIN generate_series(1,4) n
		WHERE i=23 OR n=1`, candy.Version)
	// The fourth persisted number on report 23 lies outside its plan.
	// A foreign owner has the sole active report on the same account.
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,$2,$3,'other','other','medium','fixed',1,'running',NOW()+interval '1 minute')`,
		other.ID, owner.AccountID, other.AdminID)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status)
		VALUES($1,1,'fixed',$2,'{7,9,8,7,6,4}','private marker',21,9,12,'running')`, other.ID, candy.Version)

	ids := []int64{other.AccountID, owner.AccountID, owner.AccountID}
	for len(ids) < 100 {
		ids = append(ids, 1<<50+int64(len(ids)))
	}
	page := readTrend(t, tx, owner.AdminID, ids...)
	require.Len(t, page.Items, 2)
	require.Equal(t, candy.MonitorTrend{AccountID: other.AccountID, RecentRounds: []string{}, ControlVersion: "0:1"}, page.Items[0])
	var want []string
	for range 4 {
		want = append(want, "correct", "incorrect")
	}
	want = append(want, "ungradable", "failed")
	require.Equal(t, candy.MonitorTrend{AccountID: owner.AccountID, RecentRounds: want, ControlVersion: "0:1"}, page.Items[1])
	data, err := json.Marshal(page.Items[0])
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"account_id":%d,"recent_rounds":[],"manual_busy":false,"control_version":"0:1"}`, other.AccountID), string(data))
	data, err = json.Marshal(page.Items[1])
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-model")
	require.NotContains(t, string(data), "e0000000-1234")
	require.NotContains(t, string(data), "created_at")
	foreign := readTrend(t, tx, other.AdminID, owner.AccountID)
	require.Equal(t, []candy.MonitorTrend{{AccountID: owner.AccountID, ManualBusy: true, RecentRounds: []string{"running"}, ControlVersion: "0:1"}}, foreign.Items)
}

func TestCandyMonitorTrendTailOfTwenty(t *testing.T) {
	owner := candyFixture(t)
	tx := testTx(t)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status)
		VALUES ($1,$2,$3,'m','m','medium','fixed',20,'completed')`,
		owner.ID, owner.AccountID, owner.AdminID)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer)
		SELECT $1,n,'fixed',$2,'{7,9,8,7,6,4}','private marker',21,9,12,
			CASE WHEN n<=10 THEN 'failed' WHEN n=11 THEN 'incorrect'
			     WHEN n=20 THEN 'ungradable' ELSE 'correct' END,TRUE,
			CASE WHEN n=11 THEN '22' WHEN n BETWEEN 12 AND 19 THEN '21' END
		FROM generate_series(1,20) n`, owner.ID, candy.Version)
	row := readTrend(t, tx, owner.AdminID, owner.AccountID).Items[0]
	require.Equal(t, []string{"incorrect", "correct", "correct", "correct", "correct",
		"correct", "correct", "correct", "correct", "ungradable"}, row.RecentRounds)
	checkCandyLifecycle(t, tx, `SELECT count(*)=20 FROM candy_evaluation_rounds WHERE report_id=$1`, owner.ID)
}

func TestCandyMonitorTrendManualLeaseAndCancellation(t *testing.T) {
	owner := candyFixture(t)
	tx := testTx(t)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,$2,$3,'m','m','medium','fixed',12,'running',NOW()+interval '1 minute')`,
		owner.ID, owner.AccountID, owner.AdminID)
	check := func(busy bool, want ...string) {
		t.Helper()
		item := readTrend(t, tx, owner.AdminID, owner.AccountID).Items[0]
		require.Equal(t, busy, item.ManualBusy)
		require.Equal(t, append([]string{}, want...), item.RecentRounds)
	}
	check(true)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,error_code,dispatch_uncertain)
		SELECT $1,n,'fixed',$2,'{7,9,8,7,6,4}','private marker',21,9,12,
			CASE n WHEN 1 THEN 'correct' WHEN 2 THEN 'incorrect' WHEN 3 THEN 'ungradable'
			    WHEN 4 THEN 'failed' WHEN 5 THEN 'failed' WHEN 6 THEN 'correct' WHEN 7 THEN 'incorrect'
			    WHEN 8 THEN 'running' END,
			n NOT IN (5,8),CASE n WHEN 1 THEN '21' WHEN 2 THEN '22' WHEN 6 THEN '22' WHEN 7 THEN '22' END,
			CASE n WHEN 4 THEN 'timeout' WHEN 7 THEN 'malformed' ELSE '' END, n IN (5,8)
		FROM generate_series(1,8) n`, owner.ID, candy.Version)
	earlier := []string{"correct", "incorrect", "ungradable", "failed", "uncertain", "unverified", "unverified"}
	check(true, append(earlier, "running")...)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET lease_until=NOW() WHERE id=$1`, owner.ID)
	check(false, append(earlier, "uncertain")...)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET dispatch_uncertain=false WHERE report_id=$1 AND number=8`, owner.ID)
	check(false, append(earlier, "failed")...)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET status='cancelling' WHERE id=$1`, owner.ID)
	check(false, append(earlier, "cancelled")...)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET lease_until=NOW()+interval '1 minute' WHERE id=$1`, owner.ID)
	check(true, append(earlier, "running")...)
	checkCandyLifecycle(t, tx, `SELECT status='running' FROM candy_evaluation_rounds WHERE report_id=$1 AND number=8`, owner.ID)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET status='cancelled',lease_until=NULL,
	    created_at=NOW()-interval '90 days' WHERE id=$1`, owner.ID)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET status='cancelled' WHERE report_id=$1 AND number=8`, owner.ID)
	check(false, append(earlier, "cancelled")...)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET created_at=created_at-interval '1 microsecond' WHERE id=$1`, owner.ID)
	check(false)
}

func TestCandyMonitorTrendAutomaticEvidence(t *testing.T) {
	for _, kind := range []string{"legacy", "continuous"} {
		t.Run(kind, func(t *testing.T) {
			owner := candyFixture(t)
			tx, m, _, _ := candyMembershipFixture(t)
			var runID, policyID int64
			var want []string
			if kind == "legacy" {
				j := monitorReadFixture(t, tx, owner.AdminID, m)
				runID, policyID = monitorReadRejectedCycle(t, tx, j), j.PolicyID
				// The writer rejected the whole second pair for a missing echo.
				want = []string{"correct", "correct", "unverified", "unverified"}
			} else {
				j := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "none", 0)
				runID, policyID = monitorReadRejectedCycle(t, tx, j), j.PolicyID
				// The second test reused the first question. A full mathematical
				// score does not override the run's duplicate-table refusal.
				want = []string{"incorrect", "unverified"}
			}
			check := func(expected []string) {
				t.Helper()
				item := readTrend(t, tx, owner.AdminID, m.AccountID).Items[0]
				require.Equal(t, expected, item.RecentRounds)
				require.False(t, item.ManualBusy)
			}
			check(want)
			require.NoError(t, pauseCandyPolicy(t.Context(), tx, policyID, "emergency_stop"))
			readMonitorExec(t, tx, `UPDATE candy_monitor_settings SET enabled=false`)
			readMonitorExec(t, tx, `DELETE FROM candy_monitor_targets WHERE policy_id=$1`, policyID)
			check(want)
			readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET reason='new_refusal',result=result-'reason' WHERE id=$1`, runID)
			check(want)
			readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET reason='score_reset',
			    result=jsonb_set(result,'{reason}','"private marker"') WHERE id=$1`, runID)
			check(want)
			readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET finished_at=NOW()-interval '91 days' WHERE id=$1`, runID)
			check(want[:len(want)/2])
		})
	}
}

func TestCandyMonitorTrendRunOwnerAndLink(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	tx, m, _, sibling := candyMembershipFixture(t)
	job := monitorReadContinuousFixture(t, tx, owner.AdminID, m, "none", 0)
	id := monitorReadStreak(t, tx, job, 1)
	check := func(t *testing.T, want ...string) {
		t.Helper()
		item := readTrend(t, tx, owner.AdminID, m.AccountID).Items[0]
		require.Equal(t, append([]string{}, want...), item.RecentRounds)
		require.False(t, item.ManualBusy)
		require.Empty(t, readTrend(t, tx, other.AdminID, m.AccountID).Items[0].RecentRounds)
	}
	check(t, "incorrect")
	for _, origin := range []string{"once", "scheduled", "retest"} {
		readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET origin=$2 WHERE id=$1", id, origin)
		check(t, "incorrect")
	}
	readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET model=model||'-2026-12-20'
		WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`, id)
	check(t, "incorrect")
	for _, tc := range []struct {
		name, sql, want string
	}{
		{"broken reverse link", "UPDATE candy_monitor_runs SET report_id=NULL WHERE id=$1", ""},
		{"broken forward link", "UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE monitor_run_id=$1", ""},
		{"wrong report owner", "UPDATE candy_evaluation_reports SET admin_id=$2 WHERE monitor_run_id=$1", ""},
		{"wrong account", "UPDATE candy_monitor_runs SET account_id=$3 WHERE id=$1", ""},
		{"wrong run owner", "UPDATE candy_monitor_runs SET admin_id=$2 WHERE id=$1", ""},
		{"wrong policy owner", "UPDATE candy_monitor_policies SET admin_id=$2 WHERE id=(SELECT policy_id FROM candy_monitor_runs WHERE id=$1)", ""},
		{"old report", "UPDATE candy_evaluation_reports SET created_at=NOW()-interval '91 days' WHERE monitor_run_id=$1", ""},
		{"model mismatch", "UPDATE candy_evaluation_rounds SET model='other' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)", "unverified"},
		{"effort mismatch", "UPDATE candy_evaluation_rounds SET effort='' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)", "unverified"},
		{"unknown grade", "UPDATE candy_evaluation_rounds SET version='future' WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)", "unverified"},
		{"wrong cached ID", `UPDATE candy_monitor_runs SET result=jsonb_set(result,'{run_id}','0') WHERE id=$1`, "unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readMonitorExec(t, tx, "SAVEPOINT invalid_link")
			defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT invalid_link")
			readMonitorExec(t, tx, tc.sql+" AND $2::bigint>0 AND $3::bigint>0", id, other.AdminID, sibling)
			if tc.want == "" {
				check(t)
			} else {
				check(t, tc.want)
			}
		})
	}
	check(t, "incorrect")
}

func startTrendObservation(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob) (int64, string) {
	t.Helper()
	report := uuid.NewString()
	var id int64
	require.NoError(t, tx.QueryRowContext(t.Context(), `INSERT INTO candy_monitor_runs
		(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,scheduled_for,window_end,
		    latest_start,retry_at,status,report_id,token,lease_until,started_at)
		VALUES($1,$2,'private marker',1,$3,$4,0,'once',NOW(),NOW()+interval '10 minutes',NOW(),NOW(),
		    'running',$5,$6,NOW()+interval '1 minute',NOW()) RETURNING id`,
		j.AdminID, j.PolicyID, j.AccountID, j.GroupID, report, uuid.NewString()).Scan(&id))
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,$2,$3,$4,$5,$6,$7,'random',2,'running',NOW()+interval '1 minute')`,
		report, j.AccountID, j.AdminID, id, j.Config.Model, j.UpstreamModel, j.Config.Effort)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,model,effort,dispatch_uncertain)
		VALUES($1,1,'random',$2,'{3,3,3,3,3,3}','private marker',11,4,7,'correct',TRUE,'11',$3,$4,false),
		      ($1,2,'random',$2,'{3,4,3,3,3,3}','private marker',11,4,7,'running',FALSE,NULL,'','',true)`,
		report, candy.Version, j.UpstreamModel, j.Config.Effort)
	return id, report
}

func TestCandyMonitorTrendObservationPartial(t *testing.T) {
	owner := candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	id, report := startTrendObservation(t, tx, j)
	// Finish records the last round before the runner closes the run.
	readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET status='failed',error_code='timeout',
	    called=true,dispatch_uncertain=false WHERE report_id=$1 AND number=2`, report)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET status='completed',lease_until=NULL WHERE id=$1`, report)
	check := func(t *testing.T, want ...string) {
		t.Helper()
		require.Equal(t, want, readTrend(t, tx, owner.AdminID, m.AccountID).Items[0].RecentRounds)
	}
	t.Run("waiting for runner", func(t *testing.T) {
		check(t, "correct", "failed")
	})
	t.Run("both scored before close", func(t *testing.T) {
		readMonitorExec(t, tx, "SAVEPOINT before_close")
		defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT before_close")
		readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET status='incorrect',answer='12',
		    model=$2,effort=$3,error_code='' WHERE report_id=$1 AND number=2`, report, j.UpstreamModel, j.Config.Effort)
		check(t, "correct", "incorrect")
	})
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET status='failed',reason='failed',
	    result=jsonb_build_object('run_id',id,'report_id',report_id,'status','failed','reason','failed'),
	    finished_at=NOW(),lease_until=NULL,token=NULL WHERE id=$1`, id)
	t.Run("second round timeout", func(t *testing.T) {
		check(t, "correct", "failed")
	})
	for _, tc := range []struct{ name, sql, first, second string }{
		{"expired", `UPDATE candy_monitor_runs SET status='expired',reason='lease_expired',result=NULL WHERE id=$1`, "correct", "failed"},
		{"unknown refusal", `UPDATE candy_monitor_runs SET reason='new_refusal' WHERE id=$1`, "unverified", "failed"},
		{"cached refusal", `UPDATE candy_monitor_runs SET result=jsonb_set(result,'{reason}','"duplicate_table"') WHERE id=$1`, "unverified", "failed"},
		{"wrong cached link", `UPDATE candy_monitor_runs SET result=jsonb_set(result,'{run_id}','0') WHERE id=$1`, "unverified", "failed"},
		{"scheduled pair", `UPDATE candy_monitor_runs SET origin='scheduled',sequence=1 WHERE id=$1`, "unverified", "failed"},
		{"retest pair", `UPDATE candy_monitor_runs SET origin='retest',sequence=1 WHERE id=$1`, "unverified", "failed"},
		{"model mismatch", `UPDATE candy_evaluation_rounds SET model='other' WHERE report_id=$2 AND number=1`, "unverified", "failed"},
		{"effort mismatch", `UPDATE candy_evaluation_rounds SET effort='' WHERE report_id=$2 AND number=1`, "unverified", "failed"},
		{"uncertain", `UPDATE candy_evaluation_rounds SET called=false,dispatch_uncertain=true WHERE report_id=$2 AND number=2`, "correct", "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readMonitorExec(t, tx, "SAVEPOINT partial")
			defer readMonitorExec(t, tx, "ROLLBACK TO SAVEPOINT partial")
			readMonitorExec(t, tx, tc.sql+" AND $1::bigint>0 AND $2::uuid IS NOT NULL", id, report)
			check(t, tc.first, tc.second)
		})
	}
	t.Run("observation-only scheduled revision", func(t *testing.T) {
		readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET origin='scheduled',sequence=1 WHERE id=$1`, id)
		readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET planned=3,status='cancelled' WHERE id=$1`, report)
		readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET config=jsonb_set(config,'{rounds}','3') WHERE id=$1`, j.PolicyID)
		require.NoError(t, monitorRevision(t.Context(), tx, j.PolicyID))
		readMonitorExec(t, tx, `UPDATE candy_monitor_policies SET version=2,config=jsonb_set(config,'{rounds}','2') WHERE id=$1`, j.PolicyID)
		check(t, "correct", "failed")
	})
}

func TestCandyMonitorTrendMixedActivity(t *testing.T) {
	owner := candyFixture(t)
	tx, m, _, _ := candyMembershipFixture(t)
	j := monitorReadFixture(t, tx, owner.AdminID, m)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
		(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at)
		VALUES($1,$2,$3,'m','m','medium','fixed',1,'completed',NOW()-interval '1 day')`, owner.ID, m.AccountID, owner.AdminID)
	readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer)
		VALUES($1,1,'fixed',$2,'{7,9,8,7,6,4}','private marker',21,9,12,'incorrect',TRUE,'22')`, owner.ID, candy.Version)
	id, report := startTrendObservation(t, tx, j)
	check := func(last string) {
		t.Helper()
		row := readTrend(t, tx, owner.AdminID, m.AccountID).Items[0]
		require.False(t, row.ManualBusy)
		require.Equal(t, []string{"incorrect", "correct", last}, row.RecentRounds)
	}
	check("running")
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET lease_until=NOW() WHERE id=$1`, id)
	check("uncertain")
	readMonitorExec(t, tx, `UPDATE candy_monitor_runs SET status='cancelled',reason='paused',finished_at=NOW(),
	    lease_until=NULL,token=NULL WHERE id=$1`, id)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_reports SET status='cancelled',lease_until=NULL WHERE id=$1`, report)
	readMonitorExec(t, tx, `UPDATE candy_evaluation_rounds SET status='cancelled',dispatch_uncertain=false
	    WHERE report_id=$1 AND number=2`, report)
	check("cancelled")
}

func TestCandyMonitorTrendControlVersion(t *testing.T) {
	owner, other := candyFixture(t), candyFixture(t)
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind, func(t *testing.T) {
			f := newContinuousControlFixture(t, kind, "standard", false, false)
			f.job.AdminID = owner.AdminID
			f.exec("UPDATE candy_monitor_policies SET admin_id=$2 WHERE id=$1", f.job.PolicyID, owner.AdminID)
			check := func(generation int64, schedulable int) {
				t.Helper()
				want := candy.MonitorTrend{AccountID: f.job.AccountID, RecentRounds: []string{},
					ControlVersion: fmt.Sprintf("%d:%d", generation, schedulable)}
				for _, admin := range []int64{owner.AdminID, other.AdminID} {
					require.Equal(t, []candy.MonitorTrend{want}, readTrend(t, f.tx, admin, f.job.AccountID).Items)
				}
			}
			before := f.initial.AccountGeneration
			check(before, 1)
			f.activate()
			delta, enabled := int64(1), 0
			if kind == "move" {
				// Versioned edit plus one destination insert and one source delete.
				delta, enabled = 3, 1
			}
			check(before+delta, enabled)
			// Private action edits are invisible even to the owner in this view.
			f.exec("UPDATE candy_monitor_actions SET version=version+1,policy_name='private marker' WHERE id=$1", f.job.ActionID)
			check(before+delta, enabled)
			f.restore()
			check(before+2*delta, 1)
		})
	}
}

func TestCandyMonitorTrendBoundaries(t *testing.T) {
	ctx, owner := t.Context(), candyFixture(t)
	tx := testTx(t)
	cmd := candy.MonitorCommand{Op: "summaries", SummaryView: "trend"}
	for _, ids := range [][]int64{nil, {}, {0}, {-1}, {1 << 53}, make([]int64, 101)} {
		cmd.AccountIDs = ids
		_, err := readMonitor(ctx, tx, owner.AdminID, cmd)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
	cmd.AccountIDs = []int64{owner.AccountID}
	_, err := readMonitor(candy.WithMonitorRun(ctx, 1), tx, owner.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = readMonitor(ctx, tx, 0, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	readMonitorExec(t, tx, "SET LOCAL enable_seqscan=off")
	var plan []byte
	require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON,COSTS OFF) "+candyMonitorTrendSQL,
		owner.AdminID, pq.Array(cmd.AccountIDs), candy.Version, candyTrendLimit).Scan(&plan))
	require.Contains(t, string(plan), "idx_candy_evaluation_history")
	require.Contains(t, string(plan), "candy_evaluation_rounds_pkey")
	require.NotContains(t, string(plan), "candy_monitor_actions")
	readMonitorExec(t, tx, "DELETE FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=$1", owner.AccountID)
	require.Equal(t, "0:1", readTrend(t, tx, owner.AdminID, owner.AccountID).Items[0].ControlVersion)
	readMonitorExec(t, tx, "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", owner.AccountID)
	require.Empty(t, readTrend(t, tx, owner.AdminID, owner.AccountID).Items)
	readMonitorExec(t, tx, "UPDATE users SET status='disabled' WHERE id=$1", owner.AdminID)
	_, err = readMonitor(ctx, tx, owner.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
}

// Exercise the real page limit with every row present. EXPLAIN ANALYZE uses
// normal planner settings. Assert cardinality, not hardware-dependent latency.
func TestCandyMonitorTrendFullPage(t *testing.T) {
	ctx, owner := t.Context(), candyFixture(t)
	tx := testTx(t)
	var ids []int64
	require.NoError(t, tx.QueryRowContext(ctx, `WITH page AS (
		INSERT INTO accounts(name,platform,type)
		SELECT 'trend-'||n,'openai','apikey' FROM generate_series(1,100) n RETURNING id
	) SELECT array_agg(id ORDER BY id DESC) FROM page`).Scan(pq.Array(&ids)))
	require.Len(t, ids, 100)
	readMonitorExec(t, tx, `WITH reports AS (
		INSERT INTO candy_evaluation_reports
			(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at)
		SELECT gen_random_uuid(),a,$2,'m','m','medium','fixed',1,
		       CASE WHEN n<=2 THEN 'cancelled' ELSE 'completed' END,NOW()-n*interval '1 minute'
		FROM unnest($1::bigint[]) a CROSS JOIN generate_series(1,27) n
		RETURNING id,status,created_at
	)
	INSERT INTO candy_evaluation_rounds
		(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output)
	SELECT id,1,'fixed',$3,'{7,9,8,7,6,4}','private prompt',21,9,12,
	       CASE WHEN created_at=NOW()-interval '3 minutes' THEN 'incorrect' ELSE 'correct' END,TRUE,
	       CASE WHEN created_at=NOW()-interval '3 minutes' THEN '22' ELSE '21' END,repeat('private answer',256)
	FROM reports WHERE status='completed'`, pq.Array(ids), owner.AdminID, candy.Version)
	page := readTrend(t, tx, owner.AdminID, ids...)
	require.Len(t, page.Items, 100)
	for i, row := range page.Items {
		require.Equal(t, ids[i], row.AccountID)
		require.Len(t, row.RecentRounds, 10)
		require.Equal(t, "incorrect", row.RecentRounds[9])
		for _, outcome := range row.RecentRounds[:9] {
			require.Equal(t, "correct", outcome)
		}
	}
	wire, err := json.Marshal(page)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "private")
	require.Less(t, len(wire), 32768)

	var plan []byte
	require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+candyMonitorTrendSQL,
		owner.AdminID, pq.Array(ids), candy.Version, candyTrendLimit).Scan(&plan))
	var plans []struct {
		Plan struct {
			Rows float64 `json:"Actual Rows"`
		} `json:"Plan"`
		Millis float64 `json:"Execution Time"`
	}
	require.NoError(t, json.Unmarshal(plan, &plans))
	require.Len(t, plans, 1)
	require.Equal(t, 1000.0, plans[0].Plan.Rows)
	t.Logf("100 accounts, 2700 reports, 2500 rounds, %.0f projected rows, %d JSON bytes, %.2f ms SQL", plans[0].Plan.Rows, len(wire), plans[0].Millis)
}
