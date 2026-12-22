package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// An omitted account_type preserves the original group scope and explicit
// account lists. Recheck the live type even for an owned out-of-group retest.
const continuousAccountTypeSQL = `(COALESCE(p.config->>'account_type','')='' OR a.type=p.config->>'account_type')`

// Check the endpoints even for an empty group. Membership is read again
// on enrollment and each dispatch. The preview never holds an account slot.
func continuousEndpoints(ctx context.Context, tx *sql.Tx, c candy.MonitorConfig, lock bool) error {
	query := `SELECT id FROM groups WHERE id IN ($1,$2) AND id>0 AND deleted_at IS NULL
        AND status='active' AND platform='openai' ORDER BY id`
	if c.GroupID == 0 {
		query = `SELECT id FROM accounts WHERE id=ANY($1::bigint[]) AND deleted_at IS NULL
            AND platform='openai' AND type IN ('apikey','oauth') AND parent_account_id IS NULL ORDER BY id`
	}
	if lock {
		query += " FOR SHARE NOWAIT"
	}
	var ids []int64
	var err error
	if c.GroupID > 0 {
		err = tx.QueryRowContext(ctx, "SELECT ARRAY("+query+")", c.GroupID, c.TargetGroupID).Scan(pq.Array(&ids))
	} else {
		err = tx.QueryRowContext(ctx, "SELECT ARRAY("+query+")", pq.Array(c.AccountIDs)).Scan(pq.Array(&ids))
	}
	if err != nil {
		return candyMembershipError(err)
	}
	if c.GroupID == 0 {
		if !slices.Equal(ids, c.AccountIDs) {
			return candy.ErrNotFound
		}
	} else if !slices.Contains(ids, c.GroupID) || c.TargetGroupID > 0 && !slices.Contains(ids, c.TargetGroupID) {
		return candy.ErrNotFound
	}
	return nil
}

// Re-enabling renews a paused policy's retest grant. Check the same owned
// binding even when its current grant has been cleared. A pause is inside
// the full scope, a move is outside it. Only sampled pauses need IDs.
const continuousPreviewRetestsSQL = `
 SELECT count(*),count(*) FILTER (WHERE act.control_kind='move'),
        COALESCE(array_agg(t.account_id ORDER BY t.account_id) FILTER (
            WHERE act.control_kind='pause' AND t.account_id=ANY($2::bigint[])), '{}')
 FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id
 JOIN candy_monitor_actions act ON act.id=t.action_id AND act.policy_id=p.id
      AND act.account_id=t.account_id AND act.admin_id=p.admin_id AND act.group_id=p.group_id
 JOIN accounts a ON a.id=t.account_id AND a.deleted_at IS NULL AND a.status='active'
 LEFT JOIN account_groups ag ON ag.account_id=a.id AND ag.group_id=p.group_id
 JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=a.id
 LEFT JOIN candy_monitor_control_maintenance m ON m.account_id=a.id AND m.action_id=act.id AND m.generation=av.generation
 WHERE p.id=$1 AND p.admin_id=$3 AND p.deleted_at IS NULL AND p.config=$4::jsonb AND p.group_id=$5
   AND (p.group_id>0 OR t.account_id=ANY($2::bigint[]))
   AND NOT t.manual_override AND act.state='removed' AND act.sync='synced'
   AND (av.generation=t.account_generation OR m.generation>t.account_generation)
   AND a.platform='openai' AND a.type IN ('apikey','oauth') AND a.parent_account_id IS NULL
   AND a.schedulable=(act.control_kind='move')
   AND ` + continuousAccountTypeSQL + ` AND ` + monitorControlBinding

