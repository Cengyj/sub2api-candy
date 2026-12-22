//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorBatchLeaseHintsNeverGrantDispatch(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	f.exec("UPDATE candy_monitor_settings SET concurrency=1")
	f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'other','openai','apikey')", f.account+1)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account+1, workerGroup)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, true))
	batch, err := f.first.ScanDue(ctx, 16)
	require.NoError(t, err)
	require.Len(t, batch.Jobs, 2)
	require.Empty(t, batch.Leased)
	require.Equal(t, 1, batch.Concurrency)
	require.False(t, batch.AsOf.Before(batch.Jobs[0].ScheduledFor))
	job := f.continuousClaim(batch.Jobs[0], cfg.Model)
	pending := batch.Jobs[1]
	peer, err := f.second.ScanDue(ctx, 16)
	require.NoError(t, err)
	require.Equal(t, []int64{job.ID}, peer.Leased)
	require.Equal(t, []service.CandyMonitorJob{pending}, peer.Jobs)

	// Claim must reject a stale free-slot snapshot, even with valid preflight.
	check, err := f.first.(service.CandyContinuousCheckSource).ContinuousCheck(ctx, pending)
	require.NoError(t, err)
	check.Capacity.Allowed, check.Capacity.UpstreamModel = true, cfg.Model
	claimed, err := f.first.Claim(ctx, pending, check, "")
	require.NoError(t, err)
	require.Nil(t, claimed)
	f.continuousQuery("SELECT count(*)=1 FROM candy_monitor_runs WHERE lease_until IS NOT NULL")
	f.continuousQuery("SELECT status='pending' AND reason='cluster_busy' FROM candy_monitor_runs WHERE id=$1", pending.ID)
	// Until recovery clears the lease, simple expiry is not free capacity.
	f.exec("UPDATE candy_monitor_runs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", job.ID)
	f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp() WHERE id=$1", pending.ID)
	peer, err = f.second.ScanDue(ctx, 16)
	require.NoError(t, err)
	require.Equal(t, []int64{job.ID}, peer.Leased)
	require.Len(t, peer.Jobs, 1)
}

func TestCandyMonitorBatchRetestAndClosedBeyondLookahead(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.add(11, f.now.Add(time.Hour), 21)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model)
		SELECT 11,id,1,1,'model-a' FROM generate_series(22,88) id`)
	f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,
		sequence,origin,scheduled_for,window_end,latest_start,retry_at,status)
		SELECT 9,11,'batch',1,id,1011,1,CASE WHEN id=86 THEN 'retest' ELSE 'scheduled' END,
			$1::timestamptz-interval '2 seconds', $1::timestamptz+interval '5 minutes',
			CASE WHEN id>=87 THEN $1::timestamptz-interval '1 second' ELSE $1::timestamptz+interval '1 minute' END,
			CASE WHEN id=88 THEN $1::timestamptz+interval '1 minute' ELSE $1::timestamptz END,'pending'
		FROM generate_series(21,88) id ORDER BY id`, f.now)
	batch, err := dueCandyMonitorTx(t.Context(), f.tx, 16)
	require.NoError(t, err)
	require.Len(t, batch.Jobs, 17)
	require.EqualValues(t, 86, batch.Jobs[0].AccountID)
	require.Equal(t, "retest", batch.Jobs[0].Origin)
	require.EqualValues(t, 87, batch.Jobs[16].AccountID)
	require.True(t, batch.AsOf.After(batch.Jobs[16].LatestStart))
	for _, j := range batch.Jobs {
		require.NotEqualValues(t, 88, j.AccountID, "never bypass retry time")
	}
}

func TestCandyMonitorBatchNextDueWithNoJobs(t *testing.T) {
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, true))
	ctx := t.Context()
	var next time.Time
	require.NoError(t, f.db.QueryRowContext(ctx, `UPDATE candy_monitor_targets
		SET next_due=clock_timestamp()+interval '950 milliseconds' WHERE policy_id=$1
		RETURNING next_due`, f.policy).Scan(&next))
	batch, err := f.second.ScanDue(ctx, 16)
	require.NoError(t, err)
	require.Empty(t, batch.Jobs)
	require.True(t, next.Equal(batch.NextDue))
	require.True(t, batch.NextDue.After(batch.AsOf))
	f.exec("UPDATE candy_monitor_targets SET next_due=clock_timestamp()+interval '1 minute' WHERE policy_id=$1", f.policy)
	batch, err = f.first.ScanDue(ctx, 16)
	require.NoError(t, err)
	require.Empty(t, batch.Jobs)
	require.True(t, batch.NextDue.IsZero())
	f.continuousQuery("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_runs WHERE policy_id=$1)", f.policy)
}

