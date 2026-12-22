//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Real database clock, deterministic future scheduler scans. No sleeping,
// live accounts, model server or unscoped grants.
func limitedContinuousFixture(t *testing.T, action string, retest bool, kind string) (*continuousEvidenceFixture, time.Time) {
	t.Helper()
	f := newContinuousEvidenceFixture(t, action, retest)
	scheduled := f.site.AsOf.UTC().Truncate(time.Second).Add(-5250 * time.Millisecond)
	at := scheduled.Add(301 * time.Second).Truncate(time.Second)
	f.limit = &candy.RateLimit{Kind: kind, Source: "http_429", ResetAt: &at}
	f.exec("UPDATE candy_monitor_targets SET next_due=$1", scheduled.Add(120*time.Second))
	f.terminalAt(scheduled, 3*time.Second, "rate_limited")
	f.check(`SELECT rate_limit_until=$1 AND decision='none' AND streak=0
		AND reason='rate_limited' AND next_due=$2 FROM candy_monitor_targets`, at, scheduled.Add(120*time.Second))
	return f, scheduled
}

func (f *continuousEvidenceFixture) limitQueue(at time.Time) []service.CandyMonitorJob {
	f.t.Helper()
	jobs, _, err := queueCandyPeriods(f.t.Context(), f.tx, at, 8)
	require.NoError(f.t, err)
	return jobs
}

func TestCandyLimitWaitPhaseAndRecovery(t *testing.T) {
	for _, action := range []string{"pause", "move"} {
		for _, retest := range []bool{false, true} {
			f, start := limitedContinuousFixture(t, action, retest, "requests")
			target := readRecoveryTarget(t, f)
			require.Equal(t, f.limit.ResetAt, target.WaitUntil)
			require.NotNil(t, target.LastAttempt)
			require.NotNil(t, target.NextDue)
			require.True(t, target.NextDue.Equal(start.Add(360*time.Second)))
			require.Equal(t, f.limit, target.LastAttempt.RateLimit)
			require.Zero(t, target.Streak)
			require.Equal(t, "failed", target.LastAttempt.Status)
			run := readMonitorAs[candy.MonitorRun](t, f.tx, f.job.AdminID, candy.MonitorCommand{Op: "run", ID: f.job.ID})
			require.Equal(t, f.limit, run.Result.RateLimit)
			require.Equal(t, f.limit, run.Report.Rounds[0].RateLimit)
			require.Zero(t, run.Result.Incorrect)
			require.Equal(t, 1, run.Result.Failed)
			require.Equal(t, 1, run.Result.Calls)
			for _, tick := range []int{119, 120, 120, 239, 240, 301, 359} {
				require.Empty(t, f.limitQueue(start.Add(time.Duration(tick)*time.Second)))
			}
			f.check("SELECT count(*)=1 AND bool_and(status='failed' AND lease_until IS NULL) FROM candy_monitor_runs")
			f.check("SELECT count(*)=1 AND bool_and(state='confirmed') FROM candy_monitor_reservations")
			f.check("SELECT schedulable=$1 FROM accounts", !retest || action == "move")
			jobs := f.limitQueue(start.Add(360 * time.Second))
			require.Len(t, jobs, 1)
			j := jobs[0]
			require.True(t, j.ScheduledFor.Equal(start.Add(360*time.Second)))
			require.Equal(t, f.job.Sequence+1, j.Sequence)
			require.Equal(t, f.job.ActionID, j.ActionID)
			require.Equal(t, f.job.Origin, j.Origin)
			require.Empty(t, j.Reason)
			f.check("SELECT rate_limit_until IS NULL AND next_due=$1 FROM candy_monitor_targets", start.Add(480*time.Second))
			if retest {
				f.check("SELECT state='removed' AND streak=0 AND decision='none' FROM candy_monitor_actions")
			}
		}
	}
}

