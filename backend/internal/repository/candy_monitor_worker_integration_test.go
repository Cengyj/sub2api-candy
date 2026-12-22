//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

const (
	workerOwner int64 = 51
	workerOther int64 = 52
	workerGroup int64 = 20
)

type candyWorkerFixture struct {
	t               *testing.T
	db              *sql.DB
	first, second   service.CandyMonitorStore
	plan            service.CandyMonitorPlan
	account, policy int64
}

// Two independent pools share only their private PostgreSQL schema. Copy
// table definitions, never identities, reports, or data from another test.
// Install the real constraints, partial indexes and membership triggers.
func newCandyWorkerFixture(t *testing.T) *candyWorkerFixture {
	t.Helper()
	ctx := t.Context()
	schema := "candy_worker_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := integrationDB.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), "DROP SCHEMA "+pq.QuoteIdentifier(schema)+" CASCADE")
		require.NoError(t, err)
	})
	u, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	open := func() *sql.DB {
		db, err := sql.Open("postgres", u.String())
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		require.NoError(t, db.PingContext(ctx))
		return db
	}
	db, peer := open(), open()
	f := &candyWorkerFixture{t: t, db: db, first: NewCandyMonitorRepository(db), second: NewCandyMonitorRepository(peer),
		account: int64(uuid.New().ID()) + 1<<32}
	f.exec(`CREATE TABLE users (LIKE public.users INCLUDING DEFAULTS,PRIMARY KEY(id));
		CREATE TABLE accounts (LIKE public.accounts INCLUDING DEFAULTS,PRIMARY KEY(id));
		CREATE TABLE groups (LIKE public.groups INCLUDING DEFAULTS,PRIMARY KEY(id));
		CREATE TABLE account_groups (LIKE public.account_groups INCLUDING ALL);
		CREATE TABLE settings (LIKE public.settings INCLUDING DEFAULTS,PRIMARY KEY(id),UNIQUE(key))`)
	for _, name := range []string{
		"253_candy_evaluations.sql", "254_candy_evaluation_dispatch.sql", "255_candy_monitor.sql",
		"256_candy_monitor_memberships.sql", "257_candy_monitor_guard.sql", "258_candy_monitor_guard_history.sql",
		"260_candy_monitor_probe_hold.sql", "261_candy_continuous.sql", "262_candy_continuous_guard.sql", "263_candy_continuous_maintenance.sql",
		"264_candy_policy_deletion.sql", "265_candy_evaluation_rate_limit.sql", "266_candy_monitor_rate_limit.sql",
	} {
		script, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		f.exec(string(script))
	}
	for _, admin := range []int64{workerOwner, workerOther} {
		f.exec("INSERT INTO users(id,email,password_hash,role) VALUES($1,$2,'disabled','admin')", admin, uuid.NewString()+"@example.invalid")
		ack, err := json.Marshal(service.AdminComplianceAcknowledgement{Version: service.AdminComplianceVersion, AdminUserID: admin, AcceptedAt: f.now()})
		require.NoError(t, err)
		f.exec("INSERT INTO settings(id,key,value) VALUES($1,$2,$3)", admin, "admin_compliance_acknowledgement:"+strconv.FormatInt(admin, 10), string(ack))
	}
	f.exec("INSERT INTO accounts(id,name,platform,type) VALUES($1,'test','openai','apikey')", f.account)
	f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'test','openai')", workerGroup)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account, workerGroup)
	for _, id := range []string{service.RequestIDPrefix(), "worker-peer"} {
		f.exec(`INSERT INTO candy_monitor_guard_instances(instance_id,protocol,group_ids,replicas,attested,expires_at)
			VALUES($1,$2,$3,2,true,clock_timestamp()+interval '5 minutes')`, id, candyGuardProtocol, pq.Array([]int64{workerGroup}))
	}

	site, err := f.first.Settings(ctx, true)
	require.NoError(t, err)
	require.False(t, site.Enabled)
	site.Enabled, site.Concurrency, site.DailyBudget, site.AccountBudget = true, 1, 2, 2
	update := candy.MonitorCommand{Op: "update-settings", OperationID: uuid.NewString(), Version: site.Version, Settings: site}
	f.apply(update)

	snap, err := f.second.Snapshot(ctx, workerGroup, nil, 0)
	require.NoError(t, err)
	require.True(t, snap.Site.Enabled)
	require.Len(t, snap.Checks, 1)
	require.True(t, snap.Checks[0].Bound)
	require.Equal(t, f.account, snap.Checks[0].AccountID)
	cfg := candy.MonitorConfig{Name: "isolated worker", AccountIDs: []int64{f.account}, GroupID: workerGroup, Model: "gpt-5.4",
		Effort: "high", Mode: "random", Rounds: 2, IntervalMinutes: 360, WindowMinutes: 10, Timezone: "UTC", EndHour: 24, DailyBudget: 2, DurationDays: 7, AcceptUnknownCost: true}
	s, err := candy.NewSchedule(cfg)
	require.NoError(t, err)
	projection, err := s.Preview(snap.Site.AsOf, cfg.AccountIDs, snap.Limits)
	require.NoError(t, err)
	require.Positive(t, projection.Estimated7d)
	f.plan = service.CandyMonitorPlan{
		Config: cfg, Mode: "standard", Checks: snap.Checks, SiteVersion: snap.Site.Version,
		Preview: &candy.MonitorPreview{Config: cfg, Eligible: 1, Estimated7d: projection.Estimated7d,
			Targets: []candy.MonitorTarget{{AccountID: f.account, Eligible: true, UpstreamModel: cfg.Model}}},
	}
	return f
}

