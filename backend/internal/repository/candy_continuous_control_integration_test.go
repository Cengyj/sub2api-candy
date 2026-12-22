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

// These tests start at the mutation boundary. Scoring and report replay
// are upstream, so use distinct synthetic proof IDs for each direction.
type continuousControlFixture struct {
	t           *testing.T
	tx          *sql.Tx
	initial     candyMembership
	keep, other int64
	job         service.CandyMonitorJob
	now         time.Time
}

func (f *continuousControlFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.tx.ExecContext(f.t.Context(), query, args...)
	require.NoError(f.t, err)
}

func (f *continuousControlFixture) check(query string, args ...any) {
	f.t.Helper()
	var ok bool
	require.NoError(f.t, f.tx.QueryRowContext(f.t.Context(), query, args...).Scan(&ok))
	require.True(f.t, ok, query)
}

func newContinuousControlFixture(t *testing.T, kind, mode string, explicit, existing bool) *continuousControlFixture {
	t.Helper()
	tx, m, keep, other := candyMembershipFixture(t)
	f := &continuousControlFixture{t: t, tx: tx, initial: m, keep: keep, other: other}
	ctx := t.Context()
	cfg := candy.MonitorConfig{Name: "continuous", IntervalSeconds: 120, FailureAction: kind, FailureThreshold: 2,
		Model: candy.ContinuousDefaultModel, Effort: "medium", Mode: "random", Rounds: 1, Timezone: "UTC", AcceptUnknownCost: true,
		GroupID: m.GroupID, AccountIDs: []int64{}}
	if explicit {
		cfg.GroupID, cfg.AccountIDs = 0, []int64{m.AccountID}
		f.exec("DELETE FROM account_groups WHERE account_id=$1", m.AccountID)
		var err error
		f.initial, err = lockCandyMembership(ctx, tx, m.AccountID, 0)
		require.NoError(t, err)
	}
	if kind == "move" {
		cfg.TargetGroupID = keep
		if !existing {
			require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO groups(name,platform)
				VALUES($1,'openai') RETURNING id`, uuid.NewString()).Scan(&cfg.TargetGroupID))
		}
	}
	f.job = service.CandyMonitorJob{ID: 12, AdminID: 123, Version: 1, GroupID: cfg.GroupID, AccountID: m.AccountID,
		Sequence: 2, Origin: "scheduled", UpstreamModel: cfg.Model, RunMode: mode, Config: cfg}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_policies
		(admin_id,group_id,name,config,state,run_mode,expires_at)
		VALUES($1,$2,$3,$4,'enabled',$5,TIMESTAMPTZ '9999-12-31 00:00:00+00') RETURNING id,NOW()`,
		f.job.AdminID, cfg.GroupID, cfg.Name, raw, mode).Scan(&f.job.PolicyID, &f.now))
	f.exec(`INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model,
		next_due,sequence,last_sequence,last_attempt,last_valid,evidence,decision,streak)
		VALUES ($1,$2,$3,$4,$5,NOW()+interval '120 seconds',2,2,'{"run_id":12}','{"run_id":12}','{}','remove',2)`,
		f.job.PolicyID, m.AccountID, f.initial.AccountGeneration, f.initial.GroupGeneration, cfg.Model)
	f.exec(`INSERT INTO candy_monitor_control_accounts(account_id) VALUES($1) ON CONFLICT DO NOTHING`, m.AccountID)
	guardMode := mode
	if mode != "standard" {
		guardMode = "simple_" + mode
	}
	f.exec(`INSERT INTO candy_monitor_guard_instances(instance_id,protocol,group_ids,run_mode,replicas,attested,expires_at,control_ids,control_epoch)
		VALUES($1,$2,'{}',$3,1,TRUE,NOW()+interval '1 minute',ARRAY[$4::bigint],
			(SELECT version FROM candy_monitor_control_epoch WHERE singleton))`,
		service.RequestIDPrefix(), candyGuardProtocol, guardMode, m.AccountID)
	return f
}

func (f *continuousControlFixture) apply() error {
	runIDs := []int64{11, 12}
	if f.job.ActionID > 0 {
		runIDs = []int64{21, 22, 23}
	}
	return applyContinuousControl(f.t.Context(), f.tx, f.job, runIDs, f.now)
}

