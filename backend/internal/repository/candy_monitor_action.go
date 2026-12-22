package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// The outer command transaction has locked settings, verified the acting
// administrator, consumed the preview and reserved the idempotency key.
func applyCandyActionCommand(ctx context.Context, tx *sql.Tx, adminID int64, cmd candy.MonitorCommand, site candy.MonitorSettings, check service.CandyMonitorCheck) error {
	if tx == nil || adminID <= 0 || cmd.ID <= 0 || cmd.Version <= 0 || site.AsOf.IsZero() {
		return candy.ErrInvalid
	}
	var owner, policy, account, version int64
	var control string
	err := tx.QueryRowContext(ctx, `SELECT admin_id,policy_id,account_id,version,control_kind FROM candy_monitor_actions a
        WHERE id=$1 AND (admin_id=$2 OR ($3 AND state IN ('removed','conflict')
            AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id=a.admin_id AND u.deleted_at IS NULL
                AND u.role='admin' AND u.status='active')))`, cmd.ID, adminID, cmd.Op == "take-over").Scan(&owner, &policy, &account, &version, &control)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	if version != cmd.Version {
		return candy.ErrConflict
	}
	if owner != adminID {
		// A reactivated owner wins a race with an orphan takeover. This
		// permission never covers private history, restoration or retesting.
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT deleted_at IS NULL AND role='admin' AND status='active'
            FROM users WHERE id=$1 FOR SHARE`, owner).Scan(&active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if active {
			return candy.ErrNotFound
		}
	}
	if control != "" {
		if cmd.Op != "take-over" || cmd.PreviewID == "" || check.AccountID != account {
			return candy.ErrConflict
		}
		// A takeover cannot mutate the account. Permit it even if the source
		// group or account has disappeared since the action was recorded.
		var valid bool
		if err = tx.QueryRowContext(ctx, `SELECT version=$2 AND state IN ('removed','conflict')
          FROM candy_monitor_actions WHERE id=$1 FOR UPDATE`, cmd.ID, cmd.Version).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return candy.ErrConflict
		}
		if err = takeOverContinuousControl(ctx, tx, cmd.ID, "manual_override"); err != nil {
			return err
		}
		if owner != adminID {
			return monitorEvent(ctx, tx, adminID, policy, account, cmd.ID, 0, "taken_over", "manual_override")
		}
		return nil
	}
	if cmd.Op == "retry-sync" {
		if err = RetryCandyMonitorGuardSyncTx(ctx, tx, cmd.ID); err != nil {
			return err
		}
		err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET version=version+1
            WHERE id=$1 AND version=$2 AND admin_id=$3`, cmd.ID, cmd.Version, adminID))
		if err != nil {
			return err
		}
		return monitorEvent(ctx, tx, adminID, policy, account, cmd.ID, 0, "retry", "")
	}
	s, err := lockCandyActionScope(ctx, tx, owner, policy, account)
	if err != nil {
		return err
	}
	a, j := s.action, s.job
	if a.ID != cmd.ID || a.Version != cmd.Version || (a.State != "removed" && a.State != "conflict") {
		return candy.ErrConflict
	}
	switch cmd.Op {
	case "take-over":
		if cmd.PreviewID == "" {
			return candy.ErrConflict
		}
		m, err := lockCandyMembership(ctx, tx, account, j.GroupID)
		if err != nil {
			return err
		}
		if check.AccountID != account || check.AccountGeneration != m.AccountGeneration || check.GroupGeneration != m.GroupGeneration {
			return candy.ErrConflict
		}
		return s.closeAction(ctx, tx, adminID, 0, m, site.AsOf, false)
	case "revoke-retest", "revoke-restore":
		return s.changeAuthorization(ctx, tx, cmd.Op, site.AsOf)
	case "authorize-retest", "authorize-restore", "restore":
		if valid, err := monitorCurrentGrant(ctx, tx, policy); err != nil {
			return err
		} else if !valid {
			return candy.ErrConflict
		}
		if !s.validPolicy() || !s.matchesRemoval() || cmd.PreviewID == "" {
			return candy.ErrConflict
		}
		if cmd.Op != "restore" && (!site.Enabled || !s.enabled(site.AsOf)) {
			return candy.ErrConflict
		}
		if cmd.Op == "authorize-restore" && (!site.AllowAutoRestore || !site.AllowRemoval) {
			return candy.ErrConflict
		}
	default:
		return candy.ErrInvalid
	}
	if cmd.Op == "restore" {
		if !s.evidenceReady(site.AsOf, false) {
			return candy.ErrConflict
		}
		if err = s.verifyEvidence(ctx, tx); err != nil {
			return err
		}
	}
	m, err := s.lockEligible(ctx, tx, check)
	if err != nil {
		return err
	}
	now, err := candyActionClock(ctx, tx)
	if err != nil {
		return err
	}
	if cmd.Op != "restore" {
		return s.changeAuthorization(ctx, tx, cmd.Op, now)
	}
	if !s.evidenceReady(now, false) {
		return candy.ErrConflict
	}
	return s.closeAction(ctx, tx, adminID, s.evidence.LastValid.RunID, m, now, true)
}