func TestCandyLimitScopeInterruptions(t *testing.T) {
	f, start := limitedContinuousFixture(t, "pause", false, "usage")
	anchor := start.Add(120 * time.Second)
	f.exec("SAVEPOINT held")
	for _, change := range []string{
		"UPDATE candy_monitor_targets SET last_attempt=last_attempt-'rate_limit'",
		"UPDATE candy_monitor_targets SET rate_limit_until=rate_limit_until+interval '1 day'",
		"UPDATE candy_monitor_runs SET result=jsonb_set(result,'{rate_limit,kind}','\"rate\"'::jsonb)",
		"UPDATE candy_monitor_targets SET upstream_model='remapped'",
	} {
		f.exec(change)
		jobs := f.limitQueue(anchor)
		require.Len(t, jobs, 1, change)
		require.True(t, jobs[0].ScheduledFor.Equal(anchor))
		f.exec("ROLLBACK TO held")
	}
	// A real mapping edit increments the account generation on the same
	// row and must not transfer its old deadline to the replacement.
	f.exec("UPDATE accounts SET credentials=jsonb_build_object('model_mapping','{}'::jsonb)")
	require.NoError(t, reconcileContinuousTargets(t.Context(), f.tx, anchor))
	f.check("SELECT rate_limit_until IS NULL AND next_due=$1 FROM candy_monitor_targets", anchor)
	f.exec("ROLLBACK TO held")
	require.NoError(t, pauseCandyPolicies(t.Context(), f.tx, []int64{f.job.PolicyID}, f.job.AdminID, "paused"))
	f.check("SELECT next_due IS NULL AND rate_limit_until IS NULL FROM candy_monitor_targets")
	require.Nil(t, readRecoveryTarget(t, f).WaitUntil)
	f.exec("ROLLBACK TO held")
	jobs := f.limitQueue(start.Add(990 * time.Second))
	require.Len(t, jobs, 1)
	require.Equal(t, "window_closed", jobs[0].Reason)
	require.True(t, jobs[0].ScheduledFor.Equal(start.Add(360*time.Second)))
	f.check("SELECT next_due=$1 FROM candy_monitor_targets", start.Add(1080*time.Second))
}

func TestCandyLimitOnlyConfirmedNewerModel(t *testing.T) {
	f, start := limitedContinuousFixture(t, "pause", false, "usage")
	job := f.job
	addManual := func(created time.Time, upstream string) {
		id := uuid.NewString()
		q := continuousReportFor(job, false).Rounds[0]
		f.exec(`INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,'random',1,'completed',$7,$7::timestamptz+interval '2 seconds')`,
			id, job.AccountID, job.AdminID, job.Config.Model, upstream, job.Config.Effort, created)
		f.exec(`INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,
			status,called,answer,output,model,effort) VALUES($1,1,'random',$2,$3,$4,$5,$6,$7,'incorrect',true,$8,$9,$10,$11)`,
			id, q.Version, pq.Array(q.Numbers[:]), q.Prompt, q.Expected, q.Circles, q.Stars, q.Answer, q.Output, upstream, q.Effort)
	}
	// Read the target between a newer result and the next worker tick.
	// The dashboard must already show the original next tick, without
	// disclosing the time of the independent evaluation as a retry hint.
	f.exec("SAVEPOINT before_receipt")
	addManual(start.Add(3100*time.Millisecond), job.UpstreamModel)
	target := readRecoveryTarget(t, f)
	require.Nil(t, target.WaitUntil)
	require.NotNil(t, target.NextDue)
	require.True(t, target.NextDue.Equal(start.Add(120*time.Second)))
	require.Equal(t, f.limit, target.LastAttempt.RateLimit)
	require.Zero(t, target.Streak)
	f.exec("ROLLBACK TO before_receipt")
	addManual(start.Add(2*time.Second), job.UpstreamModel)
	addManual(start.Add(60*time.Second), "different")
	require.Empty(t, f.limitQueue(start.Add(120*time.Second)))
	addManual(start.Add(170*time.Second), job.UpstreamModel)
	jobs := f.limitQueue(start.Add(240 * time.Second))
	require.Len(t, jobs, 1)
	require.True(t, jobs[0].ScheduledFor.Equal(start.Add(240*time.Second)))
	// A successful dispatch with a wrong answer proves access only.
	f.check("SELECT rate_limit_until IS NULL AND streak=0 AND decision='none' FROM candy_monitor_targets")
	f.check("SELECT count(*)=0 FROM candy_monitor_actions")
}

