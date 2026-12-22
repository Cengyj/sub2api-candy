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

// Persist the actual writer output. The second cycle has full score
// counters, but the legacy model echo is missing or the new table repeats.
func monitorReadRejectedCycle(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob) int64 {
	t.Helper()
	ctx := t.Context()
	var now time.Time
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT NOW()").Scan(&now))
	interval := 6 * time.Hour
	if j.Config.Continuous() {
		interval = time.Duration(j.Config.IntervalSeconds) * time.Second
	}
	for n := 1; n <= 2; n++ {
		j.Sequence, j.ReportID = int64(n), uuid.NewString()
		j.ScheduledFor = now.Add(-10*time.Second - time.Duration(2-n)*interval)
		j.WindowEnd = j.ScheduledFor.Add(3 * time.Minute)
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,origin,
				scheduled_for,window_end,latest_start,retry_at,status,report_id,started_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,'scheduled',$8,$9,$8,$8,'pending',$10,$8) RETURNING id`,
			j.AdminID, j.PolicyID, j.Config.Name, j.Version, j.AccountID, j.GroupID, j.Sequence,
			j.ScheduledFor, j.WindowEnd, j.ReportID).Scan(&j.ID))
		readMonitorExec(t, tx, "UPDATE candy_monitor_targets SET sequence=$2 WHERE policy_id=$1", j.PolicyID, j.Sequence)
		sample := j
		sample.Sequence = 1 // Generate the same table on both cycles.
		r := continuousReportFor(sample, !j.Config.Continuous())
		if !j.Config.Continuous() {
			sample.Sequence++
			q := continuousReportFor(sample, true).Rounds[0]
			q.Number = 2
			if n == 2 {
				q.Model = ""
			}
			r.Planned, r.Rounds = 2, append(r.Rounds, q)
			r.Summarize()
		}
		readMonitorExec(t, tx, `INSERT INTO candy_evaluation_reports
			(id,account_id,admin_id,monitor_run_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,'random',$8,'completed',$9,$10)`,
			r.ID, j.AccountID, j.AdminID, j.ID, r.Model, r.UpstreamModel, r.Effort, r.Planned, r.CreatedAt, r.UpdatedAt)
		for _, q := range r.Rounds {
			readMonitorExec(t, tx, `INSERT INTO candy_evaluation_rounds
				(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output,model,effort)
				VALUES($1,$2,'random',$3,$4,$5,$6,$7,$8,$9,TRUE,$10,$11,$12,$13)`,
				r.ID, q.Number, q.Version, pq.Array(q.Numbers[:]), q.Prompt, q.Expected, q.Circles, q.Stars, q.Status,
				q.Answer, q.Output, q.Model, q.Effort)
		}
		site := candy.MonitorSettings{Enabled: true, AsOf: r.UpdatedAt}
		require.NoError(t, monitorTerminal(ctx, tx, j, site, "completed", "", r))
	}
	return j.ID
}

func TestCandyMonitorReadRejectedScoreAfterStop(t *testing.T) {
	for _, tc := range []struct {
		stop, rejected string
		continuous     bool
	}{
		{"paused", "unverified_model", false},
		{"emergency_stop", "duplicate_table", true},
	} {
		t.Run(tc.stop, func(t *testing.T) {
			ctx, owner := t.Context(), candyFixture(t)
			tx, member, _, _ := candyMembershipFixture(t)
			var j service.CandyMonitorJob
			if tc.continuous {
				j = monitorReadContinuousFixture(t, tx, owner.AdminID, member, "none", 0)
			} else {
				j = monitorReadFixture(t, tx, owner.AdminID, member)
			}
			id := monitorReadRejectedCycle(t, tx, j)
			before := readMonitorAccount(t, tx, j)
			require.Equal(t, tc.rejected, before.Reason)
			require.NotNil(t, before.LastAttempt)
			require.Equal(t, tc.rejected, before.LastAttempt.Reason)
			require.NotNil(t, before.LastValid)
			if tc.continuous {
				require.Equal(t, id, before.LastValid.RunID)
				require.Equal(t, tc.rejected, before.LastValid.Reason)
			} else {
				require.Equal(t, 2, before.LastAttempt.Correct)
				require.NotEqual(t, id, before.LastValid.RunID)
				require.Empty(t, before.LastValid.Reason, "the previous verified score must not inherit this refusal")
			}

			if tc.stop == "emergency_stop" {
				readMonitorExec(t, tx, "UPDATE candy_monitor_settings SET enabled=FALSE")
			}
			require.NoError(t, pauseCandyPolicy(ctx, tx, j.PolicyID, tc.stop))
			row := readMonitorAccount(t, tx, j)
			require.Equal(t, tc.stop, row.Reason)
			require.Equal(t, "paused", row.PolicyState)
			require.Nil(t, row.LastValid)
			require.Equal(t, before.LastAttempt, row.LastAttempt)
			p := readMonitorAs[candy.MonitorPolicy](t, tx, j.AdminID, candy.MonitorCommand{Op: "policy", ID: j.PolicyID})
			require.Len(t, p.Targets, 1)
			require.Equal(t, tc.stop, p.Targets[0].Reason)
			require.Equal(t, row.LastAttempt, p.Targets[0].LastAttempt)
			page := readMonitorAs[candy.MonitorPage[candy.MonitorRun]](t, tx, j.AdminID, candy.MonitorCommand{
				Op: "runs", PolicyID: j.PolicyID, Page: 1, PageSize: 10,
			})
			require.Len(t, page.Items, 2)
			require.Equal(t, row.LastAttempt, page.Items[0].Result)
			require.Empty(t, page.Items[1].Result.Reason)
			detail := readMonitorAs[candy.MonitorRun](t, tx, j.AdminID, candy.MonitorCommand{Op: "run", ID: id})
			require.Equal(t, tc.rejected, detail.Reason)
			require.Equal(t, row.LastAttempt, detail.Result)

			readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET reason='future_rejection' WHERE id=$1", id)
			require.Equal(t, "future_rejection", readMonitorAccount(t, tx, j).LastAttempt.Reason)
			for _, reason := range []string{"score_reset", "collecting", "threshold_met", "observation_only"} {
				readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET reason=$2 WHERE id=$1", id, reason)
				require.Empty(t, readMonitorAccount(t, tx, j).LastAttempt.Reason)
			}
			readMonitorExec(t, tx, "UPDATE candy_monitor_runs SET report_id=NULL WHERE id=$1", id)
			require.Equal(t, "report_mismatch", readMonitorAccount(t, tx, j).LastAttempt.Reason)
		})
	}
}