func (f *candyWorkerFixture) exec(q string, args ...any) {
	f.t.Helper()
	_, err := f.db.ExecContext(f.t.Context(), q, args...)
	require.NoError(f.t, err)
}

func (f *candyWorkerFixture) now() time.Time {
	f.t.Helper()
	var now time.Time
	require.NoError(f.t, f.db.QueryRowContext(f.t.Context(), "SELECT clock_timestamp()").Scan(&now))
	return now.UTC()
}

func (f *candyWorkerFixture) preview(op string) candy.MonitorCommand {
	f.t.Helper()
	f.plan.PolicyID, f.plan.Version = f.policy, 0
	if f.policy != 0 {
		require.NoError(f.t, f.db.QueryRowContext(f.t.Context(), "SELECT version FROM candy_monitor_policies WHERE id=$1", f.policy).Scan(&f.plan.Version))
	}
	id, expires, err := f.first.Preview(f.t.Context(), workerOwner, f.plan)
	require.NoError(f.t, err)
	require.True(f.t, expires.After(f.now()))
	cmd := candy.MonitorCommand{Op: op, ID: f.plan.PolicyID, Version: f.plan.Version, PreviewID: id, OperationID: uuid.NewString()}
	if op == "save-policy" {
		cmd.Config = f.plan.Config
	}
	return cmd
}

// Exercise both replay paths, including a second process missing the first
// commit acknowledgement. A replay cannot require another usable preview.
func (f *candyWorkerFixture) apply(cmd candy.MonitorCommand) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	id, err := f.first.Apply(ctx, workerOwner, cmd, f.plan)
	require.NoError(f.t, err)
	replayed, found, err := f.second.Replay(ctx, workerOwner, cmd)
	require.NoError(f.t, err)
	require.True(f.t, found)
	require.Equal(f.t, id, replayed)
	again, err := f.second.Apply(ctx, workerOwner, cmd, f.plan)
	require.NoError(f.t, err)
	require.Equal(f.t, id, again)
	return id
}

func (f *candyWorkerFixture) activate() {
	f.t.Helper()
	f.policy = f.apply(f.preview("save-policy"))
	require.Positive(f.t, f.policy)
	require.Equal(f.t, f.policy, f.apply(f.preview("enable")))
}

func (f *candyWorkerFixture) due() service.CandyMonitorJob {
	f.t.Helper()
	// Advance only the persisted periodic anchor. No host-clock assumptions
	// or sleeps, and both replicas must read the same committed pending ID.
	f.exec("UPDATE candy_monitor_targets SET next_due=clock_timestamp()-interval '30 seconds' WHERE policy_id=$1", f.policy)
	jobs, err := f.first.Due(f.t.Context(), 8)
	require.NoError(f.t, err)
	require.Len(f.t, jobs, 1)
	seen, err := f.second.Due(f.t.Context(), 8)
	require.NoError(f.t, err)
	require.Equal(f.t, jobs, seen)
	return jobs[0]
}

