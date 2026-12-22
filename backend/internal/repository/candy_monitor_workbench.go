package repository

import "github.com/Wei-Shaw/sub2api/internal/service/candy"

// PostgreSQL ILIKE uses backslash as its escape character. Only the two
// wildcards added here have pattern semantics, including for numeric names.
func monitorNamePattern(name string) string {
	if name == "" {
		return ""
	}
	return "%" + escapeLikePattern(name) + "%"
}

// These are list filters, never stored states. Add their fixed predicates
// only on demand so a normal refresh does not inspect all historical scores
// or cache confirmations just to count rows.
func monitorListSource(cmd candy.MonitorCommand, source string) (string, string) {
	switch {
	case cmd.Op == "policies" && cmd.Status == "inactive":
		// Use the same effective state as the response: expiry takes priority
		// over a revoked grant. Keep draft and paused distinct in the rows.
		return source + " AND " + monitorPolicyState + " IN ('draft','paused')", ""
	case cmd.Op == "runs" && cmd.Status == "abnormal":
		return source + " AND " + monitorAbnormalRun, ""
	case cmd.Op == "actions" && cmd.Status == "unresolved":
		// Same definition as Settings, restricted to visible dispositions.
		return source + " AND (x.state IN ('removed','conflict') OR x.sync<>'synced')", ""
	case cmd.Op == "actions" && cmd.Status == "sync_pending":
		// Only the same action's pending or timed-out cache rebuild matters.
		// A superseding change cannot make a historical action pending.
		return source + ` AND (x.sync IN ('pending','snapshot','timeout') OR
			(x.control_kind<>'' AND EXISTS (SELECT 1 FROM candy_monitor_control_sync s
			 WHERE s.account_id=x.account_id AND s.action_id=x.id AND s.confirmed_at IS NULL)))`, ""
	}
	return source, cmd.Status
}

// Both terminal writers persist result counters. A completed run may still
// be wrong, ungradable, or have its evidence rejected independently of the
// score (see monitorResultWarning). Require a full, linked, verified pass to
// exclude it. Missing fields must not make the predicate evaluate to NULL.
// Cancellation and in-flight work have their own explicit status filters.
const monitorGradedReasons = `('','collecting','threshold_met','score_reset','observation_only')`
const monitorAbnormalRun = `(r.status IN ('failed','expired','skipped') OR
	(r.status='completed' AND (
		er.id IS NOT NULL AND er.status='completed' AND er.planned>0
		AND r.reason IN ` + monitorGradedReasons + `
		AND COALESCE(r.result->>'reason','') IN ` + monitorGradedReasons + `
		AND r.result @> '{"status":"completed","incorrect":0,"failed":0,"cancelled":0,"ungradable":0,"dispatch_uncertain":0}'
		AND r.result->'planned'=to_jsonb(er.planned) AND r.result->'calls'=r.result->'planned'
		AND r.result->'scored'=r.result->'planned' AND r.result->'correct'=r.result->'planned'
	) IS NOT TRUE))`

// A retest has an explicit parent. The scheduled failures preceding an
// action are linked in the opposite direction by the indexed evidence array.
// Evaluate only for selected rows, not the total or unrelated observations.
// Never guess a parent when two dispositions claim the same run.
const monitorRunActionScope = `x.admin_id=r.admin_id AND x.policy_id=r.policy_id
	AND x.account_id=r.account_id AND x.group_id=r.group_id`

// Both the run's parent link and the action's ordered trigger list must
// resolve to the same unique owner. Retests can only be recovery evidence.
const monitorTriggerRun = `r.origin='scheduled' AND r.action_id IS NULL AND r.status='completed' AND r.finished_at IS NOT NULL`
const monitorTriggerAction = `(
	SELECT min(x.id) FROM candy_monitor_actions x
	WHERE x.evidence_run_ids @> ARRAY[r.id] AND ` + monitorRunActionScope + `
	HAVING count(*)=1)`

// Project all four fields from the same scoped row. Keep this as a single
// select-list expression so counts and skipped pages never resolve actions.
const monitorRunAction = `(
	SELECT json_build_object('action_id',x.id,'action_state',` + monitorActionState + `,
		'action_control_kind',x.control_kind,'action_sync',x.sync)
	FROM candy_monitor_actions x
	WHERE ` + monitorRunActionScope + ` AND x.id BETWEEN 1 AND 9007199254740991
	  AND x.id=CASE WHEN r.origin='retest' THEN r.action_id
                    WHEN ` + monitorTriggerRun + ` THEN ` + monitorTriggerAction + ` END)`
