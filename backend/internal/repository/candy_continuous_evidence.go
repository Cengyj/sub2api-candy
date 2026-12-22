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

// Private, bounded projection. Keep answers, prompts and transport details
// solely in their original reports. The control path replays those reports.
type continuousChain struct {
	candy.ContinuousEvidence
	Tables     []string `json:"tables"`
	ConfigHash string   `json:"config_hash"`
}

func continuousThreshold(j service.CandyMonitorJob) (int, string) {
	if j.ActionID > 0 {
		if n := j.Config.RecoveryThreshold(); n > 0 {
			return n, candy.DecisionSuggestRestore
		}
		return 0, candy.DecisionNone
	}
	if j.Config.FailureAction == "none" {
		return j.Config.FailureThreshold, candy.DecisionNone
	}
	return j.Config.FailureThreshold, candy.DecisionSuggestRemoval
}

func validContinuousSample(j service.CandyMonitorJob) bool {
	return j.ValidContinuous() && j.UpstreamModel != ""
}

// Only a verified in-flight call may absorb ticks while it still owns its
// sequence. Preserve the original phase and take the first tick strictly
// after completion, even when the result arrives exactly on a tick. Never
// use the scheduler's current time here: offline periods must break a streak.
func continuousNextAfter(scheduled, finished time.Time, interval time.Duration) time.Time {
	elapsed := finished.Sub(scheduled)
	if scheduled.IsZero() || interval <= 0 || interval > candy.ContinuousMaxInterval*time.Second ||
		elapsed < 0 || elapsed >= interval+candy.ScheduleRoundDuration {
		return time.Time{}
	}
	return scheduled.Add((elapsed/interval + 1) * interval)
}

// The single-question grade must be both attributable and independently
// reproducible. A missing echo, a refusal or a transport error is not a loss.
func continuousTable(j service.CandyMonitorJob, r *candy.Report, finished time.Time) (string, string) {
	interval := time.Duration(j.Config.IntervalSeconds) * time.Second
	switch {
	case !validContinuousSample(j):
		return "", "invalid_scope"
	case r == nil || j.ReportID == "" || r.ID != j.ReportID || r.AccountID != j.AccountID || r.AdminID != j.AdminID:
		return "", "report_mismatch"
	case r.Model != j.Config.Model || r.UpstreamModel != j.UpstreamModel || r.Effort != j.Config.Effort || r.Mode != j.Config.Mode:
		return "", "config_mismatch"
	case r.Status != "completed" || r.Planned != 1 || len(r.Rounds) != 1:
		return "", "incomplete"
	case r.CreatedAt.Before(j.ScheduledFor) || !r.CreatedAt.Before(j.ScheduledFor.Add(interval)) ||
		continuousNextAfter(j.ScheduledFor, finished, interval).IsZero() ||
		r.UpdatedAt.Before(r.CreatedAt) ||
		finished.Before(r.UpdatedAt) || !finished.Before(j.WindowEnd):
		return "", "outside_window"
	}
	q := r.Rounds[0]
	switch {
	case q.DispatchUncertain || !q.Called:
		return "", "dispatch_uncertain"
	case q.Number != 1 || q.Kind != r.Mode || q.Version != candy.Version || q.ErrorCode != "":
		return "", "invalid_rounds"
	case q.Status != "correct" && q.Status != "incorrect":
		return "", "ungradable"
	case q.Model == "":
		return "", "unverified_model"
	case q.Effort != r.Effort:
		return "", "unverified_effort"
	}
	if digest := candy.VerifiedContinuousTable(q, r.UpstreamModel, j.Config.Effort); digest != "" {
		if q.Kind == "fixed" {
			// Fixed questions intentionally repeat. Bind the verified table to
			// its unique report so replay still rejects reused observations.
			return monitorDigest("fixed-v1", digest, r.ID), ""
		}
		return digest, ""
	}
	return "", "invalid_result"
}

func (e continuousChain) matches(j service.CandyMonitorJob, accountGen, groupGen int64) bool {
	threshold, decision := continuousThreshold(j)
	if e.Streak < 1 || e.Streak > threshold || len(e.RunIDs) != e.Streak || len(e.Tables) != e.Streak ||
		e.LastSequence < int64(e.Streak) || e.ObservedModel == "" || e.ScheduledFor.IsZero() || e.ExpiresAt.IsZero() ||
		e.PolicyID != j.PolicyID || e.Version != j.Version || e.AccountID != j.AccountID || e.GroupID != j.GroupID ||
		e.AccountGeneration != accountGen || e.GroupGeneration != groupGen || e.ActionID != j.ActionID ||
		e.UpstreamModel != j.UpstreamModel || e.ConfigHash != monitorConfigHash(j, accountGen, groupGen) {
		return false
	}
	if e.Streak < threshold {
		decision = candy.DecisionNone
	}
	for i, id := range e.RunIDs {
		if id <= 0 || (i > 0 && id <= e.RunIDs[i-1]) || len(e.Tables[i]) != 64 || slices.Contains(e.Tables[:i], e.Tables[i]) {
			return false
		}
	}
	return e.Decision == decision
}

