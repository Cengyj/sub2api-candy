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
)

func monitorReplay(ctx context.Context, q candyGuardQuerier, admin int64, cmd candy.MonitorCommand) (int64, bool, error) {
	var owner, id int64
	var digest string
	err := q.QueryRowContext(ctx, `SELECT admin_id,digest,object_id FROM candy_monitor_operations WHERE operation_id=$1`, cmd.OperationID).Scan(&owner, &digest, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if owner != admin || digest != monitorDigest(cmd) {
		return 0, false, candy.ErrConflict
	}
	return id, true, nil
}

func (r *candyMonitorRepository) Replay(ctx context.Context, admin int64, cmd candy.MonitorCommand) (int64, bool, error) {
	return monitorReplay(ctx, r.db, admin, cmd)
}

func (r *candyMonitorRepository) Apply(ctx context.Context, admin int64, cmd candy.MonitorCommand, p service.CandyMonitorPlan) (int64, error) {
	if admin < 1 || cmd.OperationID == "" || !cmd.ValidStartSiteVersion() || cmd.StartSiteVersion != 0 && cmd.Op != "enable" {
		return 0, candy.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return 0, err
	}
	if err = monitorAuthorize(ctx, tx, admin); err != nil {
		return 0, err
	}
	if id, found, err := monitorReplay(ctx, tx, admin, cmd); err != nil || found {
		return id, err
	}
	if cmd.Op == "update-settings" && cmd.Settings.Enabled && !site.Enabled || cmd.Op == "enable" || cmd.Op == "arm-removal" || cmd.Op == "authorize-restore" || cmd.Op == "authorize-retest" || cmd.Op == "observe-once" || cmd.Op == "save-policy" && cmd.Start {
		if err = RequireCandyMonitorFleetTx(ctx, tx); err != nil {
			return 0, err
		}
	}
	switch cmd.Op {
	case "save-policy", "enable", "arm-removal", "authorize-retest", "authorize-restore", "restore", "take-over":
		if (cmd.Op == "save-policy" || cmd.Op == "enable" || cmd.Op == "arm-removal") && (p.PolicyID != cmd.ID || p.Version != cmd.Version) {
			return 0, candy.ErrConflict
		}
		if cmd.PreviewID == "" || p.SiteVersion != site.Version {
			return 0, candy.ErrConflict
		}
		err = candyChanged(tx.ExecContext(ctx, `DELETE FROM candy_monitor_previews WHERE id=$1 AND admin_id=$2 AND digest=$3 AND expires_at>clock_timestamp() AND grant_epoch=COALESCE((SELECT epoch FROM candy_monitor_authority WHERE admin_id=$2),0)`, cmd.PreviewID, admin, monitorPreviewDigest(p)))
		if err != nil {
			return 0, err
		}
	}
	id := cmd.ID
	switch cmd.Op {
	case "update-settings", "emergency-stop":
		if cmd.Op == "update-settings" && cmd.Settings.AllowRemoval && (!site.AllowRemoval || !site.AllowAutoRestore && cmd.Settings.AllowAutoRestore) &&
			(p.Mode != "standard" || len(p.Checks) != 1 || !p.Checks[0].GuardReady) {
			return 0, candy.ErrConflict
		}
		err = updateMonitorSettings(ctx, tx, admin, cmd, site)
	case "cancel":
		err = cancelCandyRun(ctx, tx, admin, id)
	case "delete":
		err = deleteCandyPolicy(ctx, tx, admin, cmd)
	case "save-policy", "enable", "pause", "arm-removal", "disarm-removal", "observe-once":
		id, err = applyMonitorPolicy(ctx, tx, admin, cmd, p, site)
	case "authorize-retest", "authorize-restore", "restore", "take-over", "revoke-retest", "revoke-restore", "retry-sync":
		check := service.CandyMonitorCheck{RunMode: p.Mode}
		if len(p.Checks) == 1 {
			check = p.Checks[0]
		}
		err = applyCandyActionCommand(ctx, tx, admin, cmd, site, check)
	default:
		return 0, candy.ErrInvalid
	}
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO candy_monitor_operations(operation_id,admin_id,digest,object_id) VALUES($1,$2,$3,$4)`, cmd.OperationID, admin, monitorDigest(cmd), id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func applyMonitorPolicy(ctx context.Context, tx *sql.Tx, admin int64, cmd candy.MonitorCommand, p service.CandyMonitorPlan, site candy.MonitorSettings) (int64, error) {
	id := cmd.ID
	var version int64
	var cfg candy.MonitorConfig
	var state, mode string
	var expires, armed sql.NullTime
	var unresolved bool
	if id > 0 {
		var b []byte
		err := tx.QueryRowContext(ctx, `SELECT version,config,state,run_mode,expires_at,removal_until,
 EXISTS(SELECT 1 FROM candy_monitor_actions WHERE policy_id=$1 AND state IN ('removed','conflict'))
 FROM candy_monitor_policies WHERE id=$1 AND admin_id=$2 AND deleted_at IS NULL FOR UPDATE`, id, admin).Scan(&version, &b, &state, &mode, &expires, &armed, &unresolved)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, candy.ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		if version != cmd.Version {
			return 0, candy.ErrConflict
		}
		if err = json.Unmarshal(b, &cfg); err != nil {
			return 0, err
		}
	} else if cmd.Op != "save-policy" || cmd.Version != 0 {
		return 0, candy.ErrInvalid
	}

	if cmd.Op == "save-policy" && (cmd.Config.Continuous() || p.Config.Continuous() || cmd.Start || p.Start) {
		if id != 0 && (!cfg.Continuous() || dropsPolicyOptions(cmd, cfg.AccountType != "", cfg.RecoveryMode != "")) ||
			unresolved && (mode != p.Mode || monitorDigest(cfg) != monitorDigest(p.Config)) {
			return 0, candy.ErrConflict
		}
		return saveContinuousPolicy(ctx, tx, admin, cmd, p, site, cfg.GroupID)
	}
	if (cfg.Continuous() || unresolved) && cmd.Op != "pause" {
		return 0, candy.ErrConflict
	}
	switch cmd.Op {
	case "pause":
		return id, pauseCandyPolicy(ctx, tx, id, "paused")
	case "observe-once":
		if valid, err := monitorCurrentGrant(ctx, tx, id); err != nil {
			return 0, err
		} else if !valid {
			return 0, candy.ErrConflict
		}
		if mode != p.Mode || !site.Enabled || !cfg.AcceptUnknownCost {
			return 0, candy.ErrConflict
		}
		if err := enqueueCandyOnce(ctx, tx, admin, id, version, site.AsOf); err != nil {
			return 0, err
		}
	case "save-policy":
		if monitorDigest(cmd.Config) != monitorDigest(p.Config) {
			return 0, candy.ErrConflict
		}
		var err error
		id, err = saveMonitorPolicy(ctx, tx, admin, id, state, p)
		if err != nil {
			return 0, err
		}
	case "enable", "arm-removal", "disarm-removal":
		startSite := cmd.StartSiteVersion > 0
		if cmd.Start || p.Start != startSite {
			return 0, candy.ErrConflict
		}
		if startSite && (cmd.Op != "enable" || site.Enabled || armed.Valid || cmd.StartSiteVersion != p.SiteVersion ||
			p.SiteVersion != site.Version || p.Config.Continuous() || p.Action != nil) {
			return 0, candy.ErrConflict
		}
		if cmd.Op != "enable" {
			valid, err := monitorCurrentGrant(ctx, tx, id)
			if err != nil {
				return 0, err
			}
			if !valid && cmd.Op == "disarm-removal" {
				return id, pauseCandyPolicy(ctx, tx, id, "authorization_revoked")
			}
			if !valid {
				return 0, candy.ErrConflict
			}
		}
		if mode != p.Mode || !site.Enabled && !startSite || !cfg.AcceptUnknownCost {
			return 0, candy.ErrConflict
		}
		if cmd.Op != "disarm-removal" && (monitorDigest(cfg) != monitorDigest(p.Config) || p.Preview == nil || p.Preview.Eligible != len(cfg.AccountIDs) || p.Preview.Estimated7d <= 0) {
			return 0, candy.ErrConflict
		}
		if cmd.Op == "enable" && state == "enabled" {
			return 0, candy.ErrConflict
		}
		if cmd.Op != "enable" && (state != "enabled" || !expires.Valid || !expires.Time.After(site.AsOf)) {
			return 0, candy.ErrConflict
		}
		if cmd.Op == "arm-removal" && (armed.Valid || !site.AllowRemoval || mode != "standard" || p.Preview.RemovalBlock != "" || p.Preview.EarliestDecision == nil || !p.Preview.EarliestDecision.Before(expires.Time)) {
			return 0, candy.ErrConflict
		}
		if cmd.Op == "disarm-removal" && !armed.Valid {
			return 0, candy.ErrConflict
		}
		if startSite {
			// Reuse the normal transition, including its revocation of stale
			// work. Later membership or activation failures roll it back.
			next := site
			next.Enabled = true
			enable := candy.MonitorCommand{Op: "update-settings", Settings: next, Version: site.Version}
			if err := updateMonitorSettings(ctx, tx, admin, enable, site); err != nil {
				return 0, err
			}
		}
		if err := activateMonitorPolicy(ctx, tx, id, cmd.Op, cfg, p, expires.Time, site.AsOf); err != nil {
			return 0, err
		}
	default:
		return 0, candy.ErrInvalid
	}
	return id, monitorEvent(ctx, tx, admin, id, 0, 0, 0, cmd.Op, "")
}

func monitorScopeValid(p service.CandyMonitorPlan) bool {
	if len(p.Checks) == 0 || len(p.Checks) != len(p.Config.AccountIDs) || len(p.Checks) > 100 || p.Preview == nil || len(p.Preview.Targets) != len(p.Checks) {
		return false
	}
	for i, c := range p.Checks {
		if c.AccountID != p.Config.AccountIDs[i] || p.Preview.Targets[i].AccountID != c.AccountID || i > 0 && c.AccountID <= p.Checks[i-1].AccountID {
			return false
		}
	}
	return true
}

func monitorConfirmedMembership(ctx context.Context, tx *sql.Tx, c service.CandyMonitorCheck, group int64) (candyMembership, error) {
	m, err := lockCandyMembership(ctx, tx, c.AccountID, group)
	if errors.Is(err, service.ErrAccountNotFound) || errors.Is(err, service.ErrGroupNotFound) {
		return m, candy.ErrConflict
	}
	if err != nil {
		return m, err
	}
	if (group > 0 && !m.Bound) || m.AccountGeneration != c.AccountGeneration || m.GroupGeneration != c.GroupGeneration {
		return m, candy.ErrConflict
	}
	return m, nil
}

func saveMonitorPolicy(ctx context.Context, tx *sql.Tx, admin, id int64, state string, p service.CandyMonitorPlan) (int64, error) {
	if !monitorScopeValid(p) {
		return 0, candy.ErrConflict
	}
	if _, err := candy.NewSchedule(p.Config); err != nil {
		return 0, err
	}
	b, err := json.Marshal(p.Config)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_policies(admin_id,group_id,name,config,state,run_mode) VALUES ($1,$2,$3,$4,'draft',$5) RETURNING id`, admin, p.Config.GroupID, p.Config.Name, b, p.Mode).Scan(&id)
	} else {
		if state == "enabled" {
			var armed bool
			if err = tx.QueryRowContext(ctx, `SELECT removal_until IS NOT NULL FROM candy_monitor_policies WHERE id=$1`, id).Scan(&armed); err != nil {
				return 0, err
			}
			// Require disarming first so that releasing a guard cannot invalidate
			// the very membership snapshot that is being confirmed.
			if armed {
				return 0, candy.ErrConflict
			}
			if err = cancelCandyWork(ctx, tx, id, "config_changed"); err != nil {
				return 0, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_policies SET version=version+1,state='draft',config=$2,name=$3,group_id=$4,
 run_mode=$5,updated_at=clock_timestamp(),expires_at=NULL,removal_until=NULL WHERE id=$1`, id, b, p.Config.Name, p.Config.GroupID, p.Mode)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_targets WHERE policy_id=$1`, id)
		}
	}
	if err != nil {
		return 0, err
	}
	for i, c := range p.Checks {
		if _, err = monitorConfirmedMembership(ctx, tx, c, p.Config.GroupID); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO candy_monitor_targets(policy_id,account_id,account_generation,group_generation,upstream_model) VALUES($1,$2,$3,$4,$5)`, id, c.AccountID, c.AccountGeneration, c.GroupGeneration, p.Preview.Targets[i].UpstreamModel)
		if err != nil {
			return 0, err
		}
	}
	return id, monitorRevision(ctx, tx, id)
}

func activateMonitorPolicy(ctx context.Context, tx *sql.Tx, id int64, op string, cfg candy.MonitorConfig, p service.CandyMonitorPlan, expires, now time.Time) error {
	schedule, err := candy.NewSchedule(cfg)
	if err != nil {
		return err
	}
	if op == "enable" {
		expires = now.Add(time.Duration(cfg.DurationDays) * 24 * time.Hour)
	}
	if op != "disarm-removal" && (!monitorScopeValid(p) || !slices.Equal(cfg.AccountIDs, p.Config.AccountIDs)) {
		return candy.ErrConflict
	}
	if err = cancelCandyWork(ctx, tx, id, "config_changed"); err != nil {
		return err
	}
	var until *time.Time
	if op == "arm-removal" || op == "disarm-removal" {
		if cfg.GroupID == 0 || len(cfg.AccountIDs) != 1 || cfg.Rounds != 2 || cfg.IntervalMinutes != 360 || cfg.Mode != "random" {
			return candy.ErrConflict
		}
		m, err := lockCandyMembership(ctx, tx, cfg.AccountIDs[0], cfg.GroupID)
		if err != nil {
			return err
		}
		if op == "arm-removal" {
			c := p.Checks[0]
			if !c.GuardReady || c.AccountGeneration != m.AccountGeneration || c.GroupGeneration != m.GroupGeneration {
				return candy.ErrConflict
			}
			if err = lockCandyActionCapacity(ctx, tx, c, c.AccountID, cfg.GroupID, p.Preview.Targets[0].UpstreamModel, true); err != nil {
				return err
			}
			m, err = guardCandyMembership(ctx, tx, m, id)
			end := now.Add(7 * 24 * time.Hour)
			if expires.Before(end) {
				end = expires
			}
			if p.Preview.EarliestDecision == nil || !p.Preview.EarliestDecision.Before(end) {
				return candy.ErrConflict
			}
			until = &end
		} else {
			var current bool
			err = tx.QueryRowContext(ctx, `SELECT account_generation=$3 AND group_generation=$4 FROM candy_monitor_targets WHERE policy_id=$1 AND account_id=$2`, id, m.AccountID, m.AccountGeneration, m.GroupGeneration).Scan(&current)
			if err != nil {
				return err
			}
			if !current {
				return pauseCandyPolicy(ctx, tx, id, "membership_changed")
			}
			m, err = releaseCandyMembership(ctx, tx, m, id)
		}
		if err != nil {
			return err
		}
		err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET account_generation=$3,group_generation=$4 WHERE policy_id=$1 AND account_id=$2`, id, m.AccountID, m.AccountGeneration, m.GroupGeneration))
		if err != nil {
			return err
		}
	}
	for i, aid := range cfg.AccountIDs {
		if op == "enable" {
			c := p.Checks[i]
			if _, err = monitorConfirmedMembership(ctx, tx, c, cfg.GroupID); err != nil {
				return err
			}
			err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET account_generation=$3,group_generation=$4,upstream_model=$5 WHERE policy_id=$1 AND account_id=$2 AND action_id IS NULL`, id, aid, c.AccountGeneration, c.GroupGeneration, p.Preview.Targets[i].UpstreamModel))
			if err != nil {
				return err
			}
		}
		err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET next_due=CASE WHEN $4 THEN next_due ELSE $3 END,evidence=NULL,decision='none',streak=0,
 reason='',last_attempt=NULL,last_valid=NULL WHERE policy_id=$1 AND account_id=$2 AND action_id IS NULL`, id, aid, schedule.First(now, aid), op == "disarm-removal"))
		if err != nil {
			return err
		}
	}
	// Starting the site can retire stale work and advance a policy revision.
	// Never apply an earlier enable preview to a replacement revision.
	err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_policies SET state='enabled',expires_at=$2,removal_until=$3,version=version+1,updated_at=clock_timestamp(),
 compliance_version=$4,grant_epoch=COALESCE((SELECT epoch FROM candy_monitor_authority g WHERE g.admin_id=candy_monitor_policies.admin_id),0)
 WHERE id=$1 AND ($5::text<>'enable' OR version=$6)`, id, expires, until, service.AdminComplianceVersion, op, p.Version))
	if err != nil {
		return err
	}
	return monitorRevision(ctx, tx, id)
}
