package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// A refusal is never a score or a dispatch permit. Only a committed, timely
// single call from this exact target may postpone a future scheduled call.
func continuousLimitUntil(j service.CandyMonitorJob, r *candy.Report, result *candy.MonitorResult, now time.Time) *time.Time {
	if !singleLimitedResult(result) || result.RateLimit == nil || !validContinuousSample(j) ||
		r == nil || j.ReportID == "" || j.ReportID != r.ID || result.ReportID != r.ID || result.RunID != j.ID ||
		j.AdminID != r.AdminID || j.AccountID != r.AccountID || r.Status != "completed" ||
		r.Model != j.Config.Model || r.UpstreamModel != j.UpstreamModel || r.Effort != j.Config.Effort ||
		r.Mode != j.Config.Mode || r.Planned != 1 || len(r.Rounds) != 1 {
		return nil
	}
	q := r.Rounds[0]
	original := j.ScheduledFor.Add(time.Duration(j.Config.IntervalSeconds) * time.Second)
	if r.CreatedAt.Before(j.ScheduledFor) || !r.CreatedAt.Before(original) || r.UpdatedAt.Before(r.CreatedAt) ||
		now.Before(r.UpdatedAt) || !now.Before(j.WindowEnd) ||
		continuousNextAfter(j.ScheduledFor, now, time.Duration(j.Config.IntervalSeconds)*time.Second).IsZero() ||
		!q.Called || q.DispatchUncertain || q.Status != "failed" || q.ErrorCode != "rate_limited" ||
		q.Kind != r.Mode || q.Number != 1 || q.Version != candy.Version ||
		q.Model != "" && !candy.MatchesObservedModel(r.UpstreamModel, q.Model) || q.Effort != "" && q.Effort != r.Effort {
		return nil
	}
	until := q.RateLimit.WaitUntil(now)
	if until == nil || !until.After(original) {
		return nil
	}
	return until
}

// First tick at or after the boundary. Use the original phase, including
// microseconds. A wait can only cover a bounded number of whole intervals.
func candyLimitTick(due, boundary time.Time, seconds int) time.Time {
	if seconds < 1 || seconds > candy.ContinuousMaxInterval || !due.Before(boundary) {
		return due
	}
	step := time.Duration(seconds) * time.Second
	d := boundary.Sub(due)
	if d > 7*24*time.Hour+candy.ScheduleRoundDuration+time.Second {
		return due
	}
	return due.Add(((d-1)/step + 1) * step)
}

// A delayed ordinary usage log does not prove when a request started, and
// Codex usage snapshots can merge values from different windows. Only use
// a subsequent, already completed evaluation by the same owner, on the same
// account and actual model. A valid answer (right or wrong) proves access,
// never a recovery score for this target. Inspect one indexed receipt only.
const candyNewerObservationSQL = `CASE WHEN t.last_attempt#>>'{rate_limit,kind}' IN ('usage','window','model') THEN (
 SELECT newest.updated_at FROM (
   SELECT e.id,e.updated_at,e.status,e.planned,e.upstream_model,e.effort
   FROM candy_evaluation_reports e
   WHERE e.account_id=t.account_id AND e.admin_id=p.admin_id AND e.created_at>r.finished_at
     AND e.created_at<=limit_clock.as_of AND e.updated_at BETWEEN e.created_at AND limit_clock.as_of
   ORDER BY e.created_at DESC,e.id DESC LIMIT 1
 ) newest JOIN candy_evaluation_rounds q ON q.report_id=newest.id AND q.number=newest.planned
 WHERE newest.status='completed' AND newest.upstream_model=t.upstream_model
   AND q.model=t.upstream_model AND q.effort=newest.effort AND q.called AND NOT q.dispatch_uncertain
   AND q.status IN ('correct','incorrect') AND q.error_code='' AND q.version='` + candy.Version + `'
) END`

type candyWaitTick struct {
	PolicyID  int64     `json:"policy_id"`
	AccountID int64     `json:"account_id"`
	Due       time.Time `json:"due"`
	Next      time.Time `json:"next_at"`
	Waiting   bool      `json:"waiting"`
}

