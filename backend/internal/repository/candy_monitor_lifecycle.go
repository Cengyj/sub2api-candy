package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// The caller has locked the singleton and checked the acting administrator.
// An emergency stop is intentionally independent of a stale browser version.
// Re-enabling the site does not reinstate any previous delegated authority.
func updateMonitorSettings(ctx context.Context, tx *sql.Tx, adminID int64, cmd candy.MonitorCommand, site candy.MonitorSettings) error {
	next, reason := cmd.Settings, "config_changed"
	switch cmd.Op {
	case "emergency-stop":
		next, reason = site, "emergency_stop"
		next.Enabled, next.AllowRemoval, next.AllowAutoRestore = false, false, false
	case "update-settings":
		if cmd.Version != site.Version {
			return candy.ErrConflict
		}
		if next.DailyBudget < 1 || next.DailyBudget > 10000 || next.AccountBudget < 1 || next.AccountBudget > 100 ||
			next.Concurrency < 1 || next.Concurrency > 8 || next.AllowRemoval && !next.Enabled || next.AllowAutoRestore && !next.AllowRemoval {
			return candy.ErrInvalid
		}
		if next.Enabled == site.Enabled && next.AllowRemoval == site.AllowRemoval && next.AllowAutoRestore == site.AllowAutoRestore &&
			next.DailyBudget == site.DailyBudget && next.AccountBudget == site.AccountBudget && next.Concurrency == site.Concurrency {
			return monitorEvent(ctx, tx, adminID, 0, 0, 0, 0, cmd.Op, "unchanged")
		}
		if !next.Enabled {
			reason = "disabled"
		}
	default:
		return candy.ErrInvalid
	}
	if err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_settings
		SET version=version+1,enabled=$1,allow_removal=$2,allow_auto_restore=$3,
		    daily_budget=$4,account_budget=$5,concurrency=$6
		WHERE singleton AND version=$7`, next.Enabled, next.AllowRemoval, next.AllowAutoRestore, next.DailyBudget, next.AccountBudget, next.Concurrency, site.Version)); err != nil {
		return err
	}

	// With the site still enabled, legacy limits and permission switches
	// apply only to finite policies. A continuous policy owns its explicit
	// failure action and observes the new shared concurrency at next claim.
	// At either site transition, also revoke orphaned grants and work.
	var ids []int64
	err := tx.QueryRowContext(ctx, `SELECT ARRAY(
		SELECT p.id FROM candy_monitor_policies p
		WHERE (NOT $1::boolean OR NOT (p.config ? 'interval_seconds'))
		  AND (p.state='enabled' OR p.removal_until IS NOT NULL
		   OR EXISTS (SELECT 1 FROM candy_monitor_membership_guards g WHERE g.owner_id=p.id AND g.phase='armed')
		   OR EXISTS (SELECT 1 FROM candy_monitor_actions a WHERE a.policy_id=p.id AND a.state IN ('removed','conflict')
		              AND (a.retest_until IS NOT NULL OR a.auto_restore_until IS NOT NULL))
		   OR EXISTS (SELECT 1 FROM candy_monitor_runs r WHERE r.policy_id=p.id AND r.status IN ('pending','running')))
		ORDER BY p.id FOR UPDATE OF p)`, site.Enabled && next.Enabled).Scan(pq.Array(&ids))
	if err != nil {
		return err
	}
	if err = pauseCandyPolicies(ctx, tx, ids, adminID, reason); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, adminID, 0, 0, 0, 0, cmd.Op, reason)
}

// All callers lock settings first. Scope by policy even if the public run ID
// has already been validated. A sender retains both its token and account
// lease until it finishes, or the independent lease reaper closes it.
func stopCandyRuns(ctx context.Context, tx *sql.Tx, policyIDs []int64, runID int64, reason string) ([]int64, error) {
	var ids []int64
	err := tx.QueryRowContext(ctx, `
		WITH locked AS MATERIALIZED (
			SELECT r.id,v.config,t.upstream_model,clock_timestamp() AS stopped_at
			FROM candy_monitor_runs r
			LEFT JOIN candy_monitor_revisions v ON v.policy_id=r.policy_id AND v.version=r.version
			LEFT JOIN candy_monitor_targets t ON t.policy_id=r.policy_id AND t.account_id=r.account_id
			WHERE r.policy_id=ANY($1::bigint[]) AND ($2::bigint=0 OR r.id=$2)
			  AND r.status IN ('running','pending')
			ORDER BY r.id FOR UPDATE OF r
		), changed AS (
			UPDATE candy_monitor_runs r SET
				status=CASE r.status WHEN 'pending' THEN 'cancelled' ELSE 'cancelling' END,
				reason=$3::text, decision='none', streak=0,
				finished_at=CASE WHEN r.status='pending' THEN l.stopped_at END,
				result=CASE WHEN r.status='pending' THEN jsonb_build_object(
					'status','cancelled','reason',$3::text,'at',l.stopped_at,'run_id',r.id,
					'model',l.config->>'model','upstream_model',l.upstream_model,'effort',l.config->>'effort',
					'mode',l.config->>'mode','planned',l.config->'rounds')
					ELSE r.result END
			FROM locked l WHERE r.id=l.id RETURNING r.id
		) SELECT ARRAY(SELECT id FROM changed)`, pq.Array(policyIDs), runID, reason).Scan(pq.Array(&ids))
	return ids, err
}

func stopCandyReports(ctx context.Context, tx *sql.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	// ArmDispatch atomically transfers a reservation to uncertain BEFORE
	// network I/O. After revocation only still-reserved rows can be released.
	// Never infer non-dispatch from missing receipts or unfinished rounds.
	if _, err := tx.ExecContext(ctx, `DELETE FROM candy_monitor_reservations
		WHERE run_id=ANY($1::bigint[]) AND state='reserved'`, pq.Array(ids)); err != nil {
		return err
	}

	// Claim/Finish lock the report before touching rounds. Acquire that same
	// lock in a separate statement: a Claim committed while we were waiting
	// must be visible to the subsequent round check under READ COMMITTED.
	const matched = ` FROM candy_monitor_runs r WHERE r.id=ANY($1::bigint[]) AND e.id=r.report_id
		AND e.monitor_run_id=r.id AND e.account_id=r.account_id AND e.admin_id=r.admin_id AND e.status='running'`
	if _, err := tx.ExecContext(ctx, `SELECT e.id FROM candy_evaluation_reports e
		JOIN candy_monitor_runs r ON e.id=r.report_id AND e.monitor_run_id=r.id
		WHERE r.id=ANY($1::bigint[]) AND e.account_id=r.account_id AND e.admin_id=r.admin_id
		  AND e.status='running' ORDER BY e.id FOR UPDATE OF e`, pq.Array(ids)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE candy_evaluation_reports e SET
		status=CASE WHEN EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=e.id AND q.status='running')
			THEN 'cancelling' ELSE 'cancelled' END,
		lease_until=CASE WHEN EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=e.id AND q.status='running')
			THEN e.lease_until END, updated_at=clock_timestamp()`+matched, pq.Array(ids))
	return err
}