func (f *candyWorkerFixture) check() service.CandyMonitorCheck {
	f.t.Helper()
	c := f.plan.Checks[0]
	c.RunMode = "standard"
	c.Capacity = service.CandyMonitorCapacityResult{
		Allowed: true, CheckedAt: f.now(), UpstreamModel: f.plan.Config.Model,
		AccountIDs: []int64{f.account}, GroupIDs: []int64{workerGroup},
		AccountGenerations: map[int64]int64{f.account: c.AccountGeneration},
		GroupGenerations:   map[int64]int64{workerGroup: c.GroupGeneration},
	}
	return c
}

func (f *candyWorkerFixture) claim() service.CandyMonitorJob {
	f.t.Helper()
	f.activate()
	pending := f.due()
	ctx := f.t.Context()
	c := f.check()
	type attempt struct {
		job *service.CandyMonitorJob
		err error
	}
	start := make(chan struct{})
	out := make(chan attempt, 2)
	for _, store := range []service.CandyMonitorStore{f.first, f.second} {
		go func() {
			<-start
			j, err := store.Claim(ctx, pending, c, "")
			out <- attempt{j, err}
		}()
	}
	close(start)
	var winners []service.CandyMonitorJob
	for _, a := range []attempt{<-out, <-out} {
		require.NoError(f.t, a.err)
		if a.job != nil {
			winners = append(winners, *a.job)
		}
	}
	require.Len(f.t, winners, 1)
	j := winners[0]
	require.Equal(f.t, pending.ID, j.ID)
	require.NotEmpty(f.t, j.Token)
	require.NotEmpty(f.t, j.ReportID)
	f.budget(0, 2, 0, 1)
	return j
}

func (f *candyWorkerFixture) budget(used, reserved, uncertain, running int) {
	f.t.Helper()
	s, err := f.second.Settings(f.t.Context(), true)
	require.NoError(f.t, err)
	require.Equal(f.t, []int{used, reserved, uncertain, running}, []int{s.Used, s.Reserved, s.Uncertain, s.Running})
}

func (f *candyWorkerFixture) status(id int64, want, reason string) {
	f.t.Helper()
	var actual, why string
	require.NoError(f.t, f.db.QueryRowContext(f.t.Context(), "SELECT status,reason FROM candy_monitor_runs WHERE id=$1", id).Scan(&actual, &why))
	require.Equal(f.t, want, actual)
	if reason != "" {
		require.Equal(f.t, reason, why)
	}
}

func workerKey(j service.CandyMonitorJob) candy.Key {
	return candy.Key{ID: j.ReportID, AccountID: j.AccountID, AdminID: j.AdminID}
}

// Only test data in this schema: simulate the durable rows *after* a provider
// handoff. No network access, service permit, or positive ArmDispatch call.
// The real Complete/Recover must reconcile each reservation from these rows.
func (f *candyWorkerFixture) dispatched(j service.CandyMonitorJob, completed bool) {
	f.t.Helper()
	tx, err := f.db.BeginTx(f.t.Context(), nil)
	require.NoError(f.t, err)
	defer func() { _ = tx.Rollback() }()
	num, status := 1, "running"
	var answer *string
	output := ""
	if completed {
		num, status = 2, "incorrect"
		a := "0"
		answer = &a
		output = "FINAL_ANSWER: 0"
	}
	for n := 1; n <= num; n++ {
		table := candy.Numbers{4 + n, 3, 3, 3, 3, 3 + n}
		expected, circles, stars := candy.Solve(table)
		require.NoError(f.t, candyChanged(tx.ExecContext(f.t.Context(), `
			UPDATE candy_monitor_reservations SET state='uncertain',release_at=clock_timestamp()+interval '24 hours'
			WHERE run_id=$1 AND number=$2 AND state='reserved'`, j.ID, n)))
		_, err = tx.ExecContext(f.t.Context(), `
			INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,
				status,called,dispatch_uncertain,answer,output,model,effort)
			VALUES($1,$2,'random',$3,$4,$5,$6,$7,$8,$9,$10,NOT $10,$11,$12,$13,$14)`,
			j.ReportID, n, candy.Version, pq.Array(table[:]), candy.Prompt(table), expected, circles, stars, status, completed, answer, output, j.UpstreamModel, j.Config.Effort)
		require.NoError(f.t, err)
	}
	if completed {
		require.NoError(f.t, candyChanged(tx.ExecContext(f.t.Context(), `UPDATE candy_evaluation_reports
			SET status='completed',lease_until=NULL,updated_at=clock_timestamp()
			WHERE id=$1 AND monitor_run_id=$2 AND status='running'`, j.ReportID, j.ID)))
	}
	require.NoError(f.t, tx.Commit())
}