func (f *continuousControlFixture) activate() {
	f.t.Helper()
	require.NoError(f.t, f.apply())
	require.ErrorIs(f.t, f.apply(), candy.ErrConflict, "the same decision cannot be applied twice")
	j := &f.job
	err := f.tx.QueryRowContext(f.t.Context(), `SELECT x.id FROM candy_monitor_actions x
		JOIN candy_monitor_targets t ON t.action_id=x.id
		WHERE x.policy_id=$1 AND x.account_id=$2 AND x.control_kind=$3 AND x.state='removed' AND x.sync='synced'
		AND x.retest_until>NOW()+interval '100 years' AND x.auto_restore_until=x.retest_until
		AND x.evidence_run_ids=ARRAY[11,12]::bigint[] AND x.account_generation=t.account_generation
		AND x.group_generation=t.group_generation AND t.evidence IS NULL AND t.streak=0 AND t.decision='none'
		AND t.sequence=2 AND t.last_sequence=2 AND t.last_attempt=t.last_valid AND t.last_valid->>'run_id'='12'
		AND t.next_due=NOW()+interval '120 seconds' AND NOT t.manual_override`,
		j.PolicyID, j.AccountID, j.Config.FailureAction).Scan(&j.ActionID)
	require.NoError(f.t, err)
	j.Origin, j.ID = "retest", 23
}

func (f *continuousControlFixture) restore() {
	f.t.Helper()
	require.NoError(f.t, f.apply())
	require.ErrorIs(f.t, f.apply(), candy.ErrConflict)
	j := f.job
	f.check(`SELECT x.state='restored' AND x.restored_at IS NOT NULL AND x.retest_until IS NULL
		AND x.auto_restore_until IS NULL AND x.evidence_run_ids=ARRAY[11,12]::bigint[]
		AND t.action_id IS NULL AND NOT t.manual_override AND t.next_due=NOW()+interval '120 seconds'
		AND t.evidence IS NULL AND t.streak=0 AND t.decision='none'
		AND t.account_generation=v.generation
		FROM candy_monitor_actions x JOIN candy_monitor_targets t USING(policy_id,account_id)
		JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=t.account_id
		WHERE x.id=$1`, j.ActionID)
	f.check(`SELECT count(*)=2 AND bool_and(detail->>'control_kind'=$2) AND
		bool_or(kind='removed' AND run_id=12 AND detail->'evidence_run_ids'='[11,12]'::jsonb) AND
		bool_or(kind='restored' AND run_id=23 AND detail->'evidence_run_ids'='[21,22,23]'::jsonb)
		FROM candy_monitor_events WHERE action_id=$1`, j.ActionID, j.Config.FailureAction)
	actual, err := lockCandyMembership(f.t.Context(), f.tx, j.AccountID, j.GroupID)
	require.NoError(f.t, err)
	require.Equal(f.t, f.initial.GroupIDs, actual.GroupIDs)
	require.Equal(f.t, f.initial.Priority, actual.Priority)
	require.Equal(f.t, f.initial.CreatedAt, actual.CreatedAt)
	f.check("SELECT schedulable AND status='active' FROM accounts WHERE id=$1", j.AccountID)
}

func TestCandyContinuousControlPause(t *testing.T) {
	for _, mode := range []string{"standard", "shared", "isolated"} {
		t.Run(mode, func(t *testing.T) {
			f := newContinuousControlFixture(t, "pause", mode, mode == "shared", false)
			a := f.job.AccountID
			f.exec(`UPDATE accounts SET extra='{"quota_limit":10}' WHERE id=$1`, a)
			f.exec(`UPDATE candy_monitor_targets SET account_generation=(SELECT generation FROM candy_monitor_membership_versions
				WHERE kind='account' AND object_id=$1) WHERE account_id=$1`, a)
			f.activate()
			f.check(`SELECT NOT schedulable AND status='active' AND
				ARRAY(SELECT group_id FROM account_groups WHERE account_id=$1 ORDER BY group_id)=$2
				FROM accounts WHERE id=$1`, a, pq.Array(f.initial.GroupIDs))
			f.check("SELECT schedulable FROM accounts WHERE id=$1", f.other)
			f.exec("UPDATE accounts SET rate_limit_reset_at=NOW()+interval '1 hour' WHERE id=$1", a)
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			require.ErrorIs(t, f.apply(), candy.ErrConflict, "temporary limits defer restoration")
			f.exec(`UPDATE accounts SET rate_limit_reset_at=NULL,extra=extra||'{"quota_used":10}' WHERE id=$1`, a)
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			require.ErrorIs(t, f.apply(), candy.ErrConflict, "exhausted quota defers restoration")
			f.exec(`UPDATE accounts SET extra=extra||'{"quota_used":0}' WHERE id=$1`, a)
			f.restore()
			f.check(`SELECT count(*)=2 AND count(DISTINCT payload->>'control_revision')=2
				FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`, a, service.SchedulerOutboxEventAccountChanged)
		})
	}
}

