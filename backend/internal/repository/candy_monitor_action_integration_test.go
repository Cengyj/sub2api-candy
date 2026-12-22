//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type candyActionFixture struct {
	t             *testing.T
	tx            *sql.Tx
	site          candy.MonitorSettings
	owner, policy int64
	initial       candyMembership
	ids           []int64
}

func (f *candyActionFixture) exec(statement string, args ...any) {
	f.t.Helper()
	_, err := f.tx.ExecContext(f.t.Context(), statement, args...)
	require.NoError(f.t, err)
}

func (f *candyActionFixture) scope() *candyActionScope {
	f.t.Helper()
	s, err := lockCandyActionScope(f.t.Context(), f.tx, f.owner, f.policy, f.initial.AccountID)
	require.NoError(f.t, err)
	return s
}

func newCandyActionFixture(t *testing.T) *candyActionFixture {
	t.Helper()
	ctx := t.Context()
	tx, initial, _, b := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	f := &candyActionFixture{t: t, tx: tx}
	var err error
	f.site, err = monitorSettingsTx(ctx, tx, true)
	require.NoError(t, err)
	f.site.Enabled, f.site.AllowRemoval, f.site.AllowAutoRestore = true, true, true
	var c int64
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES($1,'openai','apikey')
        RETURNING id`, uuid.NewString()).Scan(&c))
	f.ids = []int64{a, b, c}
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", c, g)
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role)
        VALUES($1,'disabled','admin') RETURNING id`, uuid.NewString()+"@example.invalid").Scan(&f.owner))
	ack, err := json.Marshal(service.AdminComplianceAcknowledgement{Version: service.AdminComplianceVersion, AdminUserID: f.owner, AcceptedAt: f.site.AsOf})
	require.NoError(t, err)
	f.exec("INSERT INTO settings(key,value) VALUES($1,$2)", "admin_compliance_acknowledgement:"+strconv.FormatInt(f.owner, 10), string(ack))
	cfg := candy.MonitorConfig{Name: "test policy", AccountIDs: []int64{a}, GroupID: g, Model: "gpt-5.4", Effort: "high",
		Mode: "random", Rounds: 2, IntervalMinutes: 360, WindowMinutes: 30, Timezone: "UTC", EndHour: 24, DurationDays: 14, DailyBudget: 8, AcceptUnknownCost: true}
	payload, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_policies
        (admin_id,group_id,name,config,state,run_mode,expires_at,removal_until)
        VALUES($1,$2,$3,$4,'enabled','standard',NOW()+interval '14 days',NOW()+interval '7 days') RETURNING id`,
		f.owner, g, cfg.Name, payload).Scan(&f.policy))
	require.NoError(t, monitorRevision(ctx, tx, f.policy))
	state, err := lockCandyMembership(ctx, tx, a, g)
	require.NoError(t, err)
	f.initial, err = guardCandyMembership(ctx, tx, state, f.policy)
	require.NoError(t, err)
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,next_due)
        VALUES($1,$2,$3,$4,$5,NOW()+interval '6 hours')`, f.policy, a, f.initial.AccountGeneration, f.initial.GroupGeneration, cfg.Model)
	f.exec(`INSERT INTO candy_monitor_guard_instances(instance_id,protocol,group_ids,replicas,attested,expires_at)
        VALUES($1,$2,$3,1,TRUE,NOW()+interval '1 minute')`, service.RequestIDPrefix(), candyGuardProtocol, pq.Array([]int64{g}))
	return f
}

func (f *candyActionFixture) check() service.CandyMonitorCheck {
	f.t.Helper()
	snap, err := scanCandyMonitorCapacity(f.tx.QueryRowContext(f.t.Context(), candyCapacitySQL, f.initial.GroupID, pq.Array(f.ids)))
	require.NoError(f.t, err)
	now, err := candyActionClock(f.t.Context(), f.tx)
	require.NoError(f.t, err)
	a, g := f.initial.AccountID, f.initial.GroupID
	return service.CandyMonitorCheck{
		RunMode: "standard", GuardReady: true, AccountID: a, AccountGeneration: snap.AccountGenerations[a], GroupGeneration: snap.GroupGenerations[g],
		Capacity: service.CandyMonitorCapacityResult{
			Allowed: true, CheckedAt: now, GroupIDs: f.initial.GroupIDs, AccountIDs: f.ids,
			RemainingGroupIDs: f.initial.GroupIDs[1:], AccountGenerations: snap.AccountGenerations,
			GroupGenerations: snap.GroupGenerations, UpstreamModel: "gpt-5.4", ModelCount: 1, Alternatives: 2, FreeSlots: 4, RequiredSlots: 1,
		},
	}
}