func newCandyHeartbeatFixture(t *testing.T, mode string) (*candyWorkerFixture, service.CandyMonitorJob) {
	t.Helper()
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	var j service.CandyMonitorJob
	if mode == "legacy" {
		j = f.claim()
	} else {
		cfg := continuousEvidenceJob(1, "pause", 3, false).Config
		f.policy = f.apply(f.continuousPreview(cfg, true))
		f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
					control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
		jobs, err := f.first.Due(ctx, 10)
		require.NoError(t, err)
		require.Len(t, jobs, 1)
		j = f.continuousClaim(jobs[0], cfg.Model)
	}
	return f, j
}

func TestCandyMonitorHeartbeatMixedSettings(t *testing.T) {
	for _, mode := range []string{"legacy", "continuous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f, j := newCandyHeartbeatFixture(t, mode)

			// The planner may prefer a sequential scan after settings have been
			// saved. Only the owner's acknowledgement is a JSON contract here.
			f.exec(`INSERT INTO settings(id,key,value)
				SELECT 1000+i,'setting_'||i,'plain text '||i FROM generate_series(1,130) i`)
			f.exec("UPDATE settings SET value='unrelated text' WHERE id=$1", workerOther)
			// Put the valid row after the unrelated values. EXISTS could stop
			// at the first row and mask an unsafe cast on a fresh database.
			f.exec("UPDATE settings SET value=value WHERE id=$1", workerOwner)
			f.db.SetMaxOpenConns(1)
			// Keep the forced scan from triggering costly JIT compilation on
			// a small fixture with a real 60-second lease.
			f.exec("ANALYZE settings; SET jit=off; SET enable_indexscan=off; SET enable_bitmapscan=off")
			require.NoError(t, f.first.Heartbeat(ctx, j, false))
			require.NoError(t, f.first.Heartbeat(ctx, j, true))
			require.NoError(t, f.second.Heartbeat(ctx, j, true))
			f.exec(`UPDATE settings SET value=jsonb_build_object('version',$1::text,'admin_user_id',id)::text WHERE id=$2`,
				service.AdminComplianceVersion, workerOther)
			foreign := j
			foreign.AdminID = workerOther
			require.ErrorIs(t, f.first.Heartbeat(ctx, foreign, false), candy.ErrCancelled)
			require.ErrorIs(t, f.second.Heartbeat(ctx, foreign, true), candy.ErrConflict)

			// The real revocation trigger also invalidates the grant. Check
			// the original rejection first, then align just this fixture's
			// epoch so the acknowledgement itself must reject the heartbeat.
			alignEpoch := func() {
				t.Helper()
				require.NoError(t, candyChanged(f.db.ExecContext(ctx,
					`UPDATE candy_monitor_policies p SET grant_epoch=g.epoch FROM candy_monitor_authority g
					 WHERE g.admin_id=p.admin_id AND p.id=$1 AND p.admin_id=$2 AND p.grant_epoch<g.epoch`, j.PolicyID, workerOwner)))
			}
			reject := func() {
				t.Helper()
				require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
				require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
				alignEpoch()
				require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
				require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
			}
			f.exec(`UPDATE settings SET value=jsonb_build_object('version',$1::text,'admin_user_id',$2::bigint)::text WHERE id=$3`,
				service.AdminComplianceVersion, workerOther, workerOwner)
			reject()
			f.exec(`UPDATE settings SET value=jsonb_build_object('version','expired','admin_user_id',$1::bigint)::text WHERE id=$1`, workerOwner)
			reject()
			f.exec(`UPDATE settings SET value=jsonb_build_object('version',$1::text,'admin_user_id',id::text)::text WHERE id=$2`,
				service.AdminComplianceVersion, workerOwner)
			reject()
			f.exec("UPDATE settings SET value='malformed' WHERE id=$1", workerOwner)
			alignEpoch()
			require.Error(t, f.first.Heartbeat(ctx, j, false))
			require.Error(t, f.second.Heartbeat(ctx, j, true))
			f.exec("DELETE FROM settings WHERE id=$1", workerOwner)
			reject()
			f.exec(`INSERT INTO settings(id,key,value) VALUES($1,'admin_compliance_acknowledgement:'||($1::bigint)::text,
				jsonb_build_object('version',$2::text,'admin_user_id',$1::bigint)::text)`, workerOwner, service.AdminComplianceVersion)
			require.NoError(t, f.first.Heartbeat(ctx, j, false))
			require.NoError(t, f.second.Heartbeat(ctx, j, true))
		})
	}
}