// Seed a snapshot taken after the expiry configuration was saved. Match
// generations so a conflict in this test must come from the deadline itself.
// This also lets an active action reach its deadline without a timed sleep.
func (f *continuousControlFixture) seedExpiry(autoPause, expired bool) {
	f.t.Helper()
	f.exec(`UPDATE accounts SET auto_pause_on_expired=$2,
		expires_at=NOW()+CASE WHEN $3 THEN interval '-1 hour' ELSE interval '1 hour' END
		WHERE id=$1 AND type='apikey'`, f.job.AccountID, autoPause, expired)
	f.exec(`WITH seeded AS (
		UPDATE candy_monitor_targets t SET account_generation=v.generation
		FROM candy_monitor_membership_versions v WHERE v.kind='account' AND v.object_id=t.account_id
		AND t.account_id=$1 AND t.policy_id=$2 RETURNING t.action_id,t.account_generation)
		UPDATE candy_monitor_actions x SET account_generation=s.account_generation
		FROM seeded s WHERE x.id=s.action_id`, f.job.AccountID, f.job.PolicyID)
}

func TestCandyContinuousControlAccountExpiry(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind+"/automatic stop disabled", func(t *testing.T) {
			f := newContinuousControlFixture(t, kind, "standard", false, false)
			f.seedExpiry(false, true)
			f.activate()
			f.restore()
			f.check(`SELECT NOT auto_pause_on_expired AND expires_at<clock_timestamp()
				AND schedulable FROM accounts WHERE id=$1`, f.job.AccountID)
		})
		t.Run(kind+"/automatic stop enabled", func(t *testing.T) {
			f := newContinuousControlFixture(t, kind, "standard", false, false)
			f.seedExpiry(true, true)
			require.ErrorIs(t, f.apply(), candy.ErrConflict)
			f.check(`SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions WHERE account_id=$1)
				AND NOT EXISTS(SELECT 1 FROM scheduler_outbox WHERE account_id=$1)`, f.job.AccountID)
			f.seedExpiry(true, false)
			f.activate()
			f.exec("SAVEPOINT before_deadline")
			f.seedExpiry(true, true)
			require.ErrorIs(t, f.apply(), candy.ErrConflict)
			f.check(`SELECT x.state='removed' AND x.restored_at IS NULL AND a.schedulable=(x.control_kind='move')
				AND (SELECT count(*) FROM scheduler_outbox WHERE account_id=x.account_id)=1
				FROM candy_monitor_actions x JOIN accounts a ON a.id=x.account_id WHERE x.id=$1`, f.job.ActionID)
			f.exec("ROLLBACK TO SAVEPOINT before_deadline")
			f.restore()
		})
	}
}

