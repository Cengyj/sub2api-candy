package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Only omitted or empty settings on a known revision mean the original
// three-pass rule. An unavailable revision must not imply permission.
// Keep the spelling canonical for both live and historical reads: one
// and three use their original names. Never cast an untrusted suffix.
const monitorRevisionRecoveryMode = `CASE
	WHEN NOT (v.config ? 'recovery_mode') OR v.config->>'recovery_mode'='' THEN 'three_passes'
	WHEN v.config->>'recovery_mode' IN ('three_passes','next_pass','manual')
	  OR v.config->>'recovery_mode' ~ '^after_(2|[4-9]|[1-9][0-9]|100)_passes$'
	THEN v.config->>'recovery_mode' END`

// Open actions follow the current revision, even when paused. Once closed,
// resolve only the revision pinned by the owner's terminal event. An edit,
// source change or soft deletion must not rewrite an earlier disposition.
// Use the indexed revision key and never cast an unchecked audit value.
const monitorActionRecoveryMode = `COALESCE(CASE WHEN x.admin_id=$1 AND x.control_kind IN ('pause','move') THEN (
	SELECT ` + monitorRevisionRecoveryMode + ` FROM candy_monitor_revisions v
	WHERE v.policy_id=p.id AND v.version=CASE WHEN x.state IN ('removed','conflict') THEN p.version ELSE (
		SELECT min(CASE WHEN jsonb_typeof(ev.detail->'revision')='number'
		    AND (ev.detail->>'revision') ~ '^[1-9][0-9]{0,18}$'
		    AND (ev.detail->'revision')<='9223372036854775807'::jsonb
		    THEN (ev.detail->>'revision')::bigint END)
		FROM candy_monitor_events ev
		WHERE ev.action_id=x.id AND ev.admin_id=x.admin_id AND ev.policy_id=x.policy_id
		  AND ev.account_id=x.account_id AND ev.kind IN ('restored','taken_over') AND ev.kind=x.state
		  AND (x.state='taken_over' OR ev.reason='threshold_met')
		  AND ev.detail->>'control_kind'=x.control_kind AND ev.detail->>'group_id'=x.group_id::text
		  AND ev.detail->>'target_group_id'=x.target_group_id::text
		HAVING count(*)=1
	) END
	AND (x.state IN ('restored','taken_over') OR (v.config=p.config AND v.run_mode=p.run_mode))
	AND v.config ? 'interval_seconds' AND v.config->>'failure_action'=x.control_kind
	AND v.config->>'group_id'=x.group_id::text AND COALESCE(v.config->>'target_group_id','0')=x.target_group_id::text
) END,'')`