func TestCandyMonitorWorkerStopsOnProbeHold(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	j := f.claim()
	require.NoError(t, f.first.Heartbeat(ctx, j, false))
	f.exec("INSERT INTO candy_monitor_probe_hold (blocked_until) VALUES (clock_timestamp() + interval '120 seconds')")
	require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, true), candy.ErrConflict)
	f.budget(0, 2, 0, 1)
	decide, err := f.first.Complete(ctx, j, "account_busy")
	require.NoError(t, err)
	require.False(t, decide)
	f.budget(0, 0, 0, 0)
	f.exec("UPDATE candy_monitor_probe_hold SET blocked_until = clock_timestamp() - interval '1 second'")
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, false), candy.ErrCancelled)
}

func TestCandyMonitorWorkerConcurrentClaimAndComplete(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	j := f.claim()
	reports := NewCandyEvaluationRepository(f.db)
	auto := candy.WithMonitorRun(ctx, j.ID)
	key := workerKey(j)
	_, err := reports.Get(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	report, err := reports.Get(auto, key)
	require.NoError(t, err)
	require.Equal(t, "running", report.Status)
	require.ErrorIs(t, reports.ArmDispatch(auto, key, 1), candy.ErrConflict, "run ID alone grants no dispatch")
	f.budget(0, 2, 0, 1)

	require.NoError(t, f.first.Heartbeat(ctx, j, false))
	require.NoError(t, f.second.Heartbeat(ctx, j, true))
	stale := j
	stale.Token = uuid.NewString()
	require.ErrorIs(t, f.first.Heartbeat(ctx, stale, false), candy.ErrCancelled)
	require.ErrorIs(t, f.second.Heartbeat(ctx, stale, true), candy.ErrConflict)
	_, err = f.second.Complete(ctx, stale, "")
	require.ErrorIs(t, err, candy.ErrConflict)
	f.status(j.ID, "running", "")
	snap, err := f.first.Snapshot(ctx, workerGroup, []int64{f.account}, f.policy)
	require.NoError(t, err)
	require.Len(t, snap.Limits.BusyUntil, 1)
	require.Len(t, snap.Limits.Reservations, 2)
	for _, b := range snap.Limits.Reservations {
		require.True(t, b.SamePolicy)
		require.Equal(t, f.account, b.AccountID)
	}
	f.dispatched(j, true)
	f.budget(0, 0, 2, 1)
	decide, err := f.second.Complete(ctx, j, "")
	require.NoError(t, err)
	require.False(t, decide, "observation has no removal authority")
	f.budget(2, 0, 0, 0)
	f.status(j.ID, "completed", "")
	var streak, calls, incorrect int
	var valid int64
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT streak,(last_valid->>'run_id')::bigint,
		(last_valid->>'calls')::int,(last_valid->>'incorrect')::int FROM candy_monitor_targets WHERE policy_id=$1`,
		f.policy).Scan(&streak, &valid, &calls, &incorrect))
	require.Equal(t, j.ID, valid)
	require.Equal(t, []int{1, 2, 2}, []int{streak, calls, incorrect})
	_, err = f.first.Complete(ctx, j, "late")
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.NoError(t, f.second.Recover(ctx))
	require.NoError(t, f.first.Decide(ctx, j, f.check()))
	require.NoError(t, f.second.Decide(ctx, j, f.check()))
	stale = j
	stale.Sequence++
	require.ErrorIs(t, f.first.Decide(ctx, stale, f.check()), candy.ErrConflict)
	var counts [4]int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM candy_evaluation_reports),
		(SELECT count(*) FROM candy_monitor_events WHERE kind='completed' AND run_id=$1),
		(SELECT count(*) FROM candy_monitor_actions),
		(SELECT count(*) FROM account_groups)`, j.ID).Scan(&counts[0], &counts[1], &counts[2], &counts[3]))
	require.Equal(t, [4]int{1, 1, 0, 1}, counts)
	f.budget(2, 0, 0, 0)

	// A new trial must wait for both spent calls; midnight and a new
	// operation ID do not grant any extra capacity. Move only the ledger's
	// timestamps in this schema instead of waiting twenty-four hours.
	f.exec("UPDATE candy_monitor_reservations SET release_at=clock_timestamp()+interval '2 minutes'")
	cmd := candy.MonitorCommand{Op: "observe-once", OperationID: uuid.NewString(), ID: j.PolicyID, Version: j.Version}
	f.apply(cmd)
	jobs, err := f.first.Due(ctx, 4)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	once := jobs[0]
	require.Equal(t, "once", once.Origin)
	for i := 0; i < 2; i++ {
		running, err := f.first.Claim(ctx, once, f.check(), "")
		require.NoError(t, err)
		require.Nil(t, running)
		f.status(once.ID, "pending", "budget_exhausted")
		f.budget(2-i, 0, 0, 0)
		jobs, err = f.second.Due(ctx, 4)
		require.NoError(t, err)
		require.Empty(t, jobs)
		f.exec("UPDATE candy_monitor_reservations SET release_at=clock_timestamp()-interval '1 second' WHERE run_id=$1 AND number=$2", j.ID, i+1)
		f.exec("UPDATE candy_monitor_runs SET retry_at=clock_timestamp() WHERE id=$1", once.ID)
	}
	trial, err := f.second.Claim(ctx, once, f.check(), "")
	require.NoError(t, err)
	require.NotNil(t, trial)
	require.Zero(t, trial.Sequence)
	f.budget(0, 2, 0, 1)
	decide, err = f.first.Complete(ctx, *trial, "account_busy")
	require.NoError(t, err)
	require.False(t, decide)
	f.status(once.ID, "failed", "account_busy")
	f.budget(0, 0, 0, 0)
	var unchanged bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT sequence=1 AND last_sequence=1 AND streak=1
		AND (last_attempt->>'run_id')::bigint=$1 AND (last_valid->>'run_id')::bigint=$1 FROM candy_monitor_targets`, j.ID).Scan(&unchanged))
	require.True(t, unchanged, "a failed one-off cannot replace periodic evidence")
}

func TestCandyMonitorWorkerCancellationAndLateConfirmation(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	j := f.claim()
	f.dispatched(j, false)
	f.budget(0, 1, 1, 1)
	cancel := candy.MonitorCommand{ID: j.ID, Op: "cancel", OperationID: uuid.NewString()}
	_, err := f.first.Apply(ctx, workerOther, cancel, f.plan)
	require.ErrorIs(t, err, candy.ErrNotFound)
	f.status(j.ID, "running", "")
	require.Equal(t, j.ID, f.apply(cancel))
	f.status(j.ID, "cancelling", "cancelled")
	f.budget(0, 0, 1, 1)
	require.ErrorIs(t, f.second.Heartbeat(ctx, j, false), candy.ErrCancelled)
	_, err = f.second.Complete(ctx, j, "")
	require.ErrorIs(t, err, candy.ErrConflict, "an in-flight round still owns the report")
	reports := NewCandyEvaluationRepository(f.db)
	auto := candy.WithMonitorRun(ctx, j.ID)
	key := workerKey(j)
	// Receipt arrives after cancellation. Charge it once and discard content.
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	late := candy.Round{Number: 1, Status: "failed", Called: true, Output: "must never persist"}
	closed, err := reports.Finish(auto, key, late)
	require.NoError(t, err)
	require.Equal(t, "cancelled", closed.Status)
	require.Len(t, closed.Rounds, 1)
	require.Empty(t, closed.Rounds[0].Output)
	require.True(t, closed.Rounds[0].Called)
	decide, err := f.first.Complete(ctx, j, "")
	require.NoError(t, err)
	require.False(t, decide)
	f.status(j.ID, "cancelled", "cancelled")
	f.budget(1, 0, 0, 0)
	_, err = f.second.Complete(ctx, j, "")
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.NoError(t, f.first.Recover(ctx))
	f.budget(1, 0, 0, 0)
}

func TestCandyMonitorWorkerRecoveryWaitsForBothLeases(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	j := f.claim()
	f.dispatched(j, false)
	f.exec("UPDATE candy_monitor_runs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", j.ID)
	require.ErrorIs(t, f.first.Heartbeat(ctx, j, true), candy.ErrConflict)
	_, err := f.second.Complete(ctx, j, "")
	require.ErrorIs(t, err, candy.ErrConflict, "a lost worker cannot complete, even with the former token")
	require.NoError(t, f.second.Recover(ctx))
	f.status(j.ID, "running", "")
	f.budget(0, 1, 1, 1)
	f.exec("UPDATE candy_evaluation_reports SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", j.ReportID)
	out := make(chan error, 2)
	go func() { out <- f.first.Recover(ctx) }()
	go func() { out <- f.second.Recover(ctx) }()
	err1, err2 := <-out, <-out
	require.NoError(t, err1)
	require.NoError(t, err2)
	f.status(j.ID, "expired", "lease_expired")
	f.budget(0, 0, 1, 0)
	var status string
	var count int
	var uncertain bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT e.status,q.dispatch_uncertain,
		(SELECT count(*) FROM candy_monitor_events WHERE run_id=e.monitor_run_id AND kind='expired')
		FROM candy_evaluation_reports e JOIN candy_evaluation_rounds q ON e.id=q.report_id WHERE e.id=$1`, j.ReportID).Scan(&status, &uncertain, &count))
	require.Equal(t, "expired", status)
	require.True(t, uncertain)
	require.Equal(t, 1, count)
	store := NewCandyEvaluationRepository(f.db)
	require.ErrorIs(t, store.MarkCalled(candy.WithMonitorRun(ctx, j.ID), workerKey(j), 1), candy.ErrConflict)
	_, err = f.first.Complete(ctx, j, "late")
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.NoError(t, f.second.Recover(ctx))
	jobs, err := f.first.Due(ctx, 4)
	require.NoError(t, err)
	require.Empty(t, jobs, "a recovered call is never enqueued again")
	f.budget(0, 0, 1, 0)
}