func TestCandyLimitWaitSlowResponseAndSibling(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", false)
	f.job.Config.IntervalSeconds = 1
	cfg, err := json.Marshal(f.job.Config)
	require.NoError(t, err)
	f.exec("UPDATE candy_monitor_policies SET config=$1", cfg)
	f.exec("UPDATE candy_monitor_revisions SET config=$1", cfg)
	start := f.site.AsOf.UTC().Truncate(time.Second).Add(-3 * time.Second)
	until := start.Add(10 * time.Second)
	f.limit = &candy.RateLimit{Kind: "tokens", Source: "http_429", ResetAt: &until}
	f.exec("UPDATE candy_monitor_targets SET next_due=$1", start.Add(time.Second))
	f.terminalAt(start, 1100*time.Millisecond, "rate_limited")
	f.check("SELECT rate_limit_until=$1 FROM candy_monitor_targets", until)
	// A sibling joining the same dynamic policy is due immediately.
	sibling := f.job.AccountID + 1
	f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'sibling','openai','apikey')", sibling)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", sibling, f.job.GroupID)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
		SELECT policy_id,$1,account_generation,group_generation,upstream_model,$2 FROM candy_monitor_targets`, sibling, start.Add(2*time.Second))
	jobs := f.limitQueue(start.Add(2 * time.Second))
	require.Len(t, jobs, 1)
	require.Equal(t, sibling, jobs[0].AccountID)
	f.check("SELECT rate_limit_until=$1 AND sequence=1 FROM candy_monitor_targets WHERE account_id=$2", until, f.job.AccountID)
	f.exec("UPDATE candy_monitor_targets SET next_due=NULL WHERE account_id=$1", sibling)
	f.exec("UPDATE candy_monitor_runs SET status='cancelled',finished_at=scheduled_for WHERE account_id=$1", sibling)
	jobs = f.limitQueue(until)
	require.Len(t, jobs, 1)
	require.Equal(t, f.job.AccountID, jobs[0].AccountID)
	require.True(t, jobs[0].ScheduledFor.Equal(until))
}

// More simultaneous refusals than a reconciliation batch plus a full FIFO
// lookahead must not block the first healthy member, even at concurrency 1.
func TestCandyLimitWaitBacklogLeavesRoomForHealthyTarget(t *testing.T) {
	f, start := limitedContinuousFixture(t, "pause", false, "requests")
	due := start.Add(120 * time.Second)
	healthy := f.job.AccountID + 300
	f.exec(`INSERT INTO accounts(id,name,platform,type)
		SELECT i,'sibling-'||i,'openai','apikey' FROM generate_series($1::bigint+1,$2::bigint) i`, f.job.AccountID, healthy)
	f.exec(`INSERT INTO account_groups(account_id,group_id)
		SELECT id,$3 FROM accounts WHERE id>$1 AND id<=$2`, f.job.AccountID, healthy, f.job.GroupID)
	// Each limited target references its own real run ID and matching result.
	f.exec(`WITH copies AS (
		    SELECT nextval(pg_get_serial_sequence('candy_monitor_runs','id')) AS id,
		           gen_random_uuid() AS report_id,i AS account_id
		    FROM generate_series($1::bigint+1,$2::bigint-1) i
		), runs AS (
		    INSERT INTO candy_monitor_runs
		    (id,admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,scheduled_for,
		     window_end,latest_start,retry_at,status,reason,report_id,started_at,finished_at,result)
		    SELECT c.id,m.admin_id,m.policy_id,m.policy_name,m.version,c.account_id,m.group_id,m.sequence,m.origin,
		           m.scheduled_for,m.window_end,m.latest_start,m.retry_at,m.status,m.reason,c.report_id,
		           m.started_at,m.finished_at,m.result||jsonb_build_object('run_id',c.id,'report_id',c.report_id)
		    FROM candy_monitor_runs m CROSS JOIN copies c WHERE m.id=$3
		    RETURNING account_id,result
		)
		INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,
		    next_due,sequence,last_sequence,last_attempt,reason,rate_limit_until)
		SELECT t.policy_id,r.account_id,t.account_generation,t.group_generation,t.upstream_model,
		       t.next_due,t.sequence,t.last_sequence,r.result,t.reason,t.rate_limit_until
		FROM candy_monitor_targets t CROSS JOIN runs r WHERE t.account_id=$1`, f.job.AccountID, healthy, f.job.ID)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
		SELECT policy_id,$2,account_generation,group_generation,upstream_model,next_due FROM candy_monitor_targets
		WHERE account_id=$1`, f.job.AccountID, healthy)
	jobs, _, err := queueCandyPeriods(t.Context(), f.tx, due, 1)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, healthy, jobs[0].AccountID)
	require.True(t, jobs[0].ScheduledFor.Equal(due))
	require.Empty(t, jobs[0].Reason)
	require.NoError(t, advanceCandyLimitWaits(t.Context(), f.tx, due))
	f.check(`SELECT count(*)=300 AND bool_and(next_due=$1 AND sequence=1) FROM candy_monitor_targets
		WHERE rate_limit_until IS NOT NULL`, start.Add(240*time.Second))
	f.check("SELECT count(*)=301 FROM candy_monitor_runs")
}
