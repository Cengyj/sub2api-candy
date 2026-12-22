package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

type candyMonitorRepository struct {
	db                *sql.DB
	maintenanceCursor atomic.Int64
	historyCursor     atomic.Pointer[candyHistoryProgress]
}

func NewCandyMonitorRepository(db *sql.DB) service.CandyMonitorStore {
	return &candyMonitorRepository{db: db}
}

func monitorSettingsTx(ctx context.Context, tx *sql.Tx, lock bool) (candy.MonitorSettings, error) {
	var s candy.MonitorSettings
	const fields = `version,enabled,allow_removal,allow_auto_restore,daily_budget,account_budget,concurrency`
	q := `SELECT ` + fields + `,clock_timestamp() FROM candy_monitor_settings WHERE singleton`
	if lock {
		// The outer projection runs only once the locked row is returned.
		// A clock read in the FOR UPDATE projection can precede a lock wait.
		q = `WITH locked AS MATERIALIZED (SELECT ` + fields + `
			FROM candy_monitor_settings WHERE singleton FOR UPDATE)
			SELECT locked.*,clock_timestamp() FROM locked`
	}
	err := tx.QueryRowContext(ctx, q).Scan(&s.Version, &s.Enabled, &s.AllowRemoval, &s.AllowAutoRestore, &s.DailyBudget, &s.AccountBudget, &s.Concurrency, &s.AsOf)
	s.AsOf = s.AsOf.UTC()
	return s, err
}

func (r *candyMonitorRepository) Settings(ctx context.Context, details bool) (candy.MonitorSettings, error) {
	return r.settings(ctx, details, 0)
}

// Keep the owner's counts in the same snapshot as the site-wide usage
// figures. Internal settings reads and write commands have no owner scope.
func (r *candyMonitorRepository) AdminSettings(ctx context.Context, admin int64) (candy.MonitorSettings, error) {
	if admin <= 0 || candy.MonitorRunID(ctx) != 0 {
		return candy.MonitorSettings{}, candy.ErrNotFound
	}
	return r.settings(ctx, true, admin)
}

func (r *candyMonitorRepository) settings(ctx context.Context, details bool, admin int64) (candy.MonitorSettings, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return candy.MonitorSettings{}, err
	}
	defer func() { _ = tx.Rollback() }()
	s, err := monitorSettingsTx(ctx, tx, false)
	if err != nil {
		return s, err
	}
	if details {
		// The exact round receipt can precede settlement, including for a
		// multi-round legacy run. Show it as sent without changing reservations
		// or the internal legacy budget used to make scheduling decisions.
		var continuousSent, legacySent, visible, enabled int
		err = tx.QueryRowContext(ctx, `WITH live AS MATERIALIZED (
 SELECT id,report_id,policy_id,account_id,admin_id FROM candy_monitor_runs WHERE lease_until IS NOT NULL
), policies AS (
 SELECT count(*) AS visible,count(*) FILTER (WHERE `+monitorPolicyState+`='enabled') AS enabled
 FROM candy_monitor_policies p CROSS JOIN (SELECT $3::text AS version) compliance
 `+monitorPolicyGrantJoin+`
 WHERE $2::bigint>0 AND p.admin_id=$2 AND p.deleted_at IS NULL
), receipts AS (
 SELECT count(*) FILTER (WHERE b.continuous) AS continuous_sent,
        count(*) FILTER (WHERE NOT b.continuous) AS legacy_sent
 FROM live r
 JOIN candy_evaluation_reports e ON e.id=r.report_id AND e.monitor_run_id=r.id
   AND e.admin_id=r.admin_id AND e.account_id=r.account_id
 JOIN candy_monitor_reservations b ON b.run_id=r.id AND b.account_id=r.account_id AND b.policy_id=r.policy_id
   AND b.release_at>$1 AND b.state='uncertain'
 JOIN candy_evaluation_rounds q ON q.report_id=e.id AND q.number=b.number AND q.called AND NOT q.dispatch_uncertain
), usage_counts AS (
 SELECT count(*) FILTER(WHERE NOT continuous AND state='confirmed'),count(*) FILTER(WHERE NOT continuous AND state='reserved'),
 count(*) FILTER(WHERE NOT continuous AND state='uncertain'),
 count(*) FILTER(WHERE continuous AND state='confirmed'),count(*) FILTER(WHERE continuous AND state='reserved'),
 count(*) FILTER(WHERE continuous AND state='uncertain'),
 (SELECT count(*) FROM live),
 (SELECT count(*) FROM candy_monitor_actions WHERE state IN ('removed','conflict') OR sync<>'synced')
 FROM candy_monitor_reservations WHERE release_at>$1
)
 SELECT usage_counts.*,receipts.continuous_sent,receipts.legacy_sent,policies.visible,policies.enabled
 FROM usage_counts CROSS JOIN receipts CROSS JOIN policies
 WHERE $2::bigint=0 OR EXISTS (SELECT 1 FROM users u
     WHERE u.id=$2 AND u.role='admin' AND u.status='active' AND u.deleted_at IS NULL)`,
			s.AsOf, admin, service.AdminComplianceVersion).Scan(&s.Used, &s.Reserved, &s.Uncertain,
			&s.ContinuousUsed, &s.ContinuousReserved, &s.ContinuousUncertain, &s.Running, &s.Unresolved,
			&continuousSent, &legacySent, &visible, &enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return candy.MonitorSettings{}, candy.ErrNotFound
		}
		if err != nil {
			return s, err
		}
		if admin > 0 {
			s.VisiblePolicies, s.EnabledPolicies = &visible, &enabled
			s.Used += legacySent
			s.Uncertain -= legacySent
		}
		s.ContinuousUsed += continuousSent
		s.ContinuousUncertain -= continuousSent
	}
	return s, tx.Commit()
}