func TestCandyMonitorWorkerAuthorizationPreviewAndReplay(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	_, err := f.first.Snapshot(ctx, 0, nil, 0)
	require.ErrorIs(t, err, candy.ErrInvalid)
	_, err = f.first.Due(ctx, 0)
	require.ErrorIs(t, err, candy.ErrInvalid)
	_, err = f.first.Complete(ctx, service.CandyMonitorJob{}, "")
	require.ErrorIs(t, err, candy.ErrInvalid)
	_, err = f.first.Apply(ctx, workerOwner, candy.MonitorCommand{}, f.plan)
	require.ErrorIs(t, err, candy.ErrInvalid)

	expired := f.preview("save-policy")
	f.exec("UPDATE candy_monitor_previews SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", expired.PreviewID)
	_, err = f.first.Apply(ctx, workerOwner, expired, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, found, err := f.second.Replay(ctx, workerOwner, expired)
	require.NoError(t, err)
	require.False(t, found)
	cmd := f.preview("save-policy")
	_, err = f.second.Apply(ctx, workerOther, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict, "a preview belongs to one administrator")
	f.exec("UPDATE users SET role='user' WHERE id=$1", workerOwner)
	_, err = f.first.Apply(ctx, workerOwner, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrNotFound)
	f.exec("UPDATE users SET role='admin' WHERE id=$1", workerOwner)
	_, err = f.first.Apply(ctx, workerOwner, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict, "reinstatement cannot reactivate a preview from the old grant")
	cmd = f.preview("save-policy")
	changed := cmd
	changed.Config.Model = "different"
	_, err = f.first.Apply(ctx, workerOwner, changed, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	stale := f.plan
	stale.SiteVersion++
	_, err = f.first.Apply(ctx, workerOwner, cmd, stale)
	require.ErrorIs(t, err, candy.ErrConflict)
	// None of the rejected transactions can consume a valid preview.
	f.policy = f.apply(cmd)
	_, _, err = f.second.Replay(ctx, workerOther, cmd)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, _, err = f.second.Replay(ctx, workerOwner, changed)
	require.ErrorIs(t, err, candy.ErrConflict)
	cmd.OperationID = uuid.NewString()
	_, err = f.first.Apply(ctx, workerOwner, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict, "successful preview is single-use")
	enable := f.preview("enable")
	old := enable
	old.Version++
	_, err = f.first.Apply(ctx, workerOwner, old, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.exec("UPDATE candy_monitor_guard_instances SET protocol='obsolete' WHERE instance_id='worker-peer'")
	_, err = f.first.Apply(ctx, workerOwner, enable, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.exec("UPDATE candy_monitor_guard_instances SET protocol=$1 WHERE instance_id='worker-peer'", candyGuardProtocol)
	require.Equal(t, f.policy, f.apply(enable))
	var policies, revisions int
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM candy_monitor_policies),
		(SELECT count(*) FROM candy_monitor_revisions)`).Scan(&policies, &revisions))
	require.Equal(t, 1, policies)
	require.Equal(t, 2, revisions)
	f.exec("UPDATE candy_monitor_policies SET expires_at=clock_timestamp()-interval '1 second'")
	f.exec("UPDATE candy_monitor_targets SET next_due=clock_timestamp()-interval '1 minute'")
	jobs, err := f.second.Due(ctx, 4)
	require.NoError(t, err)
	require.Empty(t, jobs)
	require.NoError(t, f.first.Maintain(ctx))
	var closed bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT p.state='expired' AND t.next_due IS NULL
		FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id`).Scan(&closed))
	require.True(t, closed)
	f.budget(0, 0, 0, 0)
}

func TestCandyMonitorWorkerRechecksPendingBeforeReserving(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	f.activate()
	skip := func(job service.CandyMonitorJob, check service.CandyMonitorCheck, reason string) {
		t.Helper()
		running, err := f.second.Claim(ctx, job, check, "")
		require.NoError(t, err)
		require.Nil(t, running)
		f.status(job.ID, "skipped", reason)
		f.budget(0, 0, 0, 0)
	}
	j := f.due()
	c := f.check()
	c.Capacity.CheckedAt = c.Capacity.CheckedAt.Add(-time.Minute)
	skip(j, c, "capacity_unverified")
	j = f.due()
	f.exec("UPDATE candy_monitor_runs SET latest_start=clock_timestamp()-interval '1 second' WHERE id=$1", j.ID)
	skip(j, f.check(), "window_closed")
	j = f.due()
	f.exec("UPDATE candy_monitor_guard_instances SET protocol='obsolete' WHERE instance_id='worker-peer'")
	skip(j, f.check(), "fleet_unconfirmed")
	f.exec("UPDATE candy_monitor_guard_instances SET protocol=$1 WHERE instance_id='worker-peer'", candyGuardProtocol)
	j = f.due()
	f.exec("UPDATE account_groups SET priority=priority+1 WHERE account_id=$1", f.account)
	skip(j, f.check(), "membership_changed")
	j = f.due()
	var ack string
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE id=$1", workerOwner).Scan(&ack))
	f.exec("UPDATE settings SET value='{}' WHERE id=$1", workerOwner)
	f.exec("UPDATE settings SET value=$2 WHERE id=$1", workerOwner, ack)
	skip(j, f.check(), "authorization_revoked")
	require.NoError(t, f.second.Maintain(ctx))
	var paused bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT state='paused' AND
		NOT EXISTS(SELECT 1 FROM candy_evaluation_reports) FROM candy_monitor_policies WHERE id=$1`, f.policy).Scan(&paused))
	require.True(t, paused)
}

func TestCandyMonitorWorkerEmergencyStopAfterProviderResult(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	j := f.claim()
	f.dispatched(j, true)
	// Stop wins between the committed provider result and evidence promotion.
	// The confirmed calls must still be reconciled without changing membership.
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	f.status(j.ID, "cancelling", "emergency_stop")
	require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
	jobs, err := f.first.Due(ctx, 8)
	require.NoError(t, err)
	require.Empty(t, jobs)
	decide, err := f.second.Complete(ctx, j, "")
	require.NoError(t, err)
	require.False(t, decide)
	f.status(j.ID, "cancelled", "emergency_stop")
	f.budget(2, 0, 0, 0)
	require.ErrorIs(t, f.first.Decide(ctx, j, f.check()), candy.ErrConflict)
	var revoked bool
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT p.state='paused' AND p.version>$1 AND t.next_due IS NULL
		AND t.evidence IS NULL AND t.streak=0 AND t.decision='none'
		AND NOT EXISTS(SELECT 1 FROM candy_monitor_actions)
		AND EXISTS(SELECT 1 FROM account_groups g WHERE g.account_id=t.account_id AND g.group_id=p.group_id)
		FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id`, j.Version).Scan(&revoked))
	require.True(t, revoked)
}