func candyActionClock(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), err
}

func (s *candyActionScope) lockEligible(ctx context.Context, tx *sql.Tx, check service.CandyMonitorCheck) (candyMembership, error) {
	j := s.job
	if check.AccountGeneration != s.accountGen || check.GroupGeneration != s.groupGen {
		return candyMembership{}, candy.ErrConflict
	}
	if err := lockCandyActionCapacity(ctx, tx, check, j.AccountID, j.GroupID, j.UpstreamModel, j.ActionID == 0); err != nil {
		return candyMembership{}, err
	}
	m, err := lockCandyMembership(ctx, tx, j.AccountID, j.GroupID)
	if err != nil {
		return candyMembership{}, err
	}
	if !s.matchesMembership(m) {
		return candyMembership{}, candy.ErrConflict
	}
	var held bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM candy_monitor_membership_guards
        WHERE account_id=$1 AND group_id=$2 AND owner_id=$3 AND account_generation=$4 AND group_generation=$5
        AND permit_xid IS NULL AND phase=CASE WHEN $6 THEN 'armed' ELSE 'removed' END FOR UPDATE)`,
		j.AccountID, j.GroupID, j.PolicyID, s.accountGen, s.groupGen, m.Bound).Scan(&held)
	if err != nil {
		return candyMembership{}, err
	}
	if !held {
		return candyMembership{}, candy.ErrConflict
	}
	return m, nil
}

// Retest and automatic restoration have separate finite grants. No grant
// extends the policy or borrows the streak of a previous revision.
func (s *candyActionScope) changeAuthorization(ctx context.Context, tx *sql.Tx, op string, now time.Time) error {
	a, j := s.action, s.job
	retest, auto := a.RetestUntil, a.AutoRestoreUntil
	var event string
	switch op {
	case "authorize-retest", "authorize-restore":
		if !s.enabled(now) {
			return candy.ErrConflict
		}
		until := now.Add(7 * 24 * time.Hour)
		if s.expires.Before(until) {
			until = *s.expires
		}
		next := s.nextPeriod(now)
		if op == "authorize-retest" {
			if retest != nil && retest.After(now) {
				return candy.ErrConflict
			}
			retest, auto, event = &until, nil, "retest_authorized"
		} else {
			if retest == nil || !retest.After(now) || auto != nil && auto.After(now) {
				return candy.ErrConflict
			}
			if retest.Before(until) {
				until = *retest
			}
			auto, event = &until, "restore_authorized"
		}
		if next == nil || !next.Before(until) {
			return candy.ErrConflict
		}
	case "revoke-retest":
		if retest == nil {
			return candy.ErrConflict
		}
		retest, auto, event = nil, nil, "retest_revoked"
	case "revoke-restore":
		if auto == nil {
			return candy.ErrConflict
		}
		auto, event = nil, "restore_revoked"
	default:
		return candy.ErrInvalid
	}
	err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET version=version+1,
        retest_until=$3,auto_restore_until=$4,decision='none',streak=0,reason=''
        WHERE id=$1 AND version=$2`, a.ID, a.Version, retest, auto))
	if err != nil {
		return err
	}
	if err = s.advance(ctx, tx, now, s.policyState, j.ActionID, s.accountGen, s.groupGen); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, j.AdminID, j.PolicyID, j.AccountID, j.ActionID, 0, event, "")
}

// Keep the policy's original cadence across the detached interval. Never
// generate an immediate compensating call for missed or unauthorized periods.
func (s *candyActionScope) nextPeriod(now time.Time) *time.Time {
	if s.nextDue == nil {
		return nil
	}
	next := s.nextDue.UTC()
	if !next.After(now) {
		const step = 6 * time.Hour
		next = next.Add((now.Sub(next)/step + 1) * step)
	}
	return &next
}