// Both read and scheduling projections must agree with the original,
// bounded diagnostic. Invalid optional metadata cannot stall a target.
func verifiedCandyWait(detail *candy.RateLimit, observed, until time.Time) bool {
	bound := detail.WaitUntil(observed)
	return bound != nil && bound.Equal(until)
}

// Read projections and the next local tick must agree even when another
// evaluation has already demonstrated access. The provider's explicit
// retry floor still applies. Never publish the other evaluation's time.
func candyWaitBoundary(detail *candy.RateLimit, until time.Time, available sql.NullTime) time.Time {
	if !available.Valid || !available.Time.Before(until) {
		return until
	}
	if detail.RetryAt != nil && detail.RetryAt.After(available.Time) {
		return *detail.RetryAt
	}
	return available.Time
}

// The site lock serializes this with enqueue, edits, takeovers and shutdown.
// A held local tick creates no pending work, reservation, budget debit or
// synthetic result. Overdue checks stop at the first unblocked tick: real
// downtime after that point is recorded by the ordinary queue.
func advanceCandyLimitWaits(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT t.policy_id,t.account_id,t.next_due,t.rate_limit_until,
		p.config->'interval_seconds',t.last_attempt->'rate_limit',r.finished_at,`+candyNewerObservationSQL+`
		FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
		CROSS JOIN (SELECT $1::timestamptz AS as_of) limit_clock
		LEFT JOIN LATERAL (
			SELECT m.finished_at FROM candy_monitor_runs m
			WHERE m.policy_id=t.policy_id AND m.account_id=t.account_id AND m.version=p.version
			 AND m.id=CASE WHEN jsonb_typeof(t.last_attempt->'run_id')='number'
			     AND t.last_attempt->>'run_id' ~ '^[1-9][0-9]{0,15}$'
			     THEN (t.last_attempt->>'run_id')::bigint END
			 AND m.sequence=t.sequence AND m.sequence=t.last_sequence
			 AND m.admin_id=p.admin_id AND m.group_id=p.group_id AND m.action_id IS NOT DISTINCT FROM t.action_id
			 AND m.status='failed' AND m.reason='rate_limited' AND m.result=t.last_attempt
			 AND m.result->>'upstream_model'=t.upstream_model AND m.origin<>'once'
			 AND m.finished_at<=$1 AND m.finished_at<m.window_end
			ORDER BY m.id DESC LIMIT 1
		) r ON true
		WHERE t.rate_limit_until IS NOT NULL AND t.next_due<=$1 AND t.next_due<t.rate_limit_until
		  AND p.state='enabled' AND p.deleted_at IS NULL AND NOT t.manual_override
		ORDER BY t.next_due,t.policy_id,t.account_id LIMIT 256 FOR UPDATE OF t SKIP LOCKED`, now)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var ticks []candyWaitTick
	for rows.Next() {
		var w candyWaitTick
		var until time.Time
		var raw, interval []byte
		var seconds int
		var observed, available sql.NullTime
		if err := rows.Scan(&w.PolicyID, &w.AccountID, &w.Due, &until, &interval, &raw, &observed, &available); err != nil {
			return err
		}
		w.Next = w.Due
		detail := candy.DecodeRateLimit(raw)
		if observed.Valid && verifiedCandyWait(detail, observed.Time, until) &&
			json.Unmarshal(interval, &seconds) == nil && seconds > 0 && seconds <= candy.ContinuousMaxInterval {
			boundary := candyWaitBoundary(detail, until, available)
			w.Next = candyLimitTick(w.Due, minTime(boundary, now.Add(time.Microsecond)), seconds)
			w.Waiting = boundary.After(now) && w.Next.After(w.Due)
		}
		ticks = append(ticks, w)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil || len(ticks) == 0 {
		return err
	}
	data, err := json.Marshal(ticks)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_targets t SET next_due=w.next_at,
		rate_limit_until=CASE WHEN w.waiting THEN t.rate_limit_until END
		FROM jsonb_to_recordset($1::jsonb) AS w(policy_id bigint,account_id bigint,due timestamptz,next_at timestamptz,waiting boolean)
		WHERE t.policy_id=w.policy_id AND t.account_id=w.account_id AND t.next_due=w.due`, string(data))
	return err
}