func TestCandyContinuousControlMove(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "new destination"
		if existing {
			name = "already a member"
		}
		t.Run(name, func(t *testing.T) {
			f := newContinuousControlFixture(t, "move", "standard", false, existing)
			a, g, d := f.job.AccountID, f.job.GroupID, f.job.Config.TargetGroupID
			checkUnrelated := func() {
				t.Helper()
				f.check(`SELECT priority=82 AND created_at='2024-05-07 12:34:56.123456+00'
					FROM account_groups WHERE account_id=$1 AND group_id=$2`, a, f.keep)
				f.check("SELECT priority=44 FROM account_groups WHERE account_id=$1 AND group_id=$2", f.other, g)
			}
			f.activate()
			checkUnrelated()
			f.check(`SELECT a.schedulable AND NOT EXISTS (SELECT 1 FROM account_groups WHERE account_id=a.id AND group_id=$2)
				AND x.target_added=$3 AND x.target_priority=b.priority AND x.target_created_at=b.created_at
				AND x.retained_group_ids=ARRAY(SELECT group_id FROM account_groups WHERE account_id=a.id ORDER BY group_id)
				FROM accounts a JOIN candy_monitor_actions x ON x.account_id=a.id
				JOIN account_groups b ON b.account_id=a.id AND b.group_id=x.target_group_id
				WHERE a.id=$1 AND x.id=$4`, a, g, !existing, f.job.ActionID)
			// Adding a new member advances the group's generation only.
			f.exec(`WITH newcomer AS (INSERT INTO accounts(name,platform,type)
				VALUES ($2,'openai','apikey') RETURNING id)
				INSERT INTO account_groups(account_id,group_id,priority)
				SELECT id,$1,20 FROM newcomer`, g, uuid.NewString())
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			f.restore()
			checkUnrelated()
			f.check(`SELECT count(*)=2 AND bool_and(payload->'group_ids' @> to_jsonb(ARRAY[$3::bigint,$4::bigint,$5::bigint]))
				FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`,
				a, service.SchedulerOutboxEventAccountGroupsChanged, g, d, f.keep)
		})
	}
}

func TestCandyContinuousControlHumanOverride(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		edit       func(*continuousControlFixture)
	}{
		{"explicit takeover", "pause", func(f *continuousControlFixture) {
			require.NoError(f.t, takeOverContinuousControl(f.t.Context(), f.tx, f.job.ActionID, "manual_override"))
		}},
		{"remain stopped", "pause", func(f *continuousControlFixture) {
			f.exec("UPDATE accounts SET schedulable=FALSE WHERE id=$1", f.job.AccountID)
		}},
		{"enabled and disabled again", "pause", func(f *continuousControlFixture) {
			f.exec("UPDATE accounts SET schedulable=TRUE WHERE id=$1", f.job.AccountID)
			f.exec("UPDATE accounts SET schedulable=FALSE WHERE id=$1", f.job.AccountID)
		}},
		{"changed destination priority", "move", func(f *continuousControlFixture) {
			f.exec("UPDATE account_groups SET priority=31 WHERE account_id=$1 AND group_id=$2", f.job.AccountID, f.job.Config.TargetGroupID)
		}},
		{"identical destination recreated", "move", func(f *continuousControlFixture) {
			f.exec("DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", f.job.AccountID, f.job.Config.TargetGroupID)
			f.exec(`INSERT INTO account_groups(account_id,group_id,priority,created_at)
				SELECT account_id,target_group_id,target_priority,target_created_at FROM candy_monitor_actions WHERE id=$1`, f.job.ActionID)
		}},
		{"disabled source", "move", func(f *continuousControlFixture) {
			f.exec("UPDATE groups SET status='disabled' WHERE id=$1", f.job.GroupID)
		}},
		{"retired destination", "move", func(f *continuousControlFixture) {
			f.exec("UPDATE groups SET deleted_at=NOW() WHERE id=$1", f.job.Config.TargetGroupID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContinuousControlFixture(t, tc.kind, "standard", false, false)
			f.activate()
			tc.edit(f)
			require.ErrorIs(t, f.apply(), candy.ErrConflict, "restoration must fail even before the next reconciliation")
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			require.ErrorIs(t, takeOverContinuousControl(t.Context(), f.tx, f.job.ActionID, "manual_override"), candy.ErrConflict)
			f.check(`SELECT x.state='taken_over' AND x.retest_until IS NULL AND x.auto_restore_until IS NULL
				AND t.manual_override AND t.next_due IS NULL AND t.action_id IS NULL AND t.evidence IS NULL
				AND (SELECT count(*) FROM candy_monitor_events WHERE action_id=x.id AND kind='taken_over')=1
				FROM candy_monitor_actions x JOIN candy_monitor_targets t USING(policy_id,account_id)
				WHERE x.id=$1`, f.job.ActionID)
			f.check(`SELECT schedulable=$2 AND EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$3)=$4
				FROM accounts WHERE id=$1`, f.job.AccountID, tc.kind == "move", f.job.GroupID, tc.kind == "pause")
			f.check("SELECT count(*)=1 FROM scheduler_outbox WHERE account_id=$1", f.job.AccountID)
		})
	}
}

