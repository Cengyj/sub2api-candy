package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Complete and recovery read the committed report instead of trusting a
// caller's copy. A failed confirmation cannot turn into a free or retried call.
func (r *candyMonitorRepository) Complete(ctx context.Context, j service.CandyMonitorJob, reason string) (bool, error) {
	if j.ID <= 0 || j.Token == "" {
		return false, candy.ErrInvalid
	}
	// A concurrent ordinary write can briefly own the account row. Leaving
	// a finished report unsettled would occupy scarce capacity until lease
	// recovery. Retry only this local bookkeeping after an acknowledged
	// rollback, never the model call, a failed commit or an unknown outcome.
	// Keep the worst-case backoff below 1.5s of the worker's existing 5s
	// accounting deadline. No lock or connection is held while sleeping.
	delays := [...]time.Duration{
		10 * time.Millisecond, 40 * time.Millisecond, 160 * time.Millisecond,
		400 * time.Millisecond, 800 * time.Millisecond,
	}
	for attempt := 0; ; attempt++ {
		decide, err := r.closeRun(ctx, j.ID, j.Token, reason, false)
		if !errors.Is(err, errCandyMembershipBusy) || attempt == len(delays) {
			return decide, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}

func (r *candyMonitorRepository) Recover(ctx context.Context) error {
	rows, err := r.db.QueryContext(ctx, `SELECT r.id FROM candy_monitor_runs r
 LEFT JOIN candy_evaluation_reports er ON er.id=r.report_id AND er.monitor_run_id=r.id
 WHERE r.lease_until<=clock_timestamp() AND (er.lease_until IS NULL OR er.lease_until<=clock_timestamp())
 ORDER BY r.lease_until LIMIT 16`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		_, err = r.closeRun(ctx, id, "", "lease_expired", true)
		if err != nil && !errors.Is(err, candy.ErrNotFound) && !errors.Is(err, candy.ErrConflict) {
			return err
		}
	}
	return nil
}

func (r *candyMonitorRepository) closeRun(ctx context.Context, id int64, token, reason string, recovery bool) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return false, err
	}
	j, err := loadCandyMonitorJob(ctx, tx, id, true)
	if err != nil {
		return false, err
	}
	var status, oldReason string
	var live bool
	err = tx.QueryRowContext(ctx, `SELECT status,reason,COALESCE(lease_until>clock_timestamp(),false) FROM candy_monitor_runs WHERE id=$1`, id).Scan(&status, &oldReason, &live)
	if err != nil {
		return false, err
	}
	if (status != "running" && status != "cancelling") || recovery == live || !recovery && token != j.Token {
		return false, candy.ErrConflict
	}
	if recovery {
		if err = expireCandyLeases(ctx, tx, "r.monitor_run_id=$1", id); err != nil {
			return false, err
		}
	} else {
		// No sender remains after the worker has joined its watch and returned.
		// End a partial report only if no unresolved in-flight round remains.
		_, err = tx.ExecContext(ctx, `UPDATE candy_evaluation_reports er SET status='cancelled',lease_until=NULL,
 updated_at=clock_timestamp() WHERE er.monitor_run_id=$1 AND er.status IN ('running','cancelling')
 AND NOT EXISTS(SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=er.id AND q.status='running')`, id)
		if err != nil {
			return false, err
		}
	}
	report, err := scanCandyReport(tx.QueryRowContext(ctx, `SELECT `+candyReportCols+`,
 (SELECT json_agg(q ORDER BY q.number) FROM candy_evaluation_rounds q WHERE q.report_id=r.id)
 FROM candy_evaluation_reports r WHERE id=$1 AND monitor_run_id=$2 AND account_id=$3 AND admin_id=$4 FOR UPDATE`, j.ReportID, id, j.AccountID, j.AdminID))
	if err != nil && (!recovery || !errors.Is(err, candy.ErrNotFound)) {
		return false, err
	}
	if report != nil && (report.Status == "running" || report.Status == "cancelling") {
		return false, candy.ErrConflict
	}
	if err = monitorAccountCalls(ctx, tx, id); err != nil {
		return false, err
	}

	terminal := "completed"
	switch {
	case status == "cancelling":
		terminal, reason = "cancelled", oldReason
		if reason == "" {
			reason = "cancelled"
		}
	case recovery:
		terminal = "expired"
	case report == nil || report.Status != "completed" || report.Stats.Failed != 0 || report.Stats.DispatchUncertain != 0 || reason != "":
		terminal = "failed"
		if reason == "" {
			reason = "incomplete"
		}
	default:
		why, e := monitorEligible(ctx, tx, j, site)
		if e != nil {
			if errors.Is(e, errCandyMembershipBusy) {
				if rollback := tx.Rollback(); rollback != nil {
					return false, rollback
				}
			}
			return false, e
		}
		if why != "" {
			terminal, reason = "failed", why
		}
	}
	if err = monitorTerminal(ctx, tx, j, site, terminal, reason, report); err != nil {
		return false, err
	}
	var decide bool
	if terminal == "completed" && j.Config.Continuous() && site.Enabled && j.Config.FailureAction != "none" {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM candy_monitor_targets t
          JOIN candy_monitor_policies p ON p.id=t.policy_id
          WHERE t.policy_id=$1 AND t.account_id=$2 AND p.version=$3 AND t.last_sequence=$4 AND t.sequence=$4
          AND p.state='enabled' AND NOT t.manual_override AND COALESCE(t.action_id,0)=$5
          AND ((t.action_id IS NULL AND t.decision='suggest_removal') OR
               (t.action_id IS NOT NULL AND t.decision='suggest_restore')))`, j.PolicyID, j.AccountID, j.Version, j.Sequence, j.ActionID).Scan(&decide)
		if err != nil {
			return false, err
		}
	} else if terminal == "completed" && !j.Config.Continuous() && j.Origin != "once" && site.AllowRemoval {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM candy_monitor_targets t
 JOIN candy_monitor_policies p ON p.id=t.policy_id LEFT JOIN candy_monitor_actions a ON t.action_id=a.id
 WHERE t.policy_id=$1 AND t.account_id=$2 AND p.version=$3 AND t.last_sequence=$4
 AND ((t.decision='suggest_removal' AND p.removal_until>$5) OR
 (t.decision='suggest_restore' AND a.auto_restore_until>$5)))`, j.PolicyID, j.AccountID, j.Version, j.Sequence, site.AsOf).Scan(&decide)
		if err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return decide, nil
}

