//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// The scheduler scans an entire site. Shadow the migrated tables on this
// rollback-only connection, including the real CHECKs and partial indexes,
// so neither prior test runs nor the disabled site default are disturbed.
type candyScheduleFixture struct {
	t   *testing.T
	tx  *sql.Tx
	now time.Time
}

func newCandyScheduleFixture(t *testing.T) *candyScheduleFixture {
	t.Helper()
	f := &candyScheduleFixture{t: t, tx: testTx(t)}
	for _, name := range []string{
		"candy_monitor_settings", "candy_monitor_policies", "candy_monitor_revisions",
		"candy_monitor_targets", "candy_monitor_runs", "candy_monitor_actions", "candy_evaluation_reports", "account_groups",
	} {
		id := pq.QuoteIdentifier(name)
		f.exec("CREATE TEMP TABLE " + id + " (LIKE public." + id + " INCLUDING ALL) ON COMMIT DROP")
	}
	f.exec("INSERT INTO candy_monitor_settings(singleton,enabled) VALUES(true,true)")
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT clock_timestamp()").Scan(&f.now))
	f.now = f.now.UTC()
	return f
}

func (f *candyScheduleFixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.tx.ExecContext(f.t.Context(), q, args...)
	require.NoError(f.t, err)
}

func (f *candyScheduleFixture) add(policyID int64, due time.Time, accounts ...int64) {
	f.t.Helper()
	config := candy.MonitorConfig{
		Name: "test", GroupID: policyID + 1000, AccountIDs: accounts, Mode: "random", Rounds: 2, Model: "model-a", Effort: "high",
		IntervalMinutes: 360, WindowMinutes: 10, Timezone: "UTC", EndHour: 24, DailyBudget: 80, DurationDays: 7, AcceptUnknownCost: true,
	}
	raw, err := json.Marshal(config)
	require.NoError(f.t, err)
	f.exec(`INSERT INTO candy_monitor_policies(id,admin_id,group_id,name,state,config,run_mode,expires_at)
			VALUES($1,9,$2,'test','enabled',$3::jsonb,'standard',$4)`, policyID, config.GroupID, string(raw), f.now.Add(7*24*time.Hour))
	require.NoError(f.t, monitorRevision(f.t.Context(), f.tx, policyID))
	for _, id := range accounts {
		f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", id, config.GroupID)
		f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
			VALUES($1,$2,1,1,'upstream-a',$3)`, policyID, id, due)
	}
}

func (f *candyScheduleFixture) poll(limit int) []service.CandyMonitorJob {
	f.t.Helper()
	batch, err := dueCandyMonitorTx(f.t.Context(), f.tx, limit)
	require.NoError(f.t, err)
	return batch.Jobs
}

func TestCandyMonitorScheduleIdempotentAndLeaseNeutral(t *testing.T) {
	ctx := t.Context()
	f := newCandyScheduleFixture(t)
	due := f.now.Add(-time.Minute)
	f.add(10, due, 21)
	f.exec("UPDATE candy_monitor_settings SET enabled=false")
	require.Empty(t, f.poll(4))
	var count int
	require.NoError(t, f.tx.QueryRowContext(ctx, "SELECT count(*) FROM candy_monitor_runs").Scan(&count))
	require.Zero(t, count)
	f.exec("UPDATE candy_monitor_settings SET enabled=true")
	jobs := f.poll(4)
	require.Len(t, jobs, 1)
	j := jobs[0]
	require.Equal(t, "scheduled", j.Origin)
	require.EqualValues(t, 1, j.Sequence)
	require.EqualValues(t, 9, j.AdminID)
	require.EqualValues(t, 1010, j.GroupID)
	require.Equal(t, "model-a", j.Config.Model)
	require.Equal(t, "upstream-a", j.UpstreamModel)
	require.Equal(t, "standard", j.RunMode)
	require.Empty(t, j.Token)
	require.Empty(t, j.ReportID)
	require.Empty(t, j.Reason)
	require.True(t, j.ScheduledFor.Equal(due))
	require.True(t, j.WindowEnd.Equal(due.Add(10*time.Minute)))
	require.True(t, j.LatestStart.Equal(due.Add(6*time.Minute)))

	// Simulate a restored stale target pointer. The unique period already
	// exists, so do not duplicate the pending row or increment sequence.
	f.exec("UPDATE candy_monitor_targets SET next_due=$1", due)
	require.Equal(t, jobs, f.poll(4))
	var next time.Time
	var sequence int64
	require.NoError(t, f.tx.QueryRowContext(ctx, "SELECT next_due,sequence FROM candy_monitor_targets").Scan(&next, &sequence))
	require.EqualValues(t, 1, sequence)
	require.True(t, next.Equal(due.Add(6*time.Hour)))
	f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp()+interval '1 minute'")
	require.Empty(t, f.poll(4))

	token, reportID := uuid.NewString(), uuid.NewString()
	f.exec(`UPDATE candy_monitor_runs SET status='running',token=$1,report_id=$2,
		lease_until=clock_timestamp()+interval '1 minute',started_at=clock_timestamp()`, token, reportID)
	f.exec(`UPDATE candy_monitor_policies SET config=jsonb_set(config,'{model}','"different"')`)
	running, err := loadCandyMonitorJob(ctx, f.tx, j.ID, true)
	require.NoError(t, err)
	require.Equal(t, token, running.Token)
	require.Equal(t, reportID, running.ReportID)
	require.Equal(t, "model-a", running.Config.Model, "the immutable revision wins")
	f.exec("UPDATE candy_monitor_runs SET status='completed',lease_until=NULL,token=NULL")
	_, err = loadCandyMonitorJob(ctx, f.tx, j.ID, false)
	require.ErrorIs(t, err, candy.ErrNotFound)
}

func TestCandyMonitorScheduleRetestWinsOverlappingGroups(t *testing.T) {
	f := newCandyScheduleFixture(t)
	due := f.now.Add(-time.Minute)
	f.add(11, due, 21)
	f.add(12, due, 21)
	f.exec(`INSERT INTO candy_monitor_actions(id,policy_id,policy_name,admin_id,account_id,group_id,account_generation,
		group_generation,state,sync,original_priority,original_created_at,retest_until,evidence_run_ids,retained_group_ids)
		VALUES(44,12,'test',9,21,1012,1,1,'removed','synced',7,now(),clock_timestamp()+interval '1 day','{1,2,3}','{8}')`)
	f.exec("UPDATE candy_monitor_targets SET action_id=44 WHERE policy_id=12")
	jobs := f.poll(1)
	require.Len(t, jobs, 1)
	require.Equal(t, "retest", jobs[0].Origin)
	require.EqualValues(t, 44, jobs[0].ActionID)
	require.Empty(t, jobs[0].Reason)
	// A second scan finds the other group's period while the winner waits.
	jobs = f.poll(4)
	require.Len(t, jobs, 2)
	require.Equal(t, "retest", jobs[0].Origin)
	require.Equal(t, "scheduled", jobs[1].Origin)
	require.Equal(t, "overlap_skipped", jobs[1].Reason)
	var dbNow time.Time
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT clock_timestamp()").Scan(&dbNow))
	require.True(t, jobs[1].LatestStart.Before(dbNow))
	f.exec(`UPDATE candy_monitor_runs SET status='completed',started_at=clock_timestamp() WHERE policy_id=12`)
	f.exec("UPDATE candy_monitor_runs SET status='skipped' WHERE policy_id=11")
	f.add(13, due.Add(time.Second), 21)
	jobs = f.poll(4)
	require.Len(t, jobs, 1)
	require.Equal(t, "overlap_skipped", jobs[0].Reason, "a completed winner still owns this overlapping window")
}

func TestCandyMonitorSchedulePreservesExpiredAndInvalidPeriods(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.add(11, f.now.Add(-7*time.Hour), 21)
	f.add(12, f.now.Add(-time.Minute), 22)
	f.add(13, f.now.Add(-time.Minute), 23)
	f.add(14, f.now.Add(-time.Minute), 24)
	f.exec("UPDATE candy_monitor_targets SET action_id=123 WHERE policy_id=12")
	f.exec(`UPDATE candy_monitor_policies SET config=jsonb_set(config,'{timezone}','"Invalid/Timezone"') WHERE id=13`)
	f.exec("UPDATE candy_monitor_policies SET state='paused' WHERE id=14")
	jobs := f.poll(4)
	require.Len(t, jobs, 3)
	reasons := map[int64]string{}
	var now time.Time
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT clock_timestamp()").Scan(&now))
	for _, j := range jobs {
		require.True(t, j.LatestStart.Before(now))
		require.EqualValues(t, 1, j.Sequence)
		reasons[j.PolicyID] = j.Reason
	}
	require.Equal(t, map[int64]string{11: "window_closed", 12: "authorization_expired", 13: "config_changed"}, reasons)
	var next time.Time
	require.NoError(t, f.tx.QueryRowContext(t.Context(), "SELECT next_due FROM candy_monitor_targets WHERE policy_id=11").Scan(&next))
	require.True(t, next.Equal(f.now.Add(-time.Hour)))
}

func TestCandyMonitorScheduleOnceSkipsRemovedBusyAndClosed(t *testing.T) {
	ctx := t.Context()
	f := newCandyScheduleFixture(t)
	next := f.now.Add(time.Hour)
	f.add(10, next, 101, 102, 103, 104, 105)
	f.exec("DELETE FROM account_groups WHERE account_id=105")
	f.exec("UPDATE candy_monitor_targets SET sequence=7")
	f.exec("UPDATE candy_monitor_targets SET action_id=99 WHERE account_id=102")
	f.exec(`INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,lease_until)
		VALUES($1,103,9,'x','x','high','random',2,'running',clock_timestamp()+interval '1 minute')`, uuid.NewString())
	f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,
		origin,scheduled_for,window_end,latest_start,retry_at,status)
		VALUES(9,10,'test',1,104,1010,7,'scheduled',$1,$2,$2,$2,'pending')`, f.now, next)
	require.ErrorIs(t, enqueueCandyOnce(ctx, f.tx, 8, 10, 1, f.now), candy.ErrNotFound)
	require.ErrorIs(t, enqueueCandyOnce(ctx, f.tx, 9, 10, 2, f.now), candy.ErrConflict)
	f.exec("UPDATE candy_monitor_settings SET enabled=false")
	require.ErrorIs(t, enqueueCandyOnce(ctx, f.tx, 9, 10, 1, f.now), candy.ErrConflict)
	f.exec("UPDATE candy_monitor_settings SET enabled=true")
	require.NoError(t, enqueueCandyOnce(ctx, f.tx, 9, 10, 1, f.now))
	require.ErrorIs(t, enqueueCandyOnce(ctx, f.tx, 9, 10, 1, f.now), candy.ErrConflict)
	jobs := f.poll(4)
	require.Len(t, jobs, 1)
	require.Equal(t, "once", jobs[0].Origin)
	require.EqualValues(t, 101, jobs[0].AccountID)
	require.Zero(t, jobs[0].Sequence)
	var count int
	require.NoError(t, f.tx.QueryRowContext(ctx, `SELECT count(*) FROM candy_monitor_targets
		WHERE sequence=7 AND next_due=$1`, next).Scan(&count))
	require.Equal(t, 5, count)
	f.exec("UPDATE candy_monitor_runs SET status='completed' WHERE origin='once'")
	f.exec(`UPDATE candy_monitor_policies SET config=config||'{"start_hour":1,"end_hour":2}'::jsonb`)
	noon := time.Date(f.now.Year(), f.now.Month(), f.now.Day(), 12, 0, 0, 0, time.UTC)
	require.ErrorIs(t, enqueueCandyOnce(ctx, f.tx, 9, 10, 1, noon), candy.ErrConflict)
}

func TestCandyMonitorScheduleRotationAndRetryDeadline(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.add(10, f.now.Add(-time.Minute), 21, 22, 23)
	f.exec(`UPDATE candy_monitor_targets SET last_valid='{"at":"2026-02-01T00:00:00Z"}' WHERE account_id=21`)
	f.exec(`UPDATE candy_monitor_targets SET last_valid='{"at":"2026-01-01T00:00:00Z"}' WHERE account_id=23`)
	for _, id := range []int64{22, 23, 21} {
		jobs := f.poll(1)
		require.Len(t, jobs, 1)
		require.Equal(t, id, jobs[0].AccountID)
		f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp()+interval '1 minute' WHERE id=$1", jobs[0].ID)
	}
	require.Empty(t, f.poll(4))
	f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp()")
	jobs := f.poll(2)
	require.Len(t, jobs, 2)
	require.EqualValues(t, 22, jobs[0].AccountID)
	require.EqualValues(t, 23, jobs[1].AccountID)
}