func TestCandyMonitorSettingsClockFollowsLockWait(t *testing.T) {
	f := newCandyWorkerFixture(t)
	ctx := t.Context()
	writer := candyGuardTestTx(t, f.db)
	reader := candyGuardTestTx(t, f.db)
	old, err := monitorSettingsTx(ctx, reader, false)
	require.NoError(t, err)
	_, err = writer.ExecContext(ctx, "UPDATE candy_monitor_settings SET version=version+1 WHERE singleton")
	require.NoError(t, err)
	var pid int
	require.NoError(t, reader.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	done := make(chan struct{})
	var locked, readErr = old, error(nil)
	go func() {
		defer close(done)
		locked, readErr = monitorSettingsTx(ctx, reader, true)
	}()
	defer func() {
		_ = writer.Rollback()
		<-done
	}()
	// No sleeps or reliance on host time: observe the actual row-lock wait.
	require.Eventually(t, func() bool {
		var waiting bool
		return writer.QueryRowContext(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", pid).Scan(&waiting) == nil && waiting
	}, 3*time.Second, 5*time.Millisecond)
	var beforeRelease time.Time
	require.NoError(t, writer.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&beforeRelease))
	require.NoError(t, writer.Commit())
	<-done
	require.NoError(t, readErr)
	require.Equal(t, old.Version+1, locked.Version)
	require.False(t, locked.AsOf.Before(beforeRelease))
}

func TestCandyMonitorBatchPrioritizesRetestBeforeEnqueue(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.add(11, f.now, 1)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
		SELECT 11,id,1,1,'model-a',$1 FROM generate_series(2,64) id`, f.now)
	f.add(12, f.now, 65)
	f.exec(`INSERT INTO candy_monitor_actions(id,policy_id,policy_name,admin_id,account_id,group_id,account_generation,
		group_generation,state,sync,original_priority,original_created_at,retest_until,evidence_run_ids,retained_group_ids)
		VALUES(44,12,'test',9,65,1012,1,1,'removed','synced',7,now(),clock_timestamp()+interval '1 day','{1,2,3}','{8}')`)
	f.exec("UPDATE candy_monitor_targets SET action_id=44 WHERE policy_id=12")
	jobs := f.poll(16)
	require.Len(t, jobs, 16)
	require.Equal(t, "retest", jobs[0].Origin)
	require.EqualValues(t, 65, jobs[0].AccountID)
	require.EqualValues(t, 44, jobs[0].ActionID)
	seen := map[int64]bool{}
	for _, j := range jobs {
		require.False(t, seen[j.AccountID])
		seen[j.AccountID] = true
	}
}

func TestCandyMonitorClaimReservationWaitCrossesCutoff(t *testing.T) {
	f := newCandyWorkerFixture(t)
	ctx := t.Context()
	f.activate()
	j := f.due()
	f.exec(`CREATE SEQUENCE saw_reservation;
		CREATE FUNCTION wait_until_cutoff() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('saw_reservation');
			PERFORM pg_sleep_until(latest_start + interval '1 millisecond')
				FROM candy_monitor_runs WHERE id=NEW.run_id;
			RETURN NEW;
		END $$;
		CREATE TRIGGER late_reservation BEFORE INSERT ON candy_monitor_reservations
			FOR EACH ROW EXECUTE FUNCTION wait_until_cutoff()`)
	f.exec("UPDATE candy_monitor_runs SET latest_start=clock_timestamp()+interval '750 millisecond' WHERE id=$1", j.ID)
	job, err := f.second.Claim(ctx, j, f.check(), "")
	require.ErrorIs(t, err, candy.ErrConflict)
	require.Nil(t, job)
	f.continuousQuery("SELECT is_called FROM saw_reservation")
	f.continuousQuery("SELECT NOT EXISTS(SELECT 1 FROM candy_evaluation_reports WHERE monitor_run_id=$1)", j.ID)
	f.continuousQuery("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_reservations WHERE run_id=$1)", j.ID)
	f.continuousQuery("SELECT status='pending' AND token IS NULL AND started_at IS NULL FROM candy_monitor_runs WHERE id=$1", j.ID)
	job, err = f.first.Claim(ctx, j, f.check(), "")
	require.NoError(t, err)
	require.Nil(t, job)
	f.status(j.ID, "skipped", "window_closed")
	f.budget(0, 0, 0, 0)
}

func TestCandyMonitorBatchLiveBehindExpiredQueue(t *testing.T) {
	f := newCandyScheduleFixture(t)
	f.add(11, f.now.Add(time.Hour), 1)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model)
		SELECT 11,id,1,1,'model-a' FROM generate_series(2,69) id`)
	f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,
		sequence,origin,scheduled_for,window_end,latest_start,retry_at,status)
		SELECT 9,11,'batch',1,id,1011,1,CASE WHEN id=67 THEN 'retest' ELSE 'scheduled' END,
		    CASE WHEN id=69 THEN $1::timestamptz+interval '1 minute' ELSE $1::timestamptz-interval '1 minute' END,
		    $1::timestamptz+interval '5 minutes',
		    CASE WHEN id<=64 THEN $1::timestamptz-interval '1 second' ELSE $1::timestamptz+interval '2 minutes' END,
		    CASE WHEN id=68 THEN $1::timestamptz+interval '1 minute' ELSE $1::timestamptz END,'pending'
		FROM generate_series(1,69) id ORDER BY id`, f.now)
	got := f.poll(16)
	require.Len(t, got, 32)
	require.EqualValues(t, 67, got[0].AccountID, "retests keep priority")
	require.EqualValues(t, 65, got[1].AccountID, "do not hide a live observation behind expired work")
	require.EqualValues(t, 66, got[2].AccountID)
	seen := make(map[int64]bool)
	for _, job := range got {
		require.False(t, seen[job.ID])
		seen[job.ID] = true
		require.LessOrEqual(t, job.AccountID, int64(67), "honour scheduled_for and retry_at")
	}
	for _, job := range got[3:] {
		require.True(t, job.LatestStart.Before(f.now), "keep settling expired work")
	}
}

func TestCandyContinuousBatchKeepsDecisionWindow(t *testing.T) {
	ctx := t.Context()
	for _, retest := range []bool{false, true} {
		event := "removed"
		if retest {
			event = "restored"
		}
		t.Run(event, func(t *testing.T) {
			f := newContinuousEvidenceFixture(t, "pause", retest)
			step := time.Duration(f.job.Config.IntervalSeconds) * time.Second
			tick := f.site.AsOf
			threshold, decision := continuousThreshold(f.job)
			for n := threshold; n > 1; n-- {
				f.terminalAt(tick.Add(-step*time.Duration(n)), 2*time.Second, "")
			}
			// The last report was recorded just before the next tick. The
			// scheduler can acquire the site row before Decide does.
			f.terminalAt(tick.Add(-step), step-time.Millisecond, "")
			f.exec("UPDATE candy_monitor_targets SET next_due=$1", tick)
			f.check("SELECT decision=$1 AND sequence=last_sequence FROM candy_monitor_targets", decision)
			check := f.preflight()
			jobs, wake, err := queueCandyPeriods(ctx, f.tx, tick, 16)
			require.NoError(t, err)
			require.Empty(t, jobs, "do not invalidate a threshold while its owner is deciding")
			// A different replica or a slow prior check may no longer have a
			// fast timer. Even an empty scan then needs a bounded retry hint.
			require.True(t, wake.After(tick) && !wake.After(tick.Add(250*time.Millisecond)))
			f.check("SELECT sequence=last_sequence AND next_due=$1 FROM candy_monitor_targets", tick)

			// A lost worker cannot pin this sequence or move the deadline.
			plans, wake, err := candyDuePlans(ctx, f.tx, tick.Add(250*time.Millisecond), 16)
			require.NoError(t, err)
			require.Len(t, plans, 1)
			require.True(t, plans[0].Due.Equal(tick))
			require.True(t, wake.IsZero())
			require.Empty(t, plans[0].Reason)

			// A future timestamp after a backwards wall-clock adjustment
			// must not become an unbounded hold.
			f.exec("SAVEPOINT clock_jump")
			f.exec("UPDATE candy_monitor_runs SET finished_at=$1 WHERE id=$2", tick.Add(time.Hour), f.job.ID)
			plans, _, err = candyDuePlans(ctx, f.tx, tick, 16)
			require.NoError(t, err)
			require.Len(t, plans, 1)
			require.Equal(t, "overlap_skipped", plans[0].Reason)
			f.exec("ROLLBACK TO SAVEPOINT clock_jump")
			require.NoError(t, continuousDecision(ctx, f.tx, f.job, f.site, check))
			f.check("SELECT count(*)=1 FROM candy_monitor_events WHERE kind=$1 AND run_id=$2", event, f.job.ID)
			jobs, wake, err = queueCandyPeriods(ctx, f.tx, f.site.AsOf, 16)
			require.NoError(t, err)
			require.Len(t, jobs, 1, "a committed decision releases the next tick immediately")
			require.True(t, wake.IsZero())
			require.True(t, jobs[0].ScheduledFor.Equal(tick))
			require.Equal(t, f.job.Sequence+1, jobs[0].Sequence)
			require.Equal(t, !retest, jobs[0].ActionID > 0)
		})
	}
}