func (r *candyMonitorRepository) ContinuousScope(ctx context.Context, admin int64, cmd candy.MonitorCommand) (service.CandyMonitorSnapshot, error) {
	var out service.CandyMonitorSnapshot
	cfg := cmd.Config
	if !cfg.ValidContinuous() || admin < 1 || (cmd.ID == 0) != (cmd.Version == 0) || !slices.IsSorted(cfg.AccountIDs) {
		return out, candy.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if cmd.Op == "options" {
		// Effort hints need no site version or grant. Recheck the actor in
		// the read-only membership snapshot, without taking a write lock.
		err = monitorCheckAdmin(ctx, tx, admin, false)
	} else {
		out.Site, err = monitorSettingsTx(ctx, tx, false)
	}
	if err != nil {
		return out, err
	}
	if cmd.ID != 0 {
		var version int64
		var continuous, hasType, hasRecovery bool
		if err = tx.QueryRowContext(ctx, `SELECT version,config ? 'interval_seconds',config ? 'account_type',config ? 'recovery_mode'
          FROM candy_monitor_policies WHERE id=$1 AND admin_id=$2 AND deleted_at IS NULL`, cmd.ID, admin).
			Scan(&version, &continuous, &hasType, &hasRecovery); errors.Is(err, sql.ErrNoRows) {
			return out, candy.ErrNotFound
		}
		if err != nil {
			return out, err
		}
		if version != cmd.Version || !continuous || dropsPolicyOptions(cmd, hasType, hasRecovery) {
			return out, candy.ErrConflict
		}
	}
	if err = continuousEndpoints(ctx, tx, cfg, false); err != nil {
		return out, err
	}
	ids := cfg.AccountIDs
	out.Members = len(ids)
	if cfg.GroupID > 0 {
		err = tx.QueryRowContext(ctx, `WITH members AS MATERIALIZED (
           SELECT b.account_id FROM account_groups b JOIN accounts a ON a.id=b.account_id AND a.deleted_at IS NULL
           WHERE b.group_id=$1 AND ($2::text='' OR a.type=$2))
           SELECT count(*),ARRAY(SELECT account_id FROM members ORDER BY account_id LIMIT 100) FROM members`,
			cfg.GroupID, cfg.AccountType).Scan(&out.Members, pq.Array(&ids))
		if err != nil {
			return out, err
		}
	}
	if cmd.ID != 0 && len(ids) > 0 {
		// Sample first. As in refreshContinuousMembersSQL, a prior takeover
		// still applies when a member returns after its target was retired.
		err = tx.QueryRowContext(ctx, `SELECT ARRAY(
			SELECT s.id FROM unnest($2::bigint[]) s(id)
			WHERE EXISTS (SELECT 1 FROM candy_monitor_targets t
			              WHERE t.policy_id=$1 AND t.account_id=s.id AND t.manual_override)
			   OR EXISTS (SELECT 1 FROM candy_monitor_actions x
			              WHERE x.policy_id=$1 AND x.account_id=s.id AND x.admin_id=$3
			                AND x.control_kind<>'' AND x.state='taken_over')
			ORDER BY s.id)`, cmd.ID, pq.Array(ids), admin).Scan(pq.Array(&out.ManualOverrideIDs))
		if err != nil {
			return out, err
		}
	}
	if cmd.ID != 0 && cfg.FailureAction != "none" {
		raw, err := json.Marshal(cfg)
		if err != nil {
			return out, err
		}
		err = tx.QueryRowContext(ctx, continuousPreviewRetestsSQL, cmd.ID, pq.Array(ids), admin, raw, cfg.GroupID).
			Scan(&out.RetestTargets, &out.RetestsOutsideScope, pq.Array(&out.PausedRetestIDs))
		if err != nil {
			return out, err
		}
	}
	for _, id := range ids {
		out.Checks = append(out.Checks, service.CandyMonitorCheck{AccountID: id, Bound: cfg.GroupID > 0})
	}
	return out, tx.Commit()
}

// An old, still-open tab round-trips an allowlist of V1 configuration.
// Missing keys must not implicitly broaden the group or enable recovery.
func dropsPolicyOptions(cmd candy.MonitorCommand, hasType, hasRecovery bool) bool {
	return cmd.PolicySchema != 2 && (hasType && cmd.Config.AccountType == "" || hasRecovery && cmd.Config.RecoveryMode == "")
}

func saveContinuousPolicy(ctx context.Context, tx *sql.Tx, admin int64, cmd candy.MonitorCommand, p service.CandyMonitorPlan, site candy.MonitorSettings, previousGroup int64) (int64, error) {
	cfg, id := p.Config, cmd.ID
	if p.Preview == nil || !cfg.ValidContinuous() || !slices.IsSorted(cfg.AccountIDs) || p.Start != cmd.Start ||
		p.Mode != "standard" && p.Mode != "shared" && p.Mode != "isolated" || cfg.FailureAction == "move" && p.Mode != "standard" ||
		monitorDigest(cmd.Config) != monitorDigest(cfg) || monitorDigest(p.Preview.Config) != monitorDigest(cfg) {
		return 0, candy.ErrConflict
	}
	if err := continuousEndpoints(ctx, tx, cfg, true); err != nil {
		return 0, err
	}
	if p.Start && !site.Enabled {
		// Serialize a site transition with emergency stop. Retire stale
		// grants exactly as a normal site enable does, then start only this
		// explicitly approved revision.
		next := site
		next.Enabled = true
		enable := candy.MonitorCommand{Op: "update-settings", Settings: next, Version: site.Version}
		if err := updateMonitorSettings(ctx, tx, admin, enable, site); err != nil {
			return 0, err
		}
	}
	state := "draft"
	if p.Start {
		state = "enabled"
	} else if id > 0 {
		state = "paused"
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_policies
            (admin_id,group_id,name,config,state,run_mode,grant_epoch,compliance_version,expires_at)
            VALUES($1,$2,$3,$4,$5,$6,COALESCE((SELECT epoch FROM candy_monitor_authority WHERE admin_id=$1),0),$7,
                   CASE WHEN $5='enabled' THEN TIMESTAMPTZ '9999-12-31 00:00:00+00' END)
            RETURNING id`, admin, cfg.GroupID, cfg.Name, b, state, p.Mode, service.AdminComplianceVersion).Scan(&id)
	} else {
		if err = cancelCandyWork(ctx, tx, id, "config_changed"); err != nil {
			return 0, err
		}
		if cmd.PolicySchema == 2 {
			if _, err = tx.ExecContext(ctx, "SET LOCAL sub2api.candy_policy_schema = '2'"); err != nil {
				return 0, err
			}
		}
		err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_policies SET
             version=version+1,group_id=$2,name=$3,config=$4,state=$5,run_mode=$6,updated_at=clock_timestamp(),
             compliance_version=$7,grant_epoch=COALESCE((SELECT epoch FROM candy_monitor_authority WHERE admin_id=$8),0),
             expires_at=CASE WHEN $5='enabled' THEN TIMESTAMPTZ '9999-12-31 00:00:00+00' END,removal_until=NULL
             WHERE id=$1 AND admin_id=$8 AND version=$9 AND deleted_at IS NULL`, id, cfg.GroupID, cfg.Name, b, state, p.Mode, service.AdminComplianceVersion, admin, cmd.Version))
		if err != nil {
			return 0, err
		}
		// Do not discard a human takeover on edit or re-enable. A controlled
		// member can be outside the source and still needs its retests.
		if _, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_targets t WHERE t.policy_id=$1 AND t.action_id IS NULL
              AND (NOT t.manual_override OR ($2::bigint=0 AND NOT t.account_id=ANY($3::bigint[]))
                OR ($2::bigint>0 AND $2<>$4 AND NOT EXISTS(SELECT 1 FROM account_groups b WHERE b.group_id=$2 AND b.account_id=t.account_id)))`, id, cfg.GroupID, pq.Array(cfg.AccountIDs), previousGroup); err != nil {
			return 0, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET next_due=CASE WHEN $2 THEN $3::timestamptz END,
             rate_limit_until=NULL,evidence=NULL,decision='none',streak=0,reason='',last_valid=NULL
             WHERE policy_id=$1 AND action_id IS NOT NULL AND NOT manual_override`, id, p.Start, site.AsOf); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET version=version+1,decision='none',streak=0,
             retest_until=CASE WHEN $2 THEN TIMESTAMPTZ '9999-12-31 00:00:00+00' END,
             auto_restore_until=CASE WHEN $2 AND $3 THEN TIMESTAMPTZ '9999-12-31 00:00:00+00' END
             WHERE policy_id=$1 AND state='removed' AND control_kind IN ('pause','move')`, id, p.Start, cfg.RecoveryThreshold() > 0)
	}
	if err != nil {
		return 0, err
	}
	if err = monitorRevision(ctx, tx, id); err != nil {
		return 0, err
	}
	if err = reconcileContinuousControls(ctx, tx); err != nil {
		return 0, err
	}
	if err = refreshContinuousMembers(ctx, tx, id, site.AsOf); err != nil {
		return 0, err
	}
	return id, monitorEvent(ctx, tx, admin, id, 0, 0, 0, "save-policy", state)
}

// The caller holds the site row. Pre-v4 policies never participate. Worker
// scans must not accumulate writes on unchanged members.
func reconcileContinuousTargets(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if err := reconcileContinuousControls(ctx, tx); err != nil {
		return err
	}
	return refreshContinuousMembers(ctx, tx, 0, now)
}

// Match explicit accounts or current group members of the selected type.
// In particular, other members joining do not invalidate the sequence of an
// existing target. A removed member with an owned action stays for retests.
// Parent and unsupported accounts are visible as skips, never enrolled for
// control. A takeover is durable even if an account leaves and comes back.
const refreshContinuousMembersSQL = `
WITH policies AS MATERIALIZED (
 SELECT p.id,p.state,p.config,p.version,p.group_id
 FROM candy_monitor_policies p LEFT JOIN candy_monitor_authority auth ON auth.admin_id=p.admin_id
 WHERE p.deleted_at IS NULL AND p.config ? 'interval_seconds' AND
    (($1::bigint>0 AND p.id=$1) OR ($1=0 AND p.state='enabled' AND p.expires_at>$2
        AND p.grant_epoch=COALESCE(auth.epoch,0) AND p.compliance_version=$3))
), scopes AS (
 SELECT p.id,b.account_id FROM policies p JOIN account_groups b ON b.group_id=p.group_id WHERE p.group_id>0
 UNION ALL
 SELECT p.id,x.id::bigint FROM policies p CROSS JOIN LATERAL jsonb_array_elements_text(p.config->'account_ids') x(id)
 WHERE p.group_id=0
), live AS MATERIALIZED (
 SELECT p.id,s.account_id,p.state,p.version,p.config->>'model' AS model,
    COALESCE(av.generation,0) AS av,COALESCE(gv.generation,0) AS gv,
    p.config->>'failure_action' IN ('pause','move') AND p.state='enabled'
       AND a.platform='openai' AND a.type IN ('oauth','apikey') AND a.parent_account_id IS NULL AS controlled
 FROM scopes s JOIN policies p ON p.id=s.id JOIN accounts a ON a.id=s.account_id AND a.deleted_at IS NULL
 LEFT JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=a.id
 LEFT JOIN candy_monitor_membership_versions gv ON gv.kind='group' AND gv.object_id=p.group_id
 WHERE ` + continuousAccountTypeSQL + `
), retired AS (
 DELETE FROM candy_monitor_targets t USING policies p
 WHERE t.policy_id=p.id AND t.action_id IS NULL AND NOT t.manual_override
   AND NOT EXISTS(SELECT 1 FROM live l WHERE l.id=t.policy_id AND l.account_id=t.account_id)
), enrolled AS (
 INSERT INTO candy_monitor_control_accounts(account_id)
 SELECT DISTINCT l.account_id FROM live l WHERE l.controlled
   AND NOT EXISTS(SELECT 1 FROM candy_monitor_control_accounts k WHERE k.account_id=l.account_id)
 ORDER BY l.account_id ON CONFLICT DO NOTHING
), changed AS (
 SELECT l.*,l.controlled AND (
    NOT EXISTS (SELECT 1 FROM candy_monitor_control_accounts k WHERE k.account_id=l.account_id)
    OR EXISTS(SELECT 1 FROM candy_monitor_guard_instances i WHERE i.expires_at>$2 AND NOT l.account_id=ANY(i.control_ids))
 ) AS awaiting,EXISTS(SELECT 1 FROM candy_monitor_actions x WHERE x.policy_id=l.id AND x.account_id=l.account_id
   AND x.control_kind<>'' AND x.state='taken_over') AS overridden
 FROM live l LEFT JOIN candy_monitor_targets t ON t.policy_id=l.id AND t.account_id=l.account_id
 WHERE t.policy_id IS NULL OR (NOT t.manual_override AND t.action_id IS NULL AND (t.account_generation<>l.av OR (t.reason='fleet_unconfirmed' AND t.next_due IS NULL AND l.state='enabled'))
    AND NOT EXISTS(SELECT 1 FROM candy_monitor_runs r WHERE r.policy_id=l.id AND r.account_id=l.account_id
         AND r.version=l.version AND r.status IN ('pending','running','cancelling')))
)
INSERT INTO candy_monitor_targets AS t
 (policy_id,account_id,account_generation,group_generation,upstream_model,next_due,manual_override,reason)
 SELECT c.id,c.account_id,c.av,c.gv,c.model,
    CASE WHEN c.state='enabled' AND NOT c.overridden AND NOT c.awaiting THEN $2::timestamptz END,c.overridden,
    CASE WHEN c.overridden THEN 'manual_override' WHEN c.awaiting THEN 'fleet_unconfirmed' ELSE '' END FROM changed c ORDER BY c.id,c.account_id
 ON CONFLICT (policy_id,account_id) DO UPDATE SET account_generation=EXCLUDED.account_generation,
    group_generation=EXCLUDED.group_generation,upstream_model=EXCLUDED.upstream_model,
    rate_limit_until=NULL,evidence=NULL,decision='none',streak=0,reason=EXCLUDED.reason,last_valid=NULL,
    manual_override=EXCLUDED.manual_override,
    next_due=CASE WHEN NOT EXCLUDED.manual_override THEN COALESCE(t.next_due,EXCLUDED.next_due) END
 WHERE t.action_id IS NULL AND NOT t.manual_override AND (t.account_generation<>EXCLUDED.account_generation
    OR t.next_due IS NULL AND EXCLUDED.next_due IS NOT NULL)`

func refreshContinuousMembers(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, refreshContinuousMembersSQL, id, now, service.AdminComplianceVersion); err != nil {
		return err
	}
	// Never rebase an in-flight permit onto a new account generation. Stop
	// only the departed/changed member, leaving sibling leases untouched.
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.policy_id
        FROM candy_monitor_runs r JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.version=r.version
        LEFT JOIN candy_monitor_targets t ON t.policy_id=r.policy_id AND t.account_id=r.account_id
        LEFT JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=r.account_id
        WHERE r.status IN ('pending','running','cancelling') AND r.status<>'cancelling'
          AND p.deleted_at IS NULL AND p.config ? 'interval_seconds' AND ($1::bigint=0 OR p.id=$1)
          AND (t.policy_id IS NULL OR t.manual_override OR t.account_generation<>COALESCE(v.generation,0)
             OR t.action_id IS DISTINCT FROM r.action_id) ORDER BY r.id LIMIT 100`, id)
	if err != nil {
		return err
	}
	var stale [][2]int64
	for rows.Next() {
		var pair [2]int64
		if err = rows.Scan(&pair[0], &pair[1]); err != nil {
			_ = rows.Close()
			return err
		}
		stale = append(stale, pair)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, pair := range stale {
		ids, err := stopCandyRuns(ctx, tx, []int64{pair[1]}, pair[0], "membership_changed")
		if err != nil {
			return err
		}
		if err = stopCandyReports(ctx, tx, ids); err != nil {
			return err
		}
	}
	return nil
}