func TestCandyContinuousControlPreconditions(t *testing.T) {
	f := newContinuousControlFixture(t, "move", "standard", false, false)
	ctx, j := t.Context(), f.job
	for _, ids := range [][]int64{nil, {12}, {11, 11}, {12, 12}, {13, 12}, {11, 13}} {
		require.ErrorIs(t, applyContinuousControl(ctx, f.tx, j, ids, f.now), candy.ErrConflict)
	}
	for _, mode := range []string{"shared", "isolated"} {
		f.job.RunMode = mode
		require.ErrorIs(t, f.apply(), candy.ErrConflict)
	}
	f.job = j
	for _, tc := range []struct {
		stmt string
		id   any
	}{
		{"UPDATE candy_monitor_guard_instances SET control_ids='{}' WHERE instance_id=$1", service.RequestIDPrefix()},
		{"UPDATE accounts SET schedulable=FALSE WHERE id=$1", j.AccountID},
		{"UPDATE accounts SET expires_at=NOW()-interval '1 hour' WHERE id=$1", j.AccountID},
		{"UPDATE groups SET require_privacy_set=TRUE WHERE id=$1", j.Config.TargetGroupID},
		{"UPDATE groups SET require_oauth_only=TRUE WHERE id=$1", j.Config.TargetGroupID},
	} {
		f.exec("SAVEPOINT blocked")
		f.exec(tc.stmt, tc.id)
		require.ErrorIs(t, f.apply(), candy.ErrConflict, tc.stmt)
		f.exec("ROLLBACK TO SAVEPOINT blocked")
		f.exec("RELEASE SAVEPOINT blocked")
	}
	f.check("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions WHERE account_id=$1)", j.AccountID)
	// Only a new action can be taken over here. A legacy removal remains
	// exclusively owned by the previous membership guard machinery.
	var legacy int64
	require.NoError(t, f.tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_actions
		(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,
		state,original_priority,original_created_at,evidence_run_ids,retained_group_ids)
		VALUES ($1,'old',1,$2,$3,0,0,'removed',17,NOW(),'{1,2,3}','{}') RETURNING id`,
		j.PolicyID, j.AccountID, j.GroupID).Scan(&legacy))
	require.ErrorIs(t, takeOverContinuousControl(ctx, f.tx, legacy, "manual_override"), candy.ErrConflict)
	require.ErrorIs(t, f.apply(), candy.ErrConflict)
	require.NoError(t, reconcileContinuousControls(ctx, f.tx))
	f.check("SELECT state='removed' AND control_kind='' FROM candy_monitor_actions WHERE id=$1", legacy)
}

func TestCandyContinuousControlAdmissionAndRollback(t *testing.T) {
	f := newContinuousControlFixture(t, "move", "standard", false, false)
	ctx := t.Context()
	reader := testTx(t)
	_, err := reader.ExecContext(ctx, "SELECT 1 FROM accounts WHERE id=$1 FOR SHARE", f.job.AccountID)
	require.NoError(t, err)
	f.exec("SAVEPOINT reading")
	require.ErrorIs(t, f.apply(), candy.ErrConflict)
	f.exec("ROLLBACK TO SAVEPOINT reading")
	require.NoError(t, reader.Rollback())
	for _, table := range []string{"scheduler_outbox", "candy_monitor_events"} {
		f.exec("SAVEPOINT broken")
		f.exec("CREATE TEMP TABLE " + table + " (LIKE public." + table + " INCLUDING DEFAULTS, CHECK(false)) ON COMMIT DROP")
		var pg *pq.Error
		require.ErrorAs(t, f.apply(), &pg)
		require.Equal(t, "23514", string(pg.Code))
		f.exec("ROLLBACK TO SAVEPOINT broken")
		f.exec("RELEASE SAVEPOINT broken")
		actual, err := lockCandyMembership(ctx, f.tx, f.job.AccountID, f.job.GroupID)
		require.NoError(t, err)
		require.Equal(t, f.initial, actual)
		f.check(`SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions WHERE account_id=$1)
			AND NOT EXISTS(SELECT 1 FROM scheduler_outbox WHERE account_id=$1)
			AND NOT EXISTS(SELECT 1 FROM candy_monitor_events WHERE account_id=$1)`, f.job.AccountID)
	}
	f.activate()
	f.restore()
}
