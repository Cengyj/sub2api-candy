package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// The caller holds the site row. Read the actual policy revision, target,
// action and latest attempt again: the job came from an earlier transaction.
func continuousDecision(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings, c service.CandyMonitorCheck) error {
	if tx == nil || site.AsOf.IsZero() || !validContinuousSample(j) || j.ReportID == "" {
		return candy.ErrInvalid
	}
	if !site.Enabled {
		return candy.ErrConflict
	}
	if err := monitorAuthorize(ctx, tx, j.AdminID); err != nil {
		return err
	}
	if ok, err := monitorCurrentGrant(ctx, tx, j.PolicyID); err != nil {
		return err
	} else if !ok {
		return candy.ErrConflict
	}
	threshold, decision := continuousThreshold(j)
	if threshold < 1 || decision == candy.DecisionNone {
		return nil
	}

	cfg, err := json.Marshal(j.Config)
	if err != nil {
		return err
	}
	var raw []byte
	var accountGen, groupGen int64
	err = tx.QueryRowContext(ctx, `SELECT t.evidence,t.account_generation,t.group_generation
		FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id
		JOIN candy_monitor_revisions v ON v.policy_id=p.id AND v.version=p.version
		JOIN candy_monitor_runs m ON m.id=$13 AND m.policy_id=p.id AND m.version=p.version AND m.admin_id=p.admin_id
			AND m.group_id=p.group_id AND m.account_id=t.account_id AND m.action_id IS NOT DISTINCT FROM t.action_id
			AND m.sequence=t.sequence AND m.scheduled_for=$15 AND m.window_end=$16 AND m.origin=$17
			AND m.report_id::text=$14 AND m.status='completed'
		WHERE p.id=$1 AND p.version=$2 AND p.admin_id=$3 AND p.group_id=$4 AND p.run_mode=$5
		  AND p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at>clock_timestamp() AND p.config=$6::jsonb
		  AND v.config=p.config AND v.run_mode=p.run_mode
		  AND t.account_id=$7 AND t.upstream_model=$8 AND COALESCE(t.action_id,0)=$9 AND NOT t.manual_override
		  AND t.sequence=$10 AND t.last_sequence=t.sequence AND t.streak=$11 AND t.decision=$12
		  AND t.last_attempt=t.last_valid AND t.last_valid->>'run_id'=$13::bigint::text AND t.last_valid->>'report_id'=$14
		  AND NOT EXISTS (SELECT 1 FROM candy_monitor_events WHERE run_id=$13
		      AND kind IN ('removed','restored','conflict','protected'))
		FOR UPDATE OF p,t FOR SHARE OF v,m`,
		j.PolicyID, j.Version, j.AdminID, j.GroupID, j.RunMode, cfg, j.AccountID, j.UpstreamModel, j.ActionID,
		j.Sequence, threshold, decision, j.ID, j.ReportID, j.ScheduledFor, j.WindowEnd, j.Origin).Scan(&raw, &accountGen, &groupGen)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrConflict
	}
	if err != nil {
		return err
	}
	interval := time.Duration(j.Config.IntervalSeconds) * time.Second
	var removedAt time.Time
	if j.ActionID > 0 {
		err = tx.QueryRowContext(ctx, `SELECT removed_at FROM candy_monitor_actions
			WHERE id=$1 AND policy_id=$2 AND admin_id=$3 AND account_id=$4 AND group_id=$5
			  AND control_kind=$6 AND target_group_id=$7 AND account_generation=$8 AND removed_at<$9
			  AND state='removed' AND sync='synced' AND retest_until>clock_timestamp()
			  AND auto_restore_until>clock_timestamp() AND decision=$10 AND streak=$11 FOR UPDATE`,
			j.ActionID, j.PolicyID, j.AdminID, j.AccountID, j.GroupID, j.Config.FailureAction,
			j.Config.TargetGroupID, accountGen, j.ScheduledFor, decision, threshold).Scan(&removedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return candy.ErrConflict
		}
		if err != nil {
			return err
		}
	}
	block := func(reason string) error { return protectContinuousDecision(ctx, tx, j, reason) }
	var e continuousChain
	switch {
	case json.Unmarshal(raw, &e) != nil || !e.matches(j, accountGen, groupGen) ||
		e.Decision != decision || e.Streak != threshold || e.LastSequence != j.Sequence ||
		e.RunIDs[threshold-1] != j.ID || !e.ScheduledFor.Equal(j.ScheduledFor) || e.ExpiresAt.Add(-interval).After(site.AsOf):
		return block("invalidated")
	case !e.ExpiresAt.After(site.AsOf):
		return block("expired")
	case !c.GuardReady:
		return block("guard_unavailable")
	case !c.Capacity.Allowed || c.AccountID != j.AccountID || c.RunMode != j.RunMode ||
		c.Capacity.UpstreamModel != j.UpstreamModel || site.AsOf.Sub(c.Capacity.CheckedAt) > 3*time.Second ||
		c.Capacity.CheckedAt.Sub(site.AsOf) > time.Second:
		return block("capacity_unverified")
	case c.AccountGeneration != accountGen:
		return block("membership_changed")
	}
	if err = e.replay(ctx, tx, j, removedAt, interval); err != nil {
		if errors.Is(err, candy.ErrConflict) {
			return block("invalidated")
		}
		return err
	}
	// A NOWAIT conflict can abort the SQL statement, even after part of a
	// move. Undo the whole change before recording the protective outcome.
	if _, err = tx.ExecContext(ctx, "SAVEPOINT continuous_control"); err != nil {
		return err
	}
	reason, err := checkCandyDispatchPool(ctx, tx, j, c.Capacity, false)
	if err != nil {
		if !errors.Is(candyMembershipError(err), candy.ErrConflict) {
			return err
		}
		reason = "capacity_unverified"
	}
	if reason != "" {
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT continuous_control"); err != nil {
			return err
		}
		return block(reason)
	}
	if err = applyContinuousControl(ctx, tx, j, e.RunIDs, site.AsOf); err != nil {
		if !errors.Is(candyMembershipError(err), candy.ErrConflict) {
			return err
		}
		reason = "capacity_unverified"
	} else {
		// A held replica probe or stale check must not survive commit, even
		// when the history replay or a fleet lock took longer than expected.
		err = tx.QueryRowContext(ctx, `SELECT CASE WHEN clock_timestamp()>=$1 THEN 'expired'
			WHEN NOT (`+candyProbesAvailable+`) OR clock_timestamp()>$2 THEN 'capacity_unverified' ELSE '' END`,
			e.ExpiresAt, c.Capacity.CheckedAt.Add(3*time.Second)).Scan(&reason)
		if err != nil || reason == "" {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT continuous_control"); err != nil {
		return err
	}
	if reason == "capacity_unverified" {
		if err = RequireCandyControlTx(ctx, tx, j.AccountID); errors.Is(err, candy.ErrConflict) {
			return block("guard_unavailable")
		} else if err != nil {
			return err
		}
		var changed bool
		err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT generation FROM candy_monitor_membership_versions
			WHERE kind='account' AND object_id=$1),0)<>$2`, j.AccountID, accountGen).Scan(&changed)
		if err != nil {
			return err
		}
		if changed {
			reason = "membership_changed"
		}
	}
	return block(reason)
}

// Consume only the locked suggestion, preserving the score and the run's
// historical decision. A later action needs fresh scheduled evidence.
func protectContinuousDecision(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, reason string) error {
	if err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET
		decision='none',streak=0,evidence=NULL,reason=$4
		WHERE policy_id=$1 AND account_id=$2 AND last_sequence=$3 AND COALESCE(action_id,0)=$5`,
		j.PolicyID, j.AccountID, j.Sequence, reason, j.ActionID)); err != nil {
		return err
	}
	if j.ActionID > 0 {
		if err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions
			SET decision='none',streak=0,reason=$2 WHERE id=$1 AND state='removed'`,
			j.ActionID, reason)); err != nil {
			return err
		}
	}
	return monitorEvent(ctx, tx, j.AdminID, j.PolicyID, j.AccountID, j.ActionID, j.ID, "protected", reason)
}

// One bounded query for the complete series. Lock both sides of every run ↔
// report link plus the original rounds. Extra rounds, missing reports, newer
// periods and any intervening scheduled attempt invalidate the entire chain.
func (e continuousChain) replay(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, removedAt time.Time, interval time.Duration) error {
	threshold, expectedDecision := continuousThreshold(j)
	if threshold < 1 || threshold > candy.ContinuousMaxThreshold || e.Streak != threshold || e.Decision != expectedDecision ||
		len(e.RunIDs) != e.Streak || len(e.Tables) != e.Streak ||
		interval <= 0 || interval != time.Duration(j.Config.IntervalSeconds)*time.Second {
		return candy.ErrConflict
	}
	// A slow call can cover multiple ticks. The first real run, not the
	// newest timestamp minus a guessed span, bounds the exclusion query.
	rows, err := tx.QueryContext(ctx, `WITH anchor AS MATERIALIZED (
		SELECT scheduled_for FROM candy_monitor_runs WHERE id=$9 AND policy_id=$2 AND version=$3 AND account_id=$4
		  AND admin_id=$5 AND group_id=$6 AND origin=$7 AND COALESCE(action_id,0)=$8 FOR SHARE
	)
		SELECT m.id,m.sequence,m.scheduled_for,m.window_end,m.latest_start,m.finished_at,m.streak,m.decision,
			COALESCE(m.result->>'expires_at',''),
			r.id,r.model,r.upstream_model,r.effort,r.mode,r.planned,r.status,r.created_at,r.updated_at,row_to_json(q)
		FROM candy_monitor_runs m JOIN candy_evaluation_reports r ON r.id=m.report_id AND r.monitor_run_id=m.id
			AND r.account_id=m.account_id AND r.admin_id=m.admin_id
		JOIN candy_evaluation_rounds q ON q.report_id=r.id
		CROSS JOIN anchor
		WHERE m.id=ANY($1::bigint[]) AND m.policy_id=$2 AND m.version=$3 AND m.account_id=$4
		  AND m.admin_id=$5 AND m.group_id=$6 AND m.origin=$7 AND COALESCE(m.action_id,0)=$8
		  AND m.status='completed' AND m.finished_at IS NOT NULL AND m.started_at BETWEEN m.scheduled_for AND r.updated_at
		  AND m.started_at<=m.latest_start
		  AND m.result->>'report_id'=r.id::text AND m.result->>'run_id'=m.id::text AND m.result->>'mode'=r.mode
		  AND m.result->>'effort'=r.effort
		  AND NOT EXISTS (SELECT 1 FROM candy_monitor_runs x WHERE x.policy_id=$2 AND x.version=$3 AND x.account_id=$4
		      AND x.origin<>'once' AND x.scheduled_for>=anchor.scheduled_for AND NOT x.id=ANY($1::bigint[]))
		ORDER BY m.sequence,m.id LIMIT $10 FOR SHARE OF m,r,q`,
		pq.Array(e.RunIDs), j.PolicyID, j.Version, j.AccountID, j.AdminID, j.GroupID, j.Origin, j.ActionID, e.RunIDs[0], e.Streak+1)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	i, previousStreak := 0, 0
	var expected time.Time
	for rows.Next() {
		cycle := j
		r := candy.Report{AccountID: j.AccountID, AdminID: j.AdminID, Rounds: make([]candy.Round, 1)}
		var finished time.Time
		var streak int
		var decision, expires string
		var raw []byte
		err := rows.Scan(&cycle.ID, &cycle.Sequence, &cycle.ScheduledFor, &cycle.WindowEnd, &cycle.LatestStart, &finished, &streak, &decision, &expires,
			&r.ID, &r.Model, &r.UpstreamModel, &r.Effort, &r.Mode, &r.Planned, &r.Status, &r.CreatedAt, &r.UpdatedAt, &raw)
		if err != nil {
			return err
		}
		cycle.ReportID = r.ID
		deadline, err := time.Parse(time.RFC3339Nano, expires)
		if err != nil || !deadline.Equal(finished.Add(interval)) ||
			!cycle.LatestStart.Before(cycle.ScheduledFor.Add(interval)) ||
			!cycle.WindowEnd.Equal(cycle.LatestStart.Add(candy.ScheduleRoundDuration)) ||
			(i == 0 && j.ActionID > 0 && (removedAt.IsZero() || !cycle.ScheduledFor.After(removedAt))) ||
			(i > 0 && !cycle.ScheduledFor.Equal(expected)) {
			return candy.ErrConflict
		}
		// A rolling window can start above one if the prior decision was
		// delayed. Each subsequent pass must advance once, up to the cap.
		if i >= e.Streak || cycle.ID != e.RunIDs[i] || cycle.Sequence != j.Sequence-int64(e.Streak-1-i) ||
			jsonv2.Unmarshal(raw, &r.Rounds[0], candyReportOptions) != nil ||
			(i > 0 && streak != min(previousStreak+1, threshold)) ||
			streak < i+1 || streak > e.Streak || (streak == e.Streak && decision != e.Decision) ||
			(streak < e.Streak && decision != candy.DecisionNone) {
			return candy.ErrConflict
		}
		table, reason := continuousTable(cycle, &r, finished)
		if reason != "" || table != e.Tables[i] || r.Rounds[0].Model != e.ObservedModel ||
			(r.Rounds[0].Status == "correct") != (j.ActionID > 0) {
			return candy.ErrConflict
		}
		if i == e.Streak-1 && (r.ID != j.ReportID || !cycle.WindowEnd.Equal(j.WindowEnd) ||
			!finished.Add(interval).Equal(e.ExpiresAt)) {
			return candy.ErrConflict
		}
		previousStreak = streak
		expected = continuousNextAfter(cycle.ScheduledFor, finished, interval)
		i++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != e.Streak {
		return candy.ErrConflict
	}
	return nil
}