// Persist three real, independently graded reports with the exact run links
// the action transaction will re-read. Times are relative to the database,
// never to the wall clock or a live provider.
func (f *candyActionFixture) evidence(age time.Duration) service.CandyMonitorJob {
	t, ctx := f.t, f.t.Context()
	t.Helper()
	s := f.scope()
	j := s.job
	if j.ActionID > 0 {
		f.exec("UPDATE candy_monitor_actions SET removed_at=NOW()-interval '20 hours' WHERE id=$1", j.ActionID)
	}
	for slot := range 3 {
		j.Sequence++
		j.ReportID = uuid.NewString()
		end := f.site.AsOf.Add(-age - time.Duration(2-slot)*6*time.Hour)
		j.ScheduledFor = end.Add(-2 * time.Minute)
		j.WindowEnd = j.ScheduledFor.Add(30 * time.Minute)
		err := f.tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_runs
            (admin_id,policy_id,policy_name,version,account_id,group_id,action_id,sequence,origin,
            scheduled_for,window_end,latest_start,retry_at,status,report_id)
            VALUES($1,$2,$3,$4,$5,$6,NULLIF($7::bigint,0),$8,$9,$10,$11,$10,$10,'pending',$12) RETURNING id`,
			j.AdminID, j.PolicyID, j.Config.Name, j.Version, j.AccountID, j.GroupID, j.ActionID, j.Sequence, j.Origin,
			j.ScheduledFor, j.WindowEnd, j.ReportID).Scan(&j.ID)
		require.NoError(t, err)
		r := &candy.Report{ID: j.ReportID, AccountID: j.AccountID, AdminID: j.AdminID, Mode: "random", Planned: 2, Model: j.Config.Model,
			UpstreamModel: j.UpstreamModel, Effort: j.Config.Effort, Status: "completed", CreatedAt: j.ScheduledFor, UpdatedAt: end}
		f.exec(`INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at,updated_at,monitor_run_id)
            VALUES($1,$2,$3,$4,$5,$6,'random',2,'completed',$7,$8,$9)`,
			r.ID, r.AccountID, r.AdminID, r.Model, r.UpstreamModel, r.Effort, r.CreatedAt, end, j.ID)
		for n := range 2 {
			numbers := candy.Numbers{4 + slot, 3, 3, 3, 3, 3 + n}
			expected, circles, stars := candy.Solve(numbers)
			answer, status := "0", "incorrect"
			if j.ActionID != 0 {
				answer, status = strconv.Itoa(expected), "correct"
			}
			round := candy.Round{Number: n + 1, Kind: "random", Version: candy.Version, Numbers: numbers, Prompt: candy.Prompt(numbers),
				Expected: expected, Circles: circles, Stars: stars, Status: status, Called: true, Answer: &answer,
				Output: "FINAL_ANSWER: " + answer, Model: r.UpstreamModel, Effort: r.Effort}
			r.Rounds = append(r.Rounds, round)
			f.exec(`INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,
                status,called,answer,output,model,effort) VALUES($1,$2,'random',$3,$4,$5,$6,$7,$8,$9,true,$10,$11,$12,$13)`,
				r.ID, n+1, candy.Version, pq.Array(numbers[:]), round.Prompt, expected, circles, stars, status, answer, round.Output, r.UpstreamModel, r.Effort)
		}
		r.Summarize()
		f.exec("UPDATE candy_monitor_targets SET sequence=$2 WHERE policy_id=$1", j.PolicyID, j.Sequence)
		cycle := f.site
		cycle.AsOf = end
		require.NoError(t, monitorTerminal(ctx, f.tx, j, cycle, "completed", "", r))
	}
	require.True(t, f.scope().evidence.Fresh(f.site.AsOf))
	return j
}

func (f *candyActionFixture) command(op string) error {
	a := f.scope().action
	return applyCandyActionCommand(f.t.Context(), f.tx, f.owner, candy.MonitorCommand{ID: a.ID, Op: op, Version: a.Version, PreviewID: uuid.NewString()}, f.site, f.check())
}

func (f *candyActionFixture) remove() candy.MonitorAction {
	f.t.Helper()
	job := f.evidence(time.Minute)
	require.NoError(f.t, applyCandyAutomaticAction(f.t.Context(), f.tx, job, f.site, f.check()))
	s := f.scope()
	require.Equal(f.t, "removed", s.action.State)
	require.Equal(f.t, "pending", s.action.Sync)
	require.Equal(f.t, f.initial.Priority, s.action.OriginalPriority)
	require.Equal(f.t, f.initial.CreatedAt, s.action.OriginalCreatedAt)
	require.Nil(f.t, s.removalUntil)
	require.Zero(f.t, s.streak)
	require.NotNil(f.t, s.nextDue)
	require.ErrorIs(f.t, applyCandyAutomaticAction(f.t.Context(), f.tx, job, f.site, f.check()), candy.ErrConflict)
	return s.action
}

func (f *candyActionFixture) sync(id int64) {
	f.exec("UPDATE candy_monitor_actions SET sync='synced' WHERE id=$1", id)
	f.exec("UPDATE candy_monitor_guard_sync SET synced_at=clock_timestamp() WHERE action_id=$1", id)
}

func TestCandyMonitorActionRestore(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		name := "manual"
		if automatic {
			name = "automatic"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newCandyActionFixture(t)
			a := f.remove()
			require.ErrorIs(t, f.command("authorize-retest"), candy.ErrConflict)
			require.NoError(t, f.command("retry-sync"))
			f.sync(a.ID)
			require.ErrorIs(t, f.command("retry-sync"), candy.ErrConflict)
			require.ErrorIs(t, f.command("authorize-restore"), candy.ErrConflict)
			require.NoError(t, f.command("authorize-retest"))
			s := f.scope()
			require.NotNil(t, s.action.RetestUntil)
			require.True(t, s.action.RetestUntil.Before(f.site.AsOf.Add(7*24*time.Hour+time.Minute)))
			require.Nil(t, s.action.AutoRestoreUntil)
			require.ErrorIs(t, f.command("authorize-retest"), candy.ErrConflict)
			require.ErrorIs(t, f.command("restore"), candy.ErrConflict)
			if automatic {
				require.NoError(t, f.command("authorize-restore"))
				require.NoError(t, f.command("revoke-restore"))
				require.NotNil(t, f.scope().action.RetestUntil)
				require.Nil(t, f.scope().action.AutoRestoreUntil)
				require.NoError(t, f.command("revoke-retest"))
				require.Nil(t, f.scope().action.RetestUntil)
				require.NoError(t, f.command("authorize-retest"))
				require.NoError(t, f.command("authorize-restore"))
				require.Equal(t, "restore_cooldown", f.scope().automaticBlock(f.site, f.site.AsOf))
				job := f.evidence(time.Minute)
				require.NoError(t, applyCandyAutomaticAction(ctx, f.tx, job, f.site, f.check()))
			} else {
				job := f.evidence(20 * time.Minute)
				require.NoError(t, applyCandyAutomaticAction(ctx, f.tx, job, f.site, f.check()))
				require.Equal(t, "removed", f.scope().action.State, "restoration has no automatic authority")
				require.False(t, f.scope().evidence.Actionable(f.site.AsOf))
				require.NoError(t, f.command("restore"))
			}
			current, err := lockCandyMembership(ctx, f.tx, a.AccountID, a.GroupID)
			require.NoError(t, err)
			require.True(t, current.Bound)
			require.Equal(t, f.initial.GroupIDs, current.GroupIDs)
			require.Equal(t, f.initial.Priority, current.Priority)
			require.Equal(t, f.initial.CreatedAt, current.CreatedAt)
			s = f.scope()
			require.Equal(t, "enabled", s.policyState)
			require.Nil(t, s.removalUntil)
			require.Zero(t, s.job.ActionID)
			require.Zero(t, s.evidence)
			require.Equal(t, current.AccountGeneration, s.accountGen)
			var closed bool
			require.NoError(t, f.tx.QueryRowContext(ctx, `SELECT a.state='restored' AND a.restored_at IS NOT NULL
                AND a.sync='pending' AND cardinality(a.evidence_run_ids)=3 AND s.synced_at IS NULL
                AND s.account_generation=$2 AND s.group_generation=$3
                AND NOT EXISTS(SELECT 1 FROM candy_monitor_membership_guards WHERE account_id=a.account_id)
                AND (SELECT count(*) FROM scheduler_outbox WHERE account_id=a.account_id AND event_type=$4)=2
                AND (SELECT count(*) FROM candy_monitor_events WHERE action_id=a.id AND kind IN ('removed','restored')
                    AND jsonb_array_length(detail->'evidence_run_ids')=3)=2
                FROM candy_monitor_actions a JOIN candy_monitor_guard_sync s ON s.action_id=a.id WHERE a.id=$1`,
				a.ID, current.AccountGeneration, current.GroupGeneration, service.SchedulerOutboxEventAccountGroupsChanged).Scan(&closed))
			require.True(t, closed)
		})
	}
}

func TestCandyMonitorActionOrphanTakeover(t *testing.T) {
	ctx := t.Context()
	f := newCandyActionFixture(t)
	a := f.remove()
	var other int64
	require.NoError(t, f.tx.QueryRowContext(ctx, "INSERT INTO users(email,password_hash,role) VALUES($1,'disabled','admin') RETURNING id", uuid.NewString()+"@example.invalid").Scan(&other))
	cmd := candy.MonitorCommand{ID: a.ID, Version: a.Version, Op: "take-over", PreviewID: uuid.NewString()}
	old := f.check()
	require.ErrorIs(t, applyCandyActionCommand(ctx, f.tx, other, cmd, f.site, old), candy.ErrNotFound)
	f.exec("UPDATE users SET deleted_at=NOW() WHERE id=$1", f.owner)
	f.exec("UPDATE accounts SET schedulable=false WHERE id=$1", a.AccountID)
	require.ErrorIs(t, applyCandyActionCommand(ctx, f.tx, other, cmd, f.site, old), candy.ErrConflict)
	cmd.Op = "restore"
	require.ErrorIs(t, applyCandyActionCommand(ctx, f.tx, other, cmd, f.site, f.check()), candy.ErrNotFound)
	cmd.Op = "take-over"
	f.site.Enabled = false
	require.NoError(t, applyCandyActionCommand(ctx, f.tx, other, cmd, f.site, f.check()))
	after, err := lockCandyMembership(ctx, f.tx, a.AccountID, a.GroupID)
	require.NoError(t, err)
	require.False(t, after.Bound)
	require.Equal(t, "paused", f.scope().policyState)
	var safe bool
	require.NoError(t, f.tx.QueryRowContext(ctx, `SELECT admin_id=$2 AND state='taken_over'
        AND NOT EXISTS(SELECT 1 FROM candy_monitor_membership_guards WHERE account_id=$3)
        AND EXISTS(SELECT 1 FROM candy_monitor_events WHERE admin_id=$4 AND kind='taken_over' AND action_id=$1)
        FROM candy_monitor_actions WHERE id=$1`, a.ID, f.owner, a.AccountID, other).Scan(&safe))
	require.True(t, safe)
}

func TestCandyMonitorActionBlocks(t *testing.T) {
	for name, reason := range map[string]string{
		"expired": "expired", "disabled": "disabled", "slot": "capacity_unverified", "alternative": "capacity_unverified",
		"report": "invalidated", "origin": "invalidated", "another": "batch_anomaly", "limit": "group_removal_limit",
		"newer": "invalidated", "freshness": "capacity_unverified", "fleet": "capacity_unverified",
		"probe_hold": "capacity_unverified", "peer_three_wrong": "batch_anomaly",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newCandyActionFixture(t)
			job := f.evidence(time.Minute)
			check := f.check()
			site := f.site
			switch name {
			case "expired":
				site.AsOf = site.AsOf.Add(15 * time.Minute)
			case "disabled":
				site.Enabled = false
			case "slot":
				check.Capacity.FreeSlots = 0
			case "alternative":
				f.exec("UPDATE accounts SET priority=priority+1 WHERE id=$1", f.ids[1])
			case "report":
				f.exec("UPDATE candy_evaluation_rounds SET output='FINAL_ANSWER: 42' WHERE report_id=$1 AND number=1", job.ReportID)
			case "origin":
				f.exec("UPDATE candy_evaluation_reports SET monitor_run_id=NULL WHERE id=$1", job.ReportID)
			case "peer_three_wrong":
				f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,
                    sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,finished_at,result)
                    VALUES($1,$2,'test',$3,$4,$5,4,'scheduled',NOW(),NOW()+interval '1 hour',NOW(),NOW(),'completed',NOW(),
                    '{"planned":3,"calls":3,"scored":3,"correct":0,"incorrect":3}')`,
					job.AdminID, job.PolicyID, job.Version, f.ids[1], job.GroupID)
			case "another", "newer":
				account := job.AccountID
				if name == "another" {
					account = f.ids[1]
				}
				f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,
                    sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,finished_at)
                    VALUES($1,$2,'test',$3,$4,$5,4,'scheduled',NOW(),NOW()+interval '1 hour',NOW(),NOW(),'failed',NOW())`,
					job.AdminID, job.PolicyID, job.Version, account, job.GroupID)
			case "limit":
				f.exec(`INSERT INTO candy_monitor_actions(policy_id,policy_name,admin_id,account_id,group_id,
                 account_generation,group_generation,state,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
                 VALUES($1,'old',$2,$3,$4,1,1,'restored',50,NOW(),'{1,2,3}','{}')`, job.PolicyID, job.AdminID, f.ids[1], job.GroupID)
			case "freshness":
				check.Capacity.CheckedAt = site.AsOf.Add(-5 * time.Second)
			case "probe_hold":
				f.exec("INSERT INTO candy_monitor_probe_hold (blocked_until) VALUES (clock_timestamp() + interval '120 seconds')")
			case "fleet":
				f.exec("UPDATE candy_monitor_guard_instances SET replicas=2 WHERE instance_id=$1", service.RequestIDPrefix())
			}
			require.NoError(t, applyCandyAutomaticAction(ctx, f.tx, job, site, check))
			require.NoError(t, applyCandyAutomaticAction(ctx, f.tx, job, f.site, f.check()), "blocked work cannot be redispatched")
			var n int
			require.NoError(t, f.tx.QueryRowContext(ctx, "SELECT count(*) FROM candy_monitor_events WHERE run_id=$1 AND kind='protected' AND reason=$2", job.ID, reason).Scan(&n))
			require.Equal(t, 1, n)
			current, err := lockCandyMembership(ctx, f.tx, job.AccountID, job.GroupID)
			require.NoError(t, err)
			require.Equal(t, f.initial, current)
		})
	}
}

func TestCandyMonitorPoolAnomalyAcrossQuestionCounts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origin     string
		age        time.Duration
		right, bad int
		blocked    bool
	}{
		{"one_wrong_of_one", "scheduled", time.Minute, 0, 1, true},
		{"two_wrong_of_two", "retest", time.Minute, 0, 2, true},
		{"three_wrong_of_three", "scheduled", time.Minute, 0, 3, true},
		{"twenty_wrong", "scheduled", time.Minute, 0, candy.MaxRounds, true},
		{"keep_existing_two_error_stop", "scheduled", time.Minute, 18, 2, true},
		{"partial_one_wrong", "scheduled", time.Minute, 2, 1, false},
		{"all_correct", "scheduled", time.Minute, 3, 0, false},
		{"ad_hoc_is_not_a_cycle", "once", time.Minute, 0, 3, false},
		{"older_than_six_hours", "scheduled", 6*time.Hour + time.Minute, 0, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCandyActionFixture(t)
			s := f.scope()
			total := tc.right + tc.bad
			result, err := json.Marshal(candy.MonitorResult{
				Planned: total, Calls: total, Scored: total, Correct: tc.right, Incorrect: tc.bad,
			})
			require.NoError(t, err)
			f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,
                sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,finished_at,result)
                VALUES($1,$2,'peer',$3,$4,$5,1,$6,$7,$7::timestamptz+interval '1 hour',$7,$7,'completed',$7,$8)`,
				f.owner, f.policy, s.job.Version, f.ids[1], s.job.GroupID, tc.origin, f.site.AsOf.Add(-tc.age), result)
			reason, err := s.automaticPoolBlock(t.Context(), f.tx, f.ids)
			require.NoError(t, err)
			if tc.blocked {
				require.Equal(t, "batch_anomaly", reason)
			} else {
				require.Empty(t, reason)
			}
		})
	}
}