// The open action has already passed reviewMonitorRetest on this snapshot.
// On restoration the target's proof is cleared. Only the original restore
// event for this action can identify the successful retests after that point.
// Never substitute the failed runs that opened the action, or later runs on
// the same account. Do not return any part of the event payload.
const monitorRecoveryRunsSQL = `
WITH proof AS MATERIALIZED (
	SELECT x.policy_id,x.admin_id,x.account_id,x.group_id,x.control_kind,x.target_group_id,
	       x.id,x.removed_at,x.restored_at,
	       CASE WHEN x.state='removed' THEN t.evidence->'run_ids' ELSE e.ids END AS ids,
	       CASE WHEN x.state='removed' THEN p.version::text ELSE e.revision END AS revision,
	       CASE WHEN x.state='removed' THEN t.last_valid->>'run_id' ELSE e.run_id::text END AS last_id
	FROM candy_monitor_actions x
	JOIN candy_monitor_policies p ON p.id=x.policy_id AND p.admin_id=x.admin_id
	JOIN accounts a ON a.id=x.account_id AND a.deleted_at IS NULL
	LEFT JOIN candy_monitor_targets t ON x.state='removed' AND t.policy_id=x.policy_id
	     AND t.account_id=x.account_id AND t.action_id=x.id
	LEFT JOIN LATERAL (
		SELECT ev.run_id,ev.detail->'evidence_run_ids' AS ids,ev.detail->>'revision' AS revision,
		       count(*) OVER () AS matches
		FROM candy_monitor_events ev
		WHERE x.state='restored' AND ev.action_id=x.id AND ev.admin_id=x.admin_id
		  AND ev.policy_id=x.policy_id AND ev.account_id=x.account_id AND ev.kind='restored'
		  AND ev.created_at>=` + candyCutoff + ` AND ev.reason='threshold_met'
		  AND ev.detail->>'control_kind'=x.control_kind AND ev.detail->>'group_id'=x.group_id::text
		  AND ev.detail->>'target_group_id'=x.target_group_id::text
	) e ON true
	WHERE x.admin_id=$1 AND x.id=$2 AND x.policy_id=$3 AND x.account_id=$4 AND x.group_id=$5
	  AND x.state=$6 AND x.control_kind=$7 AND x.target_group_id=$8
	  AND ((x.state='removed' AND t.streak=$9 AND x.streak=t.streak AND t.decision=x.decision
	        AND t.last_attempt=t.last_valid AND t.last_sequence=t.sequence AND NOT t.manual_override)
	       OR (x.state='restored' AND x.restored_at IS NOT NULL AND e.matches=1))
)
SELECT i,m.id,m.sequence,m.streak,m.scheduled_for,m.finished_at,COALESCE(v.config->>'interval_seconds',''),er.upstream_model,q.model
FROM proof x CROSS JOIN generate_series(0,$9::int-1) i
JOIN candy_monitor_runs m ON m.id=CASE WHEN jsonb_typeof(x.ids->i)='number'
      AND (x.ids->>i) ~ '^[1-9][0-9]{0,15}$' AND (x.ids->i)<='9007199254740991'::jsonb
      THEN (x.ids->>i)::bigint END
 AND m.admin_id=x.admin_id AND m.policy_id=x.policy_id AND m.version::text=x.revision
 AND m.account_id=x.account_id AND m.group_id=x.group_id AND m.action_id=x.id AND m.origin='retest'
JOIN candy_monitor_revisions v ON v.policy_id=m.policy_id AND v.version=m.version
 AND v.config->>'failure_action'=x.control_kind AND COALESCE(v.config->>'target_group_id','0')=x.target_group_id::text
 AND v.config->>'group_id'=x.group_id::text AND ` + monitorRevisionRecoveryMode + `=$12
JOIN candy_evaluation_reports er ON er.id=m.report_id AND er.monitor_run_id=m.id
 AND er.account_id=m.account_id AND er.admin_id=m.admin_id
JOIN candy_evaluation_rounds q ON q.report_id=er.id AND q.number=1
WHERE CASE WHEN jsonb_typeof(x.ids)='array' THEN jsonb_array_length(x.ids)=$9 END
  AND (i<>$9-1 OR m.id::text=x.last_id)
  AND m.status='completed' AND m.finished_at>=` + candyCutoff + ` AND er.created_at>=` + candyCutoff + `
  AND m.scheduled_for>x.removed_at AND m.finished_at<=COALESCE(x.restored_at,NOW())
  AND m.started_at BETWEEN m.scheduled_for AND er.updated_at AND er.updated_at<=m.finished_at AND m.finished_at<m.window_end
  AND m.result->>'run_id'=m.id::text AND m.result->>'report_id'=er.id::text AND m.result->>'status'='completed'
  AND m.result->>'correct'='1' AND COALESCE(m.result->>'reason','')=''
  AND m.streak BETWEEN i+1 AND $9 AND (i<>$9-1 OR m.streak=$9)
  AND ((m.streak<$10 AND m.decision='none' AND m.reason='collecting')
    OR (m.streak=$10 AND m.decision='suggest_restore' AND m.reason='threshold_met'))
  AND er.status='completed' AND er.mode IN ('fixed','random') AND er.planned=1
  AND er.mode=v.config->>'mode' AND er.mode=m.result->>'mode' AND v.config->>'rounds'='1'
  AND er.model=v.config->>'model' AND er.effort=v.config->>'effort' AND er.effort=m.result->>'effort'
  AND q.called AND NOT q.dispatch_uncertain AND q.version=$11 AND q.kind=er.mode AND q.error_code=''
  AND ` + monitorQuestionMatchesKind + `
  AND q.status='correct' AND q.answer=q.expected::text AND q.effort=er.effort
  AND NOT EXISTS (SELECT 1 FROM candy_evaluation_rounds extra WHERE extra.report_id=er.id AND extra.number<>1)
ORDER BY i`

func (r monitorReader) loadRecoveryRuns(ctx context.Context, a *candy.MonitorAction) error {
	a.RecoveryRunIDs = nil
	if a.ControlKind != "pause" && a.ControlKind != "move" {
		return nil
	}
	threshold := (candy.MonitorConfig{RecoveryMode: a.RecoveryMode}).RecoveryThreshold()
	if a.RecoveryMode == "" || threshold < 1 || threshold > candy.ContinuousMaxThreshold {
		return nil
	}
	count := threshold
	switch a.State {
	case "removed":
		if !r.enabled || a.Streak < 1 || a.Streak > count {
			return nil
		}
		count = a.Streak
	case "restored":
		if a.RestoredAt == nil {
			return nil
		}
	default:
		return nil
	}
	rows, err := r.db.QueryContext(ctx, monitorRecoveryRunsSQL, r.adminID, a.ID, a.PolicyID, a.AccountID, a.GroupID,
		a.State, a.ControlKind, a.TargetGroupID, count, threshold, candy.Version, a.RecoveryMode)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]int64, 0, count)
	var next time.Time
	var lastSequence int64
	var lastStreak int
	var observed string
	for rows.Next() {
		var index, streak int
		var id, sequence int64
		var scheduled, finished time.Time
		var seconds, upstream, model string
		if err := rows.Scan(&index, &id, &sequence, &streak, &scheduled, &finished, &seconds, &upstream, &model); err != nil {
			return err
		}
		interval, err := strconv.Atoi(seconds)
		// A delayed restoration can retain a rolling window. Inside it the
		// recorded streak may repeat only once the threshold is reached.
		if err != nil || interval < 1 || interval > candy.ContinuousMaxInterval ||
			index != len(ids) || sequence < 1 || !candy.MatchesObservedModel(upstream, model) ||
			index > 0 && (id <= ids[index-1] || sequence != lastSequence+1 || streak != min(lastStreak+1, threshold) ||
				!scheduled.Equal(next) || observed != model) {
			return nil
		}
		next = continuousNextAfter(scheduled, finished, time.Duration(interval)*time.Second)
		if next.IsZero() {
			return nil
		}
		ids = append(ids, id)
		lastSequence, lastStreak, observed = sequence, streak, model
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// A missing, expired or foreign link invalidates the entire chain.
	if len(ids) == count {
		a.RecoveryRunIDs = ids
	}
	return nil
}