// cancelCandyWork is also used by policy edits. Its caller owns the policy
// version transition, target reset and audit entry.
func cancelCandyWork(ctx context.Context, tx *sql.Tx, policyID int64, reason string) error {
	if policyID <= 0 {
		return candy.ErrInvalid
	}
	ids, err := stopCandyRuns(ctx, tx, []int64{policyID}, 0, reason)
	if err != nil {
		return err
	}
	return stopCandyReports(ctx, tx, ids)
}

func cancelCandyRun(ctx context.Context, tx *sql.Tx, adminID, runID int64) error {
	if runID <= 0 || adminID <= 0 {
		return candy.ErrNotFound
	}
	var policy, account, action int64
	var periodic bool
	err := tx.QueryRowContext(ctx, `SELECT p.id,r.account_id,COALESCE(r.action_id,0),
		r.origin<>'once' AND p.version=r.version FROM candy_monitor_runs r
		JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.admin_id=r.admin_id
		WHERE r.id=$1 AND r.admin_id=$2 FOR UPDATE OF p`, runID, adminID).Scan(&policy, &account, &action, &periodic)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	if periodic {
		if _, err = tx.ExecContext(ctx, `SELECT 1 FROM candy_monitor_targets
			WHERE policy_id=$1 AND account_id=$2 FOR UPDATE`, policy, account); err != nil {
			return err
		}
	}
	ids, err := stopCandyRuns(ctx, tx, []int64{policy}, runID, "cancelled")
	if err != nil || len(ids) == 0 {
		return err
	} // cancelling and terminal replays are harmless
	if periodic {
		// Pending jobs have no finalizer. A running job will replace its
		// attempt with the sender's terminal observation, including real cost.
		res, err := tx.ExecContext(ctx, `UPDATE candy_monitor_targets t
			SET evidence=NULL,decision='none',streak=0,reason='cancelled',
			    last_attempt=CASE WHEN r.status='cancelled' THEN r.result ELSE t.last_attempt END,
			    last_sequence=CASE WHEN r.status='cancelled' THEN r.sequence ELSE t.last_sequence END
			FROM candy_monitor_runs r WHERE r.id=$1 AND r.policy_id=t.policy_id AND r.account_id=t.account_id
			  AND r.action_id IS NOT DISTINCT FROM t.action_id AND t.last_sequence<=r.sequence`, runID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if action > 0 && n == 1 {
			if _, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET decision='none',streak=0,version=version+1
				WHERE id=$1 AND policy_id=$2 AND account_id=$3 AND state='removed'`, action, policy, account); err != nil {
				return err
			}
		}
	}
	if err = stopCandyReports(ctx, tx, ids); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, adminID, policy, account, action, runID, "cancel", "cancelled")
}

func pauseCandyPolicy(ctx context.Context, tx *sql.Tx, policyID int64, reason string) error {
	var admin int64
	err := tx.QueryRowContext(ctx, `SELECT admin_id FROM candy_monitor_policies WHERE id=$1 FOR UPDATE`, policyID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	return pauseCandyPolicies(ctx, tx, []int64{policyID}, admin, reason)
}

// Input policies are already locked. Use the same lock sequence for a
// manual pause, expiry and a site-wide emergency stop. No operation here
// writes account_groups or abandons ownership of a removed membership.
func pauseCandyPolicies(ctx context.Context, tx *sql.Tx, ids []int64, actor int64, reason string) error {
	if len(ids) == 0 {
		return nil
	}
	state := "paused"
	if reason == "expired" {
		state = "expired"
	}
	policies := pq.Array(ids)
	if _, err := tx.ExecContext(ctx, `UPDATE candy_monitor_policies SET
		version=version+1, state=$2,expires_at=CASE WHEN $2::text='expired' THEN expires_at END,
		removal_until=NULL,updated_at=clock_timestamp() WHERE id=ANY($1::bigint[])`, policies, state); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET
		next_due=NULL,rate_limit_until=NULL,evidence=NULL,decision='none',streak=0,reason=$2,last_valid=NULL
		WHERE policy_id=ANY($1::bigint[])`, policies, reason); err != nil {
		return err
	}
	runs, err := stopCandyRuns(ctx, tx, ids, 0, reason)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET
		retest_until=NULL,auto_restore_until=NULL,decision='none',streak=0,version=version+1
		WHERE policy_id=ANY($1::bigint[]) AND state IN ('removed','conflict')`, policies); err != nil {
		return err
	}
	// Releasing only an unconsumed permission advances both generations via
	// the membership trigger. An already removed row stays protected through
	// expiry, a stop and future policy revisions.
	if _, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_membership_guards
		WHERE owner_id=ANY($1::bigint[]) AND phase='armed' AND permit_xid IS NULL`, policies); err != nil {
		return candyMembershipError(err)
	}
	if err = stopCandyReports(ctx, tx, runs); err != nil {
		return err
	}
	if len(ids) == 1 {
		if err = monitorRevision(ctx, tx, ids[0]); err != nil {
			return err
		}
		return monitorEvent(ctx, tx, actor, ids[0], 0, 0, 0, "pause", reason)
	}
	// Avoid two round trips per policy when stopping a whole deployment.
	_, err = tx.ExecContext(ctx, `WITH revisions AS (
		INSERT INTO candy_monitor_revisions(policy_id,version,config,run_mode)
		SELECT id,version,config,run_mode FROM candy_monitor_policies WHERE id=ANY($1::bigint[])
		RETURNING policy_id
	) INSERT INTO candy_monitor_events(admin_id,policy_id,kind,reason)
		SELECT $2,policy_id,'pause',$3 FROM revisions`, policies, actor, reason)
	return err
}