// An anchor is a scheduled time, not a completion time. Successive requests
// can take different amounts of time even when no interval was missed.
func advanceContinuous(prev continuousChain, j service.CandyMonitorJob, accountGen, groupGen int64,
	finished time.Time, r *candy.Report) (continuousChain, bool, string) {
	interval := time.Duration(j.Config.IntervalSeconds) * time.Second
	e := continuousChain{ContinuousEvidence: candy.ContinuousEvidence{
		PolicyID: j.PolicyID, Version: j.Version, AccountID: j.AccountID, GroupID: j.GroupID, ActionID: j.ActionID,
		AccountGeneration: accountGen, GroupGeneration: groupGen, LastSequence: j.Sequence,
		ScheduledFor: j.ScheduledFor.UTC(), ExpiresAt: finished.Add(interval).UTC(),
		UpstreamModel: j.UpstreamModel, Decision: candy.DecisionNone,
	}}
	table, reason := continuousTable(j, r, finished)
	if reason != "" {
		return e, false, reason
	}
	q := r.Rounds[0]
	if (q.Status == "correct") != (j.ActionID > 0) {
		if prev.Streak > 0 {
			return e, true, "score_reset"
		}
		return e, true, ""
	}
	threshold, decision := continuousThreshold(j)
	if threshold == 0 {
		// Manual recovery still records a verified retest. Do not build a
		// recovery chain that could survive a subsequent change of intent.
		return e, true, ""
	}
	e.ObservedModel, e.ConfigHash = q.Model, monitorConfigHash(j, accountGen, groupGen)
	prevFinished := prev.ExpiresAt.Add(-interval)
	if prev.LastSequence == j.Sequence-1 && continuousNextAfter(prev.ScheduledFor, prevFinished, interval).Equal(j.ScheduledFor) &&
		prev.ObservedModel == q.Model && prev.matches(j, accountGen, groupGen) &&
		prev.RunIDs[prev.Streak-1] < j.ID && !prev.ExpiresAt.Before(j.ScheduledFor) && !prev.ExpiresAt.After(e.ExpiresAt) {
		start := max(0, prev.Streak+1-threshold)
		if slices.Contains(prev.Tables[start:], table) {
			return e, true, "duplicate_table"
		}
		e.RunIDs = append(e.RunIDs, prev.RunIDs[start:]...)
		e.Tables = append(e.Tables, prev.Tables[start:]...)
	}
	e.RunIDs = append(e.RunIDs, j.ID)
	e.Tables = append(e.Tables, table)
	e.Streak = len(e.RunIDs)
	if e.Streak == threshold {
		e.Decision = decision
		return e, true, "threshold_met"
	}
	return e, true, "collecting"
}