// Authorization is server-side. The owner and the exact versioned acceptance
// stay locked through each short dispatch or membership transaction.
func monitorAuthorize(ctx context.Context, tx *sql.Tx, id int64) error {
	return monitorCheckAdmin(ctx, tx, id, true)
}

func monitorCheckAdmin(ctx context.Context, tx *sql.Tx, id int64, lock bool) error {
	var raw string
	query := `SELECT s.value FROM users u JOIN settings s ON s.key=$2
 WHERE u.id=$1 AND u.role='admin' AND u.status='active' AND u.deleted_at IS NULL`
	if lock {
		query += " FOR SHARE OF u,s"
	}
	err := tx.QueryRowContext(ctx, query, id, "admin_compliance_acknowledgement:"+strconv.FormatInt(id, 10)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	var ack service.AdminComplianceAcknowledgement
	if json.Unmarshal([]byte(raw), &ack) != nil || ack.Version != service.AdminComplianceVersion || ack.AdminUserID != id {
		return candy.ErrNotFound
	}
	return nil
}

func monitorRevision(ctx context.Context, tx *sql.Tx, policyID int64) error {
	return candyChanged(tx.ExecContext(ctx, `INSERT INTO candy_monitor_revisions(policy_id,version,config,run_mode)
 SELECT id,version,config,run_mode FROM candy_monitor_policies WHERE id=$1`, policyID))
}
func monitorEvent(ctx context.Context, tx *sql.Tx, adminID, policyID, accountID, actionID, runID int64, kind, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_events(admin_id,policy_id,account_id,action_id,run_id,kind,reason)
 VALUES($1,NULLIF($2::bigint,0),NULLIF($3::bigint,0),NULLIF($4::bigint,0),NULLIF($5::bigint,0),$6,$7)`,
		adminID, policyID, accountID, actionID, runID, kind, reason)
	return err
}

func monitorDigest(values ...any) string {
	// All inputs are internal DTOs composed of JSON primitives.
	b, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}
func monitorConfigHash(j service.CandyMonitorJob, accountGen, groupGen int64) string {
	return monitorDigest(j.Config, j.RunMode, j.PolicyID, j.Version, j.AccountID, j.UpstreamModel, j.GroupID, j.ActionID, accountGen, groupGen, candy.Version, service.AdminComplianceVersion)
}

func monitorPreviewDigest(p service.CandyMonitorPlan) string {
	if p.Config.Continuous() {
		// A new member joining between preview and save is within the
		// authorized group. A different destination, action, actor, grant,
		// revision or start switch is not. Actor and epoch are row predicates.
		return monitorDigest("continuous-v1", p.PolicyID, p.Version, p.Config, p.Mode, p.SiteVersion, p.Start, service.AdminComplianceVersion)
	}
	// Availability is re-evaluated live. Bind the stable identity, owner-scoped
	// action, site revision and membership generations, never volatile counters.
	var actionID, version int64
	if p.Action != nil {
		actionID, version = p.Action.ID, p.Action.Version
	}
	ids := make([][3]int64, len(p.Checks))
	for i, c := range p.Checks {
		ids[i] = [3]int64{c.AccountID, c.AccountGeneration, c.GroupGeneration}
	}
	var models []string
	if p.Preview != nil {
		for _, target := range p.Preview.Targets {
			models = append(models, target.UpstreamModel)
		}
	}
	digest := monitorDigest(p.PolicyID, p.Version, p.Config, models, ids, p.Mode, p.SiteVersion, actionID, version, service.AdminComplianceVersion)
	if p.Start {
		// An ordinary legacy preview never authorizes a site transition.
		return monitorDigest("legacy-enable-site-v1", digest)
	}
	return digest
}
func (r *candyMonitorRepository) Preview(ctx context.Context, admin int64, p service.CandyMonitorPlan) (string, time.Time, error) {
	id := uuid.NewString()
	var expires time.Time
	err := r.db.QueryRowContext(ctx, `INSERT INTO candy_monitor_previews(id,admin_id,digest,grant_epoch,expires_at)
 VALUES($1,$2,$3,COALESCE((SELECT epoch FROM candy_monitor_authority WHERE admin_id=$2),0),clock_timestamp()+interval '5 minutes') RETURNING expires_at`, id, admin, monitorPreviewDigest(p)).Scan(&expires)
	return id, expires, err
}

func (r *candyMonitorRepository) Snapshot(ctx context.Context, group int64, ids []int64, policyID int64) (service.CandyMonitorSnapshot, error) {
	var p service.CandyMonitorSnapshot
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return p, err
	}
	defer func() { _ = tx.Rollback() }()
	p.Site, err = monitorSettingsTx(ctx, tx, false)
	if err != nil {
		return p, err
	}
	if len(ids) == 0 {
		if group <= 0 {
			return p, candy.ErrInvalid
		}
		err = tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT account_id FROM account_groups WHERE group_id=$1 ORDER BY account_id LIMIT 101)`, group).Scan(pq.Array(&ids))
		if err != nil {
			return p, err
		}
	}
	if len(ids) < 1 || len(ids) > 100 {
		return p, candy.ErrInvalid
	}
	rows, err := tx.QueryContext(ctx, `SELECT x.id, COALESCE(a.generation,0), COALESCE(g.generation,0),
 ($2::bigint=0 OR EXISTS(SELECT 1 FROM account_groups b WHERE b.group_id=$2 AND b.account_id=x.id))
 FROM unnest($1::bigint[]) WITH ORDINALITY x(id,idx)
 LEFT JOIN candy_monitor_membership_versions a ON a.kind='account' AND a.object_id=x.id
 LEFT JOIN candy_monitor_membership_versions g ON g.kind='group' AND g.object_id=$2 ORDER BY x.idx`, pq.Array(ids), group)
	if err != nil {
		return p, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c service.CandyMonitorCheck
		if err = rows.Scan(&c.AccountID, &c.AccountGeneration, &c.GroupGeneration, &c.Bound); err != nil {
			return p, err
		}
		p.Checks = append(p.Checks, c)
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	l := candy.ScheduleLimits{SiteBudget: p.Site.DailyBudget, AccountBudget: p.Site.AccountBudget, Concurrency: p.Site.Concurrency}
	budgets, err := tx.QueryContext(ctx, `SELECT account_id,policy_id=$1,release_at FROM candy_monitor_reservations WHERE NOT continuous AND release_at>$2 ORDER BY release_at LIMIT 10001`, policyID, p.Site.AsOf)
	if err != nil {
		return p, err
	}
	defer func() { _ = budgets.Close() }()
	for budgets.Next() {
		var b candy.ScheduleReservation
		if err = budgets.Scan(&b.AccountID, &b.SamePolicy, &b.ReleaseAt); err != nil {
			return p, err
		}
		l.Reservations = append(l.Reservations, b)
	}
	if err = budgets.Err(); err != nil {
		return p, err
	}
	busy, err := tx.QueryContext(ctx, `SELECT GREATEST(r.lease_until,r.window_end,$1::timestamptz+interval '1 second') FROM candy_monitor_runs r WHERE r.lease_until IS NOT NULL LIMIT 9`, p.Site.AsOf)
	if err != nil {
		return p, err
	}
	defer func() { _ = busy.Close() }()
	for busy.Next() {
		var u time.Time
		if err = busy.Scan(&u); err != nil {
			return p, err
		}
		l.BusyUntil = append(l.BusyUntil, u)
	}
	if err = busy.Err(); err != nil {
		return p, err
	}
	p.Limits = l
	return p, tx.Commit()
}

func monitorCurrentGrant(ctx context.Context, tx *sql.Tx, policyID int64) (bool, error) {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM candy_monitor_policies p
 LEFT JOIN candy_monitor_authority g ON p.admin_id=g.admin_id
 WHERE p.id=$1 AND p.deleted_at IS NULL AND p.grant_epoch=COALESCE(g.epoch,0) AND p.compliance_version=$2)`,
		policyID, service.AdminComplianceVersion).Scan(&valid)
	return valid, err
}