func (s *candyActionScope) advance(ctx context.Context, tx *sql.Tx, now time.Time, state string, actionID, accountGen, groupGen int64) error {
	j := s.job
	if err := cancelCandyWork(ctx, tx, j.PolicyID, "invalidated"); err != nil {
		return err
	}
	var next *time.Time
	if state == "enabled" {
		next = s.nextPeriod(now)
	}
	err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_policies SET version=version+1,
        removal_until=NULL,state=$3,updated_at=clock_timestamp() WHERE id=$1 AND version=$2`, j.PolicyID, j.Version, state))
	if err != nil {
		return err
	}
	if err = monitorRevision(ctx, tx, j.PolicyID); err != nil {
		return err
	}
	return candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets
        SET evidence=NULL,decision='none',streak=0,reason='',action_id=NULLIF($3::bigint,0),
            account_generation=$4,group_generation=$5,next_due=$6
        WHERE policy_id=$1 AND account_id=$2 AND COALESCE(action_id,0)=$7`,
		j.PolicyID, j.AccountID, actionID, accountGen, groupGen, next, j.ActionID))
}

func (s *candyActionScope) remove(ctx context.Context, tx *sql.Tx, runID int64, m candyMembership, now time.Time) error {
	j := s.job
	removed, err := changeCandyMembership(ctx, tx, m, j.PolicyID, false)
	if err != nil {
		return err
	}
	var actionID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_actions
        (policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,
        original_priority,original_created_at,evidence_run_ids,retained_group_ids)
        VALUES($1,$2,$3,$4,$5,$6,$7,'removed',$8,$9,$10,$11) RETURNING id`,
		j.PolicyID, j.Config.Name, j.AdminID, j.AccountID, j.GroupID, removed.AccountGeneration,
		removed.GroupGeneration, removed.Priority, removed.CreatedAt, pq.Array(s.runIDs()), pq.Array(removed.GroupIDs)).Scan(&actionID)
	if err != nil {
		return err
	}
	if err = s.advance(ctx, tx, now, "enabled", actionID, removed.AccountGeneration, removed.GroupGeneration); err != nil {
		return err
	}
	if err = EnqueueCandyMonitorGuardSync(ctx, tx, actionID); err != nil {
		return err
	}
	return s.record(ctx, tx, j.AdminID, actionID, runID, "removed", m, removed)
}

func (s *candyActionScope) closeAction(ctx context.Context, tx *sql.Tx, actor, runID int64, m candyMembership, now time.Time, restore bool) error {
	a, j := s.action, s.job
	before := m
	state, policy := "taken_over", "paused"
	var err error
	if restore {
		m.Priority, m.CreatedAt = a.OriginalPriority, a.OriginalCreatedAt
		m, err = changeCandyMembership(ctx, tx, m, j.PolicyID, true)
		if err != nil {
			return err
		}
		state = "restored"
		if s.enabled(now) {
			policy = "enabled"
		}
	}
	after, err := releaseCandyMembership(ctx, tx, m, j.PolicyID)
	if err != nil {
		return err
	}
	err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET state=$3,version=version+1,
        restored_at=CASE WHEN $3='restored' THEN clock_timestamp() END,
        retest_until=NULL,auto_restore_until=NULL,decision='none',streak=0,reason=''
        WHERE id=$1 AND version=$2 AND state IN ('removed','conflict')`, a.ID, a.Version, state))
	if err != nil {
		return err
	}
	if err = s.advance(ctx, tx, now, policy, 0, after.AccountGeneration, after.GroupGeneration); err != nil {
		return err
	}
	if err = EnqueueCandyMonitorGuardSync(ctx, tx, a.ID); err != nil {
		return err
	}
	return s.record(ctx, tx, actor, a.ID, runID, state, before, after)
}

func (s *candyActionScope) runIDs() []int64 {
	ids := make([]int64, 0, len(s.evidence.Chain))
	for _, c := range s.evidence.Chain {
		ids = append(ids, c.RunID)
	}
	return ids
}

// The independent audit stores identifiers and versions only. Keep the
// restoration proof separate from the original removal proof.
func (s *candyActionScope) record(ctx context.Context, tx *sql.Tx, actor, actionID, runID int64, event string, before, after candyMembership) error {
	var runs []int64
	if runID > 0 {
		runs = s.runIDs()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_events
        (admin_id,policy_id,account_id,action_id,run_id,kind,reason,detail)
        VALUES ($1,$2,$3,$4,NULLIF($5::bigint,0),$6,CASE WHEN $5>0 THEN 'threshold_met' ELSE '' END,
        jsonb_build_object('group_id',$7::bigint,'revision',$8::bigint,'next_revision',$8::bigint+1,
            'account_before',$9::bigint,'account_after',$10::bigint,'group_before',$11::bigint,
            'group_after',$12::bigint,'evidence_run_ids',$13::bigint[]))`,
		actor, s.job.PolicyID, s.job.AccountID, actionID, runID, event, s.job.GroupID, s.job.Version,
		before.AccountGeneration, after.AccountGeneration, before.GroupGeneration, after.GroupGeneration, pq.Array(runs))
	return err
}
