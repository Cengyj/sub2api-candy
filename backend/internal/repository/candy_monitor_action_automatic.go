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

// The report has already been committed. No error returned here may be
// retried as a new evaluation. The caller owns the settings lock and commit.
func applyCandyAutomaticAction(ctx context.Context, tx *sql.Tx, job service.CandyMonitorJob, site candy.MonitorSettings, check service.CandyMonitorCheck) error {
	if tx == nil || job.ID <= 0 || job.AdminID <= 0 || site.AsOf.IsZero() ||
		job.Origin != candy.EvidenceScheduled && job.Origin != candy.EvidenceRetest {
		return candy.ErrInvalid
	}
	if err := monitorAuthorize(ctx, tx, job.AdminID); err != nil {
		return err
	}
	if valid, err := monitorCurrentGrant(ctx, tx, job.PolicyID); err != nil {
		return err
	} else if !valid {
		return candy.ErrConflict
	}
	s, err := lockCandyActionScope(ctx, tx, job.AdminID, job.PolicyID, job.AccountID)
	if err != nil {
		return err
	}
	if !s.matchesJob(job) {
		return candy.ErrConflict
	}
	removing := job.Origin == candy.EvidenceScheduled
	// An ordinary observation, or a retest pending manual confirmation, has
	// no automatic disposition to consume and must keep its visible result.
	if removing && s.removalUntil == nil || !removing && s.action.AutoRestoreUntil == nil {
		return nil
	}
	var consumed bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM candy_monitor_events
        WHERE run_id=$1 AND kind IN ('protected','conflict','removed','restored'))`, job.ID).Scan(&consumed)
	if err != nil || consumed {
		return err
	}
	block := func(reason string) error { return s.block(ctx, tx, job.ID, reason) }
	if reason := s.automaticBlock(site, site.AsOf); reason != "" {
		return block(reason)
	}
	if !check.GuardReady {
		return block("guard_unavailable")
	}
	if check.AccountGeneration != s.accountGen || check.GroupGeneration != s.groupGen {
		return block("membership_changed")
	}
	if !candyActionPreflight(check, job.AccountID, job.GroupID, job.UpstreamModel, removing) {
		return block("capacity_unverified")
	}
	if err = s.verifyEvidence(ctx, tx); err != nil {
		if errors.Is(err, candy.ErrConflict) {
			return block("invalidated")
		}
		return err
	}

	// A NOWAIT conflict aborts the current statement. Isolate those reads so
	// a competing edit can be reported without retrying this decision later.
	if _, err = tx.ExecContext(ctx, "SAVEPOINT candy_action_check"); err != nil {
		return err
	}
	m, err := s.lockEligible(ctx, tx, check)
	if err != nil {
		if !errors.Is(err, candy.ErrConflict) {
			return err
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT candy_action_check"); err != nil {
			return err
		}
		return block("capacity_unverified")
	}
	if _, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT candy_action_check"); err != nil {
		return err
	}
	reason, err := s.automaticPoolBlock(ctx, tx, check.Capacity.AccountIDs)
	if err != nil {
		return err
	}
	if reason != "" {
		return block(reason)
	}
	// Capacity checks can take longer than a peer's attempt to retract a
	// Redis probe lease. Observe the independent hold before changing a binding.
	var noHold bool
	if err = tx.QueryRowContext(ctx, "SELECT "+candyProbesAvailable).Scan(&noHold); err != nil {
		return err
	}
	if !noHold {
		return block("capacity_unverified")
	}
	now, err := candyActionClock(ctx, tx)
	if err != nil {
		return err
	}
	if reason = s.automaticBlock(site, now); reason != "" {
		return block(reason)
	}
	if now.Sub(check.Capacity.CheckedAt) > 3*time.Second {
		return block("capacity_unverified")
	}
	if removing {
		return s.remove(ctx, tx, job.ID, m, now)
	}
	return s.closeAction(ctx, tx, job.AdminID, job.ID, m, now, true)
}

func (s *candyActionScope) automaticBlock(site candy.MonitorSettings, now time.Time) string {
	if !site.Enabled || !site.AllowRemoval || !s.enabled(now) {
		return "disabled"
	}
	if s.job.ActionID == 0 {
		if s.removalUntil == nil || !s.removalUntil.After(now) {
			return "expired"
		}
	} else {
		if !site.AllowAutoRestore {
			return "disabled"
		}
		if s.action.AutoRestoreUntil == nil || !s.action.AutoRestoreUntil.After(now) {
			return "expired"
		}
		if now.Before(s.action.RemovedAt.Add(12 * time.Hour)) {
			return "restore_cooldown"
		}
	}
	if !s.evidenceReady(now, true) {
		if !s.evidence.ActionUntil.IsZero() && !now.Before(s.evidence.ActionUntil) {
			return "expired"
		}
		return "invalidated"
	}
	return ""
}

// All dispositions for a source group serialize on its row. Count even an
// already restored/taken-over removal in the rolling limit. Another abnormal
// account within the same six-hour sampling interval is a fleet-level signal,
// not independent evidence against this account.
// A peer may be on a 1–20 question observation policy. Keep the two-error
// stop for mixed scores and also stop on a wholly wrong single-question run.
func (s *candyActionScope) automaticPoolBlock(ctx context.Context, tx *sql.Tx, ids []int64) (string, error) {
	var limited, anomaly bool
	err := tx.QueryRowContext(ctx, `SELECT
        EXISTS (SELECT 1 FROM candy_monitor_actions
            WHERE group_id=$1 AND removed_at>statement_timestamp()-INTERVAL '24 hours'),
        EXISTS (SELECT 1 FROM candy_monitor_runs WHERE account_id<>$2
            AND (group_id=$1 OR account_id=ANY($3)) AND origin IN ('scheduled','retest')
            AND finished_at>statement_timestamp()-INTERVAL '6 hours'
            AND (status IN ('failed','expired','cancelled') OR decision='suggest_removal'
                OR (result->>'incorrect')::int>=2
                OR (result->>'incorrect'='1' AND result->>'correct'='0')
                OR COALESCE(result->>'dispatch_uncertain','0')<>'0'
                OR COALESCE(result->>'failed','0')<>'0' OR COALESCE(result->>'ungradable','0')<>'0'))`,
		s.job.GroupID, s.job.AccountID, pq.Array(ids)).Scan(&limited, &anomaly)
	if err != nil {
		return "", err
	}
	if limited && s.job.ActionID == 0 {
		return "group_removal_limit", nil
	}
	if anomaly {
		return "batch_anomaly", nil
	}
	return "", nil
}

func (s *candyActionScope) block(ctx context.Context, tx *sql.Tx, runID int64, reason string) error {
	j := s.job
	event := "protected"
	if j.ActionID > 0 {
		// Only a confirmed persistent drift can close automatic authority.
		// A stale preflight alone should not prevent a later manual review.
		var current bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1
            FROM candy_monitor_membership_guards m
            JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=m.account_id
            JOIN candy_monitor_membership_versions gv ON gv.kind='group' AND gv.object_id=m.group_id
            WHERE m.account_id=$1 AND m.group_id=$2 AND m.owner_id=$3 AND phase='removed'
            AND av.generation=$4 AND gv.generation=$5 AND av.active_count=1 AND gv.active_count=1
            AND m.account_generation=av.generation AND m.group_generation=gv.generation)`,
			j.AccountID, j.GroupID, j.PolicyID, s.removedAccountGen, s.removedGroupGen).Scan(&current)
		if err != nil {
			return err
		}
		if !current {
			reason, event = "membership_changed", "conflict"
			err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET
                state='conflict',version=version+1,retest_until=NULL,auto_restore_until=NULL,
                reason=$2,decision='none',streak=0 WHERE id=$1 AND state='removed'`, j.ActionID, reason))
			if err != nil {
				return err
			}
			if err = s.advance(ctx, tx, time.Time{}, "paused", j.ActionID, s.accountGen, s.groupGen); err != nil {
				return err
			}
		} else if err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET reason=$2 WHERE id=$1`, j.ActionID, reason)); err != nil {
			return err
		}
	}
	err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET reason=$3
        WHERE policy_id=$1 AND account_id=$2 AND last_sequence=$4`, j.PolicyID, j.AccountID, reason, j.Sequence))
	if err != nil {
		return err
	}
	return monitorEvent(ctx, tx, j.AdminID, j.PolicyID, j.AccountID, j.ActionID, runID, event, reason)
}