func monitorAccountCalls(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE candy_monitor_reservations b SET state='confirmed'
 FROM candy_evaluation_reports r JOIN candy_evaluation_rounds q ON q.report_id=r.id
 WHERE b.run_id=$1 AND r.monitor_run_id=b.run_id AND q.number=b.number AND q.called`, id); err != nil {
		return err
	}
	// No stored round after an armed attempt is ambiguous. Preserve its charge.
	_, err := tx.ExecContext(ctx, `DELETE FROM candy_monitor_reservations b WHERE run_id=$1 AND (state='reserved' OR
 (state='uncertain' AND EXISTS(SELECT 1 FROM candy_evaluation_reports r JOIN candy_evaluation_rounds q ON q.report_id=r.id
 WHERE r.monitor_run_id=b.run_id AND q.number=b.number AND NOT q.called AND NOT q.dispatch_uncertain AND q.status<>'running')))`, id)
	return err
}

func monitorTerminal(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings, status, reason string, report *candy.Report) error {
	if j.Config.Continuous() {
		return continuousTerminal(ctx, tx, j, site, status, reason, report)
	}
	result := monitorResult(report)
	if result == nil {
		result = &candy.MonitorResult{At: site.AsOf, Model: j.Config.Model, UpstreamModel: j.UpstreamModel, Mode: j.Config.Mode, Effort: j.Config.Effort, Planned: j.Config.Rounds}
	}
	if status == "failed" && (reason == "failed" || reason == "incomplete") && report != nil &&
		len(report.Rounds) == 1 && report.Planned == 1 && report.Rounds[0].ErrorCode == "rate_limited" {
		reason = "rate_limited"
	}
	result.RunID, result.Status, result.Reason = j.ID, status, reason
	attachMonitorLimit(result, report)
	interval := time.Duration(j.Config.IntervalMinutes) * time.Minute
	expires := j.ScheduledFor.Add(interval)
	if j.Origin != "once" {
		result.ExpiresAt = &expires
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	e := candy.Evidence{Decision: candy.DecisionNone}
	if j.Origin != "once" && j.Sequence > 0 {
		var prev []byte
		var accountGen, groupGen int64
		err = tx.QueryRowContext(ctx, `SELECT t.evidence,t.account_generation,t.group_generation
 FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
 WHERE t.policy_id=$1 AND t.account_id=$2 AND p.version=$3 AND t.last_sequence<$4 AND t.sequence=$4 AND
 COALESCE(t.action_id,0)=$5 FOR UPDATE OF t`, j.PolicyID, j.AccountID, j.Version, j.Sequence, j.ActionID).Scan(&prev, &accountGen, &groupGen)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			var prior candy.Evidence
			if len(prev) > 0 && json.Unmarshal(prev, &prior) != nil {
				prior = candy.Evidence{}
			}
			action := ""
			if j.ActionID > 0 {
				action = strconv.FormatInt(j.ActionID, 10)
			}
			input := candy.EvidenceInput{PolicyID: j.PolicyID, AccountID: j.AccountID, GroupID: j.GroupID, RunID: j.ID,
				Revision: j.Version, Origin: j.Origin, Sequence: j.Sequence, ActionID: action, ConfigHash: monitorConfigHash(j, accountGen, groupGen),
				Model: j.Config.Model, UpstreamModel: j.UpstreamModel, Effort: j.Config.Effort, ScheduledFor: j.ScheduledFor,
				WindowEnd: j.WindowEnd, Interval: interval, FinishedAt: site.AsOf, Invalidated: status != "completed", Report: report}
			if j.Config.Rounds == 2 && j.Config.Mode == "random" {
				e = candy.EvaluateEvidence(prior, input, site.AsOf)
				if e.LastAttempt == nil || e.LastAttempt.RunID != j.ID {
					e = candy.Evidence{Decision: candy.DecisionNone, Reason: "invalidated"}
				}
			} else {
				e.Reason = "observation_only"
			}
			if reason == "" {
				reason = e.Reason
			}
			valid := status == "completed" && result.Scored == j.Config.Rounds && result.Calls == j.Config.Rounds && result.DispatchUncertain == 0
			if j.Config.Rounds == 2 && j.Config.Mode == "random" {
				valid = valid && e.LastValid != nil && e.LastValid.RunID == j.ID
			}
			proof, err := json.Marshal(e)
			if err != nil {
				return err
			}
			err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET evidence=$3,last_sequence=$4,last_attempt=$5,
 last_valid=CASE WHEN $6 THEN $5::jsonb ELSE last_valid END,decision=$7,streak=$8,reason=$9
 WHERE policy_id=$1 AND account_id=$2`, j.PolicyID, j.AccountID, proof, j.Sequence, b, valid, e.Decision, e.Streak, reason))
			if err != nil {
				return err
			}
			if j.ActionID != 0 {
				_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET decision=$2,streak=$3,version=version+1 WHERE id=$1 AND state='removed' AND policy_id=$4 AND account_id=$5`, j.ActionID, e.Decision, e.Streak, j.PolicyID, j.AccountID)
				if err != nil {
					return err
				}
			}
		}
	}
	if err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_runs SET status=$2,reason=$3,result=$4,decision=$5,streak=$6,finished_at=$7,token=NULL,lease_until=NULL
 WHERE id=$1 AND status IN ('pending','running','cancelling')`, j.ID, status, reason, b, e.Decision, e.Streak, site.AsOf)); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, j.AdminID, j.PolicyID, j.AccountID, j.ActionID, j.ID, status, reason)
}

func (r *candyMonitorRepository) Decide(ctx context.Context, j service.CandyMonitorJob, c service.CandyMonitorCheck) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return err
	}
	if j.Config.Continuous() {
		err = continuousDecision(ctx, tx, j, site, c)
	} else {
		err = applyCandyAutomaticAction(ctx, tx, j, site, c)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