func TestCandyMonitorActionAuditFailureRollsBack(t *testing.T) {
	f := newCandyActionFixture(t)
	job := f.evidence(time.Minute)
	f.exec(`SAVEPOINT audit_failure; CREATE TEMP TABLE candy_monitor_events
        (LIKE public.candy_monitor_events INCLUDING DEFAULTS, CHECK(false)) ON COMMIT DROP`)
	err := applyCandyAutomaticAction(t.Context(), f.tx, job, f.site, f.check())
	var pg *pq.Error
	require.ErrorAs(t, err, &pg)
	require.Equal(t, "23514", string(pg.Code))
	f.exec("ROLLBACK TO SAVEPOINT audit_failure")
	current, err := lockCandyMembership(t.Context(), f.tx, job.AccountID, job.GroupID)
	require.NoError(t, err)
	require.Equal(t, f.initial, current)
	var none bool
	require.NoError(t, f.tx.QueryRowContext(t.Context(), `SELECT
        NOT EXISTS(SELECT 1 FROM candy_monitor_actions WHERE account_id=$1)
        AND NOT EXISTS(SELECT 1 FROM scheduler_outbox WHERE account_id=$1)
        AND NOT EXISTS(SELECT 1 FROM candy_monitor_guard_sync WHERE account_id=$1)`, job.AccountID).Scan(&none))
	require.True(t, none)
}
