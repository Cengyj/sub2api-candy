package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// Due records scheduler intent, never a dispatch right. The site lock orders
// competing schedulers and edits. Claim must still verify every returned job,
// including its revision, member, action, retry time and live authorization.
func (r *candyMonitorRepository) Due(ctx context.Context, limit int) ([]service.CandyMonitorJob, error) {
	batch, err := r.ScanDue(ctx, limit)
	// ScanDue can also return a separate allowance for expired windows.
	return batch.Jobs[:min(max(0, limit), len(batch.Jobs))], err
}

func (r *candyMonitorRepository) ScanDue(ctx context.Context, limit int) (service.CandyMonitorBatch, error) {
	var batch service.CandyMonitorBatch
	if limit <= 0 {
		return batch, candy.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return batch, err
	}
	defer func() { _ = tx.Rollback() }()
	batch, err = dueCandyMonitorTx(ctx, tx, min(limit, 100))
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return service.CandyMonitorBatch{}, err
	}
	return batch, nil
}

func dueCandyMonitorTx(ctx context.Context, tx *sql.Tx, limit int) (service.CandyMonitorBatch, error) {
	var batch service.CandyMonitorBatch
	settings, err := monitorSettingsTx(ctx, tx, true)
	if err != nil || !settings.Enabled {
		return batch, err
	}
	batch.AsOf, batch.Concurrency = settings.AsOf.UTC(), settings.Concurrency
	if err := reconcileContinuousTargets(ctx, tx, batch.AsOf); err != nil {
		return batch, err
	}
	batch.Jobs, batch.NextDue, err = queueCandyPeriods(ctx, tx, batch.AsOf, limit)
	if err != nil {
		return batch, err
	}
	if len(batch.Jobs) == limit {
		// A long queue of live checks can mask expired work. Let the worker
		// settle those windows independently, without consuming model slots.
		closed, e := expiredCandyJobs(ctx, tx, batch.AsOf, batch.Jobs)
		if e != nil {
			return batch, e
		}
		batch.Jobs = append(batch.Jobs, closed...)
	}
	// Read the indexed head after enqueuing. Even an empty poll can fall
	// just before a target is due. Staggered policies need a fresh hint
	// after each scan, including policies outside the returned batch.
	var next sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT
		ARRAY(SELECT id FROM candy_monitor_runs WHERE $2 AND lease_until IS NOT NULL),
		(SELECT min(next_due) FROM candy_monitor_targets
		 WHERE next_due>$1::timestamptz AND next_due<=$1::timestamptz+interval '1 second')`,
		batch.AsOf, len(batch.Jobs) != 0).Scan(pq.Array(&batch.Leased), &next)
	if next.Valid && (batch.NextDue.IsZero() || next.Time.Before(batch.NextDue)) {
		batch.NextDue = next.Time
	}
	return batch, err
}

func (r *candyMonitorRepository) LeasedRuns(ctx context.Context) ([]int64, error) {
	return candyMonitorLeases(ctx, r.db)
}

// Count the very same leases as Claim, including expired ones awaiting
// recovery. IDs let a local completion release only its own slot.
func candyMonitorLeases(ctx context.Context, q candyGuardQuerier) ([]int64, error) {
	var ids []int64
	err := q.QueryRowContext(ctx, `SELECT ARRAY(SELECT id FROM candy_monitor_runs
		WHERE lease_until IS NOT NULL)`).Scan(pq.Array(&ids))
	return ids, err
}

// The caller holds the site lock and has reconciled live group membership
// against this same database timestamp. The time hint covers a deferred
// decision, which the index over *future* deadlines cannot see.
func queueCandyPeriods(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]service.CandyMonitorJob, time.Time, error) {
	if err := advanceCandyLimitWaits(ctx, tx, now); err != nil {
		return nil, time.Time{}, err
	}
	plans, next, err := candyDuePlans(ctx, tx, now, limit)
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(plans) > 0 {
		if err := enqueueCandyPlans(ctx, tx, now, plans); err != nil {
			return nil, time.Time{}, err
		}
		// A full batch after downtime can contain only closed periods. Record
		// those original periods first, then use their unused slots to admit
		// continuous targets whose current response window is still open.
		closed := 0
		for _, plan := range plans {
			if plan.Latest.Before(now) {
				closed++
			}
		}
		if len(plans) == limit && closed > 0 {
			extra, wake, err := candyLiveDuePlans(ctx, tx, now, closed)
			if err != nil {
				return nil, time.Time{}, err
			}
			if !wake.IsZero() && (next.IsZero() || wake.Before(next)) {
				next = wake
			}
			if len(extra) > 0 {
				if err := enqueueCandyPlans(ctx, tx, now, extra); err != nil {
					return nil, time.Time{}, err
				}
			}
		}
	}
	jobs, err := pendingCandyJobs(ctx, tx, now, limit)
	return jobs, next, err
}

func enqueueCandyPlans(ctx context.Context, tx *sql.Tx, now time.Time, plans []candyDuePlan) error {
	body, err := json.Marshal(plans)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, candyEnqueueSQL, string(body), now)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(plans)) {
		return candy.ErrConflict
	}
	accounts := make([]int64, len(plans))
	for i := range plans {
		accounts[i] = plans[i].AccountID
	}
	_, err = tx.ExecContext(ctx, candyOverlapSQL, now, pq.Array(accounts))
	return err
}

type candyDuePlan struct {
	PolicyID  int64      `json:"policy_id"`
	AccountID int64      `json:"account_id"`
	Due       time.Time  `json:"due"`
	Next      *time.Time `json:"next_at"`
	End       time.Time  `json:"window_end"`
	Latest    time.Time  `json:"latest_start"`
	Reason    string     `json:"reason"`
}

// The bounded lookahead uses the next_due index. Prefer a currently
// authorized retest, then the oldest due time and least recently checked.
// Actions are only observed here. Authorization is locked again in Claim.
func candyDuePlans(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]candyDuePlan, time.Time, error) {
	return candyDuePlansFiltered(ctx, tx, now, limit, false)
}

// Only targets whose current continuous response window is still open may
// fill an unused batch slot. Legacy periods and closed continuous periods
// remain in the ordinary FIFO and are recorded on their original schedule.
func candyLiveDuePlans(ctx context.Context, tx *sql.Tx, now time.Time, limit int) ([]candyDuePlan, time.Time, error) {
	return candyDuePlansFiltered(ctx, tx, now, limit, true)
}

func candyDuePlansFiltered(ctx context.Context, tx *sql.Tx, now time.Time, limit int, liveOnly bool) ([]candyDuePlan, time.Time, error) {
	filter := ""
	if liveOnly {
		// SQL does not guarantee left-to-right evaluation of WHERE clauses.
		// Keep both casts inside the guarded branch so one corrupt period
		// cannot roll back the rest of an offline recovery batch.
		filter = `
			  AND CASE WHEN jsonb_typeof(p.config->'interval_seconds')='number'
			                AND p.config->>'interval_seconds' ~ '^[1-9][0-9]{0,5}$'
			           THEN (p.config->>'interval_seconds')::int <= 604800
			                AND t.next_due > $1 - ((p.config->>'interval_seconds')::int * interval '1 second')
			           ELSE false END`
	}
	rows, err := tx.QueryContext(ctx, `
		WITH eligible AS NOT MATERIALIZED (
			SELECT t.policy_id,t.account_id,t.action_id,t.next_due,p.group_id,p.admin_id
			FROM candy_monitor_targets t JOIN candy_monitor_policies p ON p.id=t.policy_id
			WHERE t.next_due <= $1 AND p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at > $1`+filter+`
			  -- Filter before both FIFO and retest limits, even when more
			  -- waiters are due than one local reconciliation can process.
			  AND (t.rate_limit_until IS NULL OR t.next_due>=t.rate_limit_until)
			  -- An edit can commit after reconciliation. A stale type must
			  -- not displace another member in this bounded queue.
			  AND (COALESCE(p.config->>'account_type','')='' OR EXISTS (
				SELECT 1 FROM accounts a WHERE a.id=t.account_id AND a.deleted_at IS NULL AND a.type=p.config->>'account_type'
			  ))
			  -- A slow continuous check still owns the target sequence. Filter
			  -- before LIMIT so busy accounts cannot starve the ready ones.
			  AND (COALESCE(p.config->>'interval_seconds','0')='0' OR NOT EXISTS (
				SELECT 1 FROM candy_monitor_runs pending
				WHERE pending.policy_id=t.policy_id AND pending.account_id=t.account_id AND pending.version=p.version
				  AND pending.status IN ('pending','running','cancelling') AND pending.scheduled_for<>t.next_due
			  ))
		), fifo AS MATERIALIZED (
			SELECT policy_id,account_id FROM eligible
			ORDER BY next_due,policy_id,account_id LIMIT $3
		), candidates AS MATERIALIZED (
			SELECT policy_id,account_id FROM fifo
			UNION
			-- Retests outside the indexed lookahead need to be enqueued
			-- before the pending-job priority rule can see them.
			(SELECT e.policy_id,e.account_id FROM candy_monitor_actions a
			 JOIN eligible e ON e.policy_id=a.policy_id AND e.account_id=a.account_id AND e.action_id=a.id
			    AND e.admin_id=a.admin_id AND e.group_id=a.group_id
			 WHERE (SELECT count(*) FROM fifo)=$3 AND a.state='removed' AND a.retest_until>$1
			 ORDER BY e.next_due,e.policy_id,e.account_id LIMIT $2)
		)
		SELECT p.id,p.config,p.expires_at,t.account_id,t.next_due,t.action_id,a.retest_until,t.decision,
		       CASE WHEN COALESCE(p.config->>'interval_seconds','0')<>'0' THEN (
		           SELECT CASE WHEN prev.started_at IS NOT NULL THEN prev.finished_at END
		           FROM candy_monitor_runs prev
		           WHERE prev.policy_id=t.policy_id AND prev.version=p.version AND prev.account_id=t.account_id
		             AND prev.origin<>'once' AND prev.scheduled_for<t.next_due
		           ORDER BY prev.scheduled_for DESC LIMIT 1
		       ) END
		FROM candy_monitor_policies p
		JOIN candy_monitor_targets t ON t.policy_id=p.id
		JOIN candidates c ON c.policy_id=t.policy_id AND c.account_id=t.account_id
		LEFT JOIN candy_monitor_actions a ON a.id=t.action_id AND a.policy_id=p.id
			AND a.admin_id=p.admin_id AND a.group_id=p.group_id AND a.account_id=t.account_id AND a.state='removed'
		WHERE t.next_due <= $1 AND p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at > $1
		ORDER BY CASE WHEN a.retest_until > $1 THEN 0 ELSE 1 END,t.next_due,
		         t.last_valid->>'at' NULLS FIRST,p.id,t.account_id
		LIMIT $2 FOR UPDATE OF p,t SKIP LOCKED`, now, limit, max(32, limit*4))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = rows.Close() }()
	type timing struct {
		legacy  *candy.Schedule
		seconds int
	}
	schedules := make(map[int64]timing)
	var plans []candyDuePlan
	var recheck time.Time
	for rows.Next() {
		var plan candyDuePlan
		var raw []byte
		var expires time.Time
		var actionID sql.NullInt64
		var retest, finished sql.NullTime
		var decision string
		if err := rows.Scan(&plan.PolicyID, &raw, &expires, &plan.AccountID, &plan.Due, &actionID, &retest, &decision, &finished); err != nil {
			return nil, time.Time{}, err
		}
		s, found := schedules[plan.PolicyID]
		if !found {
			var cfg candy.MonitorConfig
			if json.Unmarshal(raw, &cfg) == nil {
				if cfg.IntervalSeconds == 0 {
					s.legacy, _ = candy.NewSchedule(cfg)
				} else if cfg.ValidContinuous() {
					s.seconds = cfg.IntervalSeconds
				}
			}
			schedules[plan.PolicyID] = s
		}
		if s.seconds > 0 {
			// Complete and Decide take the site lock separately. A scan in
			// between must not advance the sequence and invalidate a fresh
			// threshold. Leave next_due untouched for at most one fast tick.
			// A decision clears the flag, a crashed owner cannot stall it.
			retry := finished.Time.Add(250 * time.Millisecond)
			if finished.Valid && !finished.Time.After(now) && retry.After(now) &&
				(decision == candy.DecisionSuggestRemoval || decision == candy.DecisionSuggestRestore) {
				if recheck.IsZero() || retry.Before(recheck) {
					recheck = retry
				}
				continue
			}
			busy := finished.Valid && finished.Time.After(plan.Due)
			plan.prepareContinuous(s.seconds, now, expires, actionID.Valid, retest, busy)
		} else {
			plan.prepare(s.legacy, now, expires, actionID.Valid, retest)
		}
		plans = append(plans, plan)
	}
	return plans, recheck, rows.Err()
}

func (p *candyDuePlan) prepare(s *candy.Schedule, now, expires time.Time, retest bool, until sql.NullTime) {
	p.Due = p.Due.UTC()
	if s == nil {
		// Quarantine an unreadable revision without blocking other targets.
		p.End, p.Latest, p.Reason = p.Due, now.Add(-time.Microsecond), "config_changed"
		return
	}
	// Even expired and disallowed periods advance from the original anchor.
	// A skipped period must break the evidence chain in the terminal path.
	next := s.Next(p.Due, p.AccountID)
	if next.Before(expires) {
		p.Next = &next
	}
	if retest && until.Valid && until.Time.Before(expires) {
		expires = until.Time
	}
	w := s.Window(p.Due, expires, p.AccountID)
	p.End, p.Latest, p.Reason = w.End, w.LatestStart, w.Reason
	if retest && (!until.Valid || !until.Time.After(now)) {
		p.Reason = "authorization_expired"
	} else if now.After(p.Latest) {
		p.Reason = "window_closed"
	}
	if p.Reason != "" && !p.Latest.Before(now) {
		p.Latest = now.Add(-time.Microsecond)
	}
}

// The persisted target and policy, not the JSON timing projection, supply
// the scope and sequence. A restored old pointer can encounter an existing
// periodic row. Advance it without creating or counting that sequence twice.
const candyEnqueueSQL = `
	WITH plans AS MATERIALIZED (
		SELECT p.admin_id,p.id AS policy_id,p.name,p.version,p.group_id,t.account_id,t.action_id,
		       t.sequence+1 AS sequence,t.next_due AS due,x.next_at,x.window_end,x.latest_start,x.reason
		FROM jsonb_to_recordset($1::jsonb) AS x(policy_id bigint,account_id bigint,due timestamptz,
		     next_at timestamptz,window_end timestamptz,latest_start timestamptz,reason text)
		JOIN candy_monitor_targets t ON t.policy_id=x.policy_id AND t.account_id=x.account_id AND t.next_due=x.due
		JOIN candy_monitor_policies p ON p.id=t.policy_id
		WHERE p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at>$2 AND t.next_due<=$2
	), added AS (
		INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,action_id,
		     sequence,origin,scheduled_for,window_end,latest_start,retry_at,status,reason)
		SELECT admin_id,policy_id,name,version,account_id,group_id,action_id,sequence,
		       CASE WHEN action_id IS NULL THEN 'scheduled' ELSE 'retest' END,
		       due,window_end,latest_start,$2,'pending',reason
		FROM plans ORDER BY due,policy_id,account_id
		ON CONFLICT (policy_id,version,account_id,scheduled_for) WHERE origin <> 'once' DO NOTHING
		RETURNING policy_id,account_id,sequence
	)
	UPDATE candy_monitor_targets t SET next_due=x.next_at,rate_limit_until=NULL,
	       sequence=GREATEST(t.sequence,COALESCE(inserted.sequence,previous.sequence))
	FROM plans x
	LEFT JOIN added inserted ON inserted.policy_id=x.policy_id AND inserted.account_id=x.account_id
	LEFT JOIN candy_monitor_runs previous ON previous.policy_id=x.policy_id AND previous.version=x.version
	     AND previous.account_id=x.account_id AND previous.scheduled_for=x.due AND previous.origin<>'once'
	WHERE t.policy_id=x.policy_id AND t.account_id=x.account_id AND t.next_due=x.due
	  AND (inserted.sequence IS NOT NULL OR previous.id IS NOT NULL)`

// Run this after the inserts so separate scheduler batches see the same
// competition. Legacy assessments own the entire overlapping interval with
// each other. Continuous checks reserve the response tail only until finish.
// Pending losers remain visible to Claim for normal terminal handling.
const candyOverlapSQL = `
	WITH ranked AS (
		SELECT r.id,r.account_id,r.scheduled_for,r.window_end,
		       COALESCE(p.config->>'interval_seconds','0')<>'0' AS continuous,
		       row_number() OVER priority AS position,
		       first_value(COALESCE(p.config->>'interval_seconds','0')<>'0') OVER priority AS live_winner
		FROM candy_monitor_runs r
		JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.version=r.version
		JOIN candy_monitor_targets t ON t.policy_id=r.policy_id AND t.account_id=r.account_id
		WHERE r.account_id=ANY($2::bigint[]) AND r.status='pending' AND r.origin<>'once'
		  AND p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at>$1 AND r.latest_start>=$1 AND r.scheduled_for<=$1
		WINDOW priority AS (PARTITION BY r.account_id ORDER BY (r.origin='retest') DESC,
			t.last_valid->>'at' NULLS FIRST,r.scheduled_for,r.id)
	)
	UPDATE candy_monitor_runs r SET reason='overlap_skipped',
	       latest_start=$1::timestamptz - interval '1 microsecond',retry_at=$1
	FROM ranked x WHERE r.id=x.id AND r.status='pending'
       -- An owned retest can wait for another patrol to finish without
       -- competing with its own prior cycle (handled by prepareContinuous).
       AND NOT (x.continuous AND r.origin='retest' AND x.position=1)
       -- Each live policy owns one independent check within its interval.
       -- Serialize newly coincident checks in Claim. Dropping all but the
       -- first would alternately break every group's consecutive results.
       AND ((x.position>1 AND NOT (x.continuous AND x.live_winner)) OR EXISTS (
		SELECT 1 FROM candy_monitor_runs prior
		LEFT JOIN candy_monitor_revisions v ON v.policy_id=prior.policy_id AND v.version=prior.version
		WHERE prior.account_id=x.account_id AND prior.status IN ('running','cancelling')
		  AND (NOT x.continuous OR COALESCE(v.config->>'interval_seconds','0')='0')
	) OR EXISTS (
		SELECT 1 FROM candy_monitor_runs prior
		WHERE prior.account_id=x.account_id AND prior.origin='once' AND prior.status='pending' AND prior.latest_start>=$1
	) OR EXISTS (
		-- A slow or delayed run may have been scheduled days before its
		-- actual start. Check finished_at per account, not a fixed lookback.
		SELECT 1 FROM candy_monitor_runs prior
		LEFT JOIN candy_monitor_revisions v ON v.policy_id=prior.policy_id AND v.version=prior.version
		WHERE prior.account_id=x.account_id AND prior.id<>x.id AND prior.origin<>'once'
		  AND prior.started_at IS NOT NULL AND prior.finished_at>x.scheduled_for
		  AND prior.scheduled_for<x.window_end AND prior.window_end>x.scheduled_for
		  -- When the first scan follows a sibling's completion, keep the
		  -- remaining start window, just as for a queued sibling in Claim.
		  -- The legacy overlap and own-policy rules still apply.
		  AND NOT (x.continuous AND COALESCE(v.config->>'interval_seconds','0')<>'0'
		           AND (prior.policy_id<>r.policy_id OR prior.scheduled_for=x.scheduled_for
		                OR r.reason='cluster_busy' OR prior.finished_at>r.retry_at))
	) OR (NOT x.continuous AND EXISTS (
		SELECT 1 FROM candy_monitor_runs prior
		LEFT JOIN candy_monitor_revisions v ON v.policy_id=prior.policy_id AND v.version=prior.version
		WHERE prior.account_id=x.account_id AND prior.id<>x.id AND prior.origin<>'once' AND prior.started_at IS NOT NULL
		  AND prior.scheduled_for>x.scheduled_for-interval '1 hour'
		  AND prior.scheduled_for<x.window_end AND prior.window_end>x.scheduled_for
		  AND COALESCE(v.config->>'interval_seconds','0')='0'
	)))`

// The caller holds the site lock and records the operation ID in this transaction.
// Trials have no schedule sequence and cannot advance or displace a period.
func enqueueCandyOnce(ctx context.Context, tx *sql.Tx, adminID, policyID, version int64, now time.Time) error {
	var raw []byte
	var expires sql.NullTime
	var current, groupID int64
	var enabled bool
	err := tx.QueryRowContext(ctx, `
		SELECT p.config,p.expires_at,p.version,p.group_id,p.state='enabled' AND s.enabled
		FROM candy_monitor_policies p CROSS JOIN candy_monitor_settings s
		WHERE p.id=$1 AND p.admin_id=$2 AND p.deleted_at IS NULL AND s.singleton FOR UPDATE OF p`, policyID, adminID).
		Scan(&raw, &expires, &current, &groupID, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !enabled || current != version || !expires.Valid || !expires.Time.After(now) || now.IsZero() {
		return candy.ErrConflict
	}
	var cfg candy.MonitorConfig
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.IntervalSeconds != 0 || cfg.GroupID != groupID || !cfg.AcceptUnknownCost || len(cfg.AccountIDs) > 100 {
		return candy.ErrConflict
	}
	s, err := candy.NewSchedule(cfg)
	if err != nil {
		return candy.ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT t.account_id FROM candy_monitor_targets t
		WHERE t.policy_id=$1 AND t.action_id IS NULL AND t.account_id=ANY($2::bigint[])
		  AND ($3::bigint=0 OR EXISTS (SELECT 1 FROM account_groups g WHERE g.account_id=t.account_id AND g.group_id=$3))
		  AND NOT EXISTS (SELECT 1 FROM candy_monitor_actions a WHERE a.account_id=t.account_id AND a.state IN ('removed','conflict'))
		  AND NOT EXISTS (SELECT 1 FROM candy_monitor_runs r WHERE r.account_id=t.account_id AND r.status IN ('pending','running','cancelling'))
		  AND NOT EXISTS (SELECT 1 FROM candy_evaluation_reports e WHERE e.account_id=t.account_id AND e.status IN ('running','cancelling'))
		ORDER BY t.account_id LIMIT 101 FOR UPDATE OF t`, policyID, pq.Array(cfg.AccountIDs), groupID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	var window candy.ScheduleWindow
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		// All trial starts share the same timestamp and local closing hour.
		w := s.Window(now, expires.Time, id)
		if w.Reason == "" {
			ids = append(ids, id)
			window = w
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 || len(ids) > 100 {
		return candy.ErrConflict
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,sequence,
			origin,scheduled_for,window_end,latest_start,retry_at,status)
		SELECT p.admin_id,p.id,p.name,p.version,t.account_id,p.group_id,0,'once',$2,$3,$4,$2,'pending'
		FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id
		WHERE p.id=$1 AND p.deleted_at IS NULL AND t.account_id=ANY($5::bigint[]) AND t.action_id IS NULL
		ORDER BY t.account_id`, policyID, now, window.End, window.LatestStart, pq.Array(ids))
	return err
}