func continuousTerminal(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings, status, reason string, report *candy.Report) error {
	result := monitorResult(report)
	if result == nil {
		result = &candy.MonitorResult{At: site.AsOf, Model: j.Config.Model, UpstreamModel: j.UpstreamModel,
			Effort: j.Config.Effort, Mode: j.Config.Mode, Planned: j.Config.Rounds}
	}
	if status == "failed" && (reason == "failed" || reason == "incomplete") && report != nil && len(report.Rounds) == 1 {
		switch code := report.Rounds[0].ErrorCode; code {
		case "timeout", "rate_limited", "transport_error", "upstream_error":
			reason = code
		}
	}
	result.RunID, result.Status, result.Reason = j.ID, status, reason
	attachMonitorLimit(result, report)
	if j.Origin != "once" {
		expires := site.AsOf.Add(time.Duration(j.Config.IntervalSeconds) * time.Second)
		result.ExpiresAt = &expires
	}
	e := continuousChain{ContinuousEvidence: candy.ContinuousEvidence{Decision: candy.DecisionNone}}
	var current, valid bool
	if j.Origin != "once" && j.Sequence > 0 {
		var raw []byte
		var last, accountGen, groupGen int64
		var eligible bool
		err := tx.QueryRowContext(ctx, `SELECT t.evidence,t.last_sequence,t.account_generation,t.group_generation,
			t.action_id IS NULL OR EXISTS(SELECT 1 FROM candy_monitor_actions a
				WHERE a.id=t.action_id AND a.removed_at<$10)
			FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
			WHERE p.id=$1 AND t.account_id=$2 AND p.version=$3 AND t.sequence=$4 AND t.last_sequence<$4
			  AND COALESCE(t.action_id,0)=$5 AND p.admin_id=$6 AND p.group_id=$7 AND p.run_mode=$8
			  AND p.state='enabled' AND p.deleted_at IS NULL AND NOT t.manual_override AND t.upstream_model=$9 FOR UPDATE OF t`,
			j.PolicyID, j.AccountID, j.Version, j.Sequence, j.ActionID, j.AdminID, j.GroupID, j.RunMode, j.UpstreamModel, j.ScheduledFor).
			Scan(&raw, &last, &accountGen, &groupGen, &eligible)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		current = err == nil
		if current && site.Enabled && status == "completed" && reason == "" {
			var prev continuousChain
			if len(raw) > 0 && (json.Unmarshal(raw, &prev) != nil || prev.LastSequence != last) {
				prev = continuousChain{}
			}
			e, valid, reason = advanceContinuous(prev, j, accountGen, groupGen, site.AsOf, report)
			if !valid {
				result.Reason = reason
			} else if !eligible {
				// A pending tick can predate the removal that authorized its
				// retest. Keep the verified result, but replay requires all
				// recovery evidence to be scheduled strictly after removal.
				e = continuousChain{ContinuousEvidence: candy.ContinuousEvidence{Decision: candy.DecisionNone}}
				reason = ""
			}
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if current {
		proof, err := json.Marshal(e)
		if err != nil {
			return err
		}
		// Only verified scores can absorb busy ticks. A confirmed refusal
		// may instead gate future calls, without consuming a schedule slot,
		// renewing evidence or carrying a limit into a changed scope.
		interval := time.Duration(j.Config.IntervalSeconds) * time.Second
		original := j.ScheduledFor.Add(interval)
		var next *time.Time
		if valid && !site.AsOf.Before(original) {
			after := continuousNextAfter(j.ScheduledFor, site.AsOf, interval)
			if after.After(site.AsOf) {
				next = &after
			}
		}
		var wait *time.Time
		if site.Enabled && result.RateLimit != nil {
			wait = continuousLimitUntil(j, report, result, site.AsOf)
			if wait != nil {
				// Failed rounds bypass monitorEligible in closeRun. Match the
				// live mapping, generation, action, and target again here.
				if err := readContinuousMembership(ctx, tx, j, nil); errors.Is(err, candy.ErrConflict) {
					wait = nil
				} else if err != nil {
					return err
				}
			}
		}
		if err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET last_sequence=$3,last_attempt=$4,
			last_valid=CASE WHEN $5 THEN $4::jsonb ELSE last_valid END,evidence=$6,decision=$7,streak=$8,reason=$9,
			(next_due,rate_limit_until)=(SELECT CASE WHEN owned THEN COALESCE($11,next_due) ELSE next_due END,
				CASE WHEN owned AND $15::timestamptz IS NOT NULL
					AND abs(extract(epoch FROM clock_timestamp()-$16::timestamptz))<=1
					THEN $15 END FROM (SELECT next_due=$10
				AND ($11::timestamptz IS NOT NULL OR $15::timestamptz IS NOT NULL) AND EXISTS (
				SELECT 1 FROM candy_monitor_runs m WHERE m.id=$12 AND m.policy_id=$1 AND m.account_id=$2
				  AND m.sequence=$3 AND m.status='running' AND m.scheduled_for=$13
				  AND m.started_at BETWEEN m.scheduled_for AND m.latest_start AND m.report_id::text=$14
			) AS owned) scope)
			WHERE policy_id=$1 AND account_id=$2`, j.PolicyID, j.AccountID, j.Sequence, data, valid, proof,
			e.Decision, e.Streak, reason, original, next, j.ID, j.ScheduledFor, j.ReportID, wait, time.Now().UTC())); err != nil {
			return err
		}
		if j.ActionID > 0 {
			_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET decision=$2,streak=$3
				WHERE id=$1 AND state='removed' AND policy_id=$4 AND account_id=$5 AND admin_id=$6 AND group_id=$7
				  AND control_kind=$8 AND target_group_id=$9`,
				j.ActionID, e.Decision, e.Streak, j.PolicyID, j.AccountID, j.AdminID, j.GroupID, j.Config.FailureAction, j.Config.TargetGroupID)
			if err != nil {
				return err
			}
		}
	}
	if err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_runs SET status=$2,reason=$3,result=$4,
		decision=$5,streak=$6,finished_at=$7,token=NULL,lease_until=NULL WHERE id=$1 AND status IN ('pending','running','cancelling')`,
		j.ID, status, reason, data, e.Decision, e.Streak, site.AsOf)); err != nil {
		return err
	}
	return monitorEvent(ctx, tx, j.AdminID, j.PolicyID, j.AccountID, j.ActionID, j.ID, status, reason)
}
