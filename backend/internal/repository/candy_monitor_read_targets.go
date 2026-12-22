package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

const monitorReadContinuous = `(COALESCE((p.config->>'interval_seconds')::int,0)>0)`

// A slow response can occupy a later schedule slot. Look up the actual
// first cycle by primary key, never by scanning a target's run history.
// Guard the cast inside CASE so a bad evidence ID cannot break a whole page.
const monitorFirstScheduledFor = `CASE WHEN ` + monitorReadContinuous + ` THEN
	CASE WHEN t.streak=1 THEN rv.scheduled_for ELSE (
		SELECT f.scheduled_for FROM candy_monitor_runs f
		WHERE f.id=CASE WHEN jsonb_typeof(t.evidence#>'{run_ids,0}')='number'
		        AND (t.evidence#>>'{run_ids,0}') ~ '^[1-9][0-9]{0,18}$'
		        AND (t.evidence#>'{run_ids,0}')<='9223372036854775807'::jsonb
		    THEN (t.evidence#>>'{run_ids,0}')::bigint END
		  AND f.admin_id=rv.admin_id AND f.policy_id=rv.policy_id AND f.version=rv.version
		  AND f.account_id=rv.account_id AND f.group_id=rv.group_id AND f.origin=rv.origin
		  AND f.action_id IS NOT DISTINCT FROM rv.action_id AND f.sequence=rv.sequence-(t.streak-1)
		  AND f.status='completed' AND f.started_at>=f.scheduled_for AND f.finished_at>=f.started_at
		  AND f.finished_at<f.window_end AND f.finished_at<rv.scheduled_for
		  AND f.result->>'run_id'=f.id::text AND f.result->>'report_id'=f.report_id::text
	) END END`

// Used by policy, account, run and action views. The private evidence never
// becomes part of a response. Legacy evidence and continuous runs have
// different scopes, thresholds and validity windows.
const monitorProofFields = `jsonb_build_object(
	       'evidence',CASE WHEN NOT ` + monitorReadContinuous + ` THEN t.evidence END,
	       'continuous',CASE WHEN ` + monitorReadContinuous + ` THEN t.evidence END,
	       'run_id',rv.id,'report_id',ev.id,'scheduled_for',rv.scheduled_for,
	       'first_scheduled_for',` + monitorFirstScheduledFor + `,
	       'admin_id',rv.admin_id,'origin',rv.origin,'finished_at',rv.finished_at,
	       'decision',t.decision,'streak',t.streak,'sequence',t.last_sequence,
	       'config',p.config,'version',p.version,'mode',p.run_mode,'upstream',t.upstream_model,
	       'account_generation',t.account_generation,'group_generation',t.group_generation,
	       'action_id',t.action_id,'removed_at',act.removed_at)`

const monitorReadMembershipJoin = `
	LEFT JOIN groups g ON g.id=p.group_id AND g.deleted_at IS NULL
	LEFT JOIN account_groups ag ON ag.account_id=a.id AND ag.group_id=g.id
	LEFT JOIN candy_monitor_membership_versions av ON av.kind='account' AND av.object_id=t.account_id
	LEFT JOIN candy_monitor_membership_versions gv ON gv.kind='group' AND gv.object_id=p.group_id
	LEFT JOIN candy_monitor_membership_guards h ON h.owner_id=p.id AND h.account_id=t.account_id AND h.group_id=p.group_id
`

// A different account joining a watched group must not reset this account's
// streak. Check its own generation and the live source/destination instead.
const monitorSameGeneration = `NOT t.manual_override AND ` + continuousAccountTypeSQL + `
         AND t.account_generation=COALESCE(av.generation,0)
         AND (` + monitorReadContinuous + ` OR t.group_generation=COALESCE(gv.generation,0))`

const monitorControlBinding = `act.control_kind=p.config->>'failure_action'
         AND act.target_group_id=COALESCE((p.config->>'target_group_id')::bigint,0)
         AND act.account_generation=t.account_generation
         AND ((act.control_kind='pause' AND NOT a.schedulable AND (p.group_id=0 OR ag.account_id IS NOT NULL))
              OR (act.control_kind='move' AND p.group_id>0 AND ag.account_id IS NULL AND EXISTS (
                  SELECT 1 FROM account_groups dest JOIN groups dg ON dg.id=dest.group_id AND dg.deleted_at IS NULL
                  WHERE dest.account_id=a.id AND dest.group_id=act.target_group_id)))`

// Both read projections check candy-v1 rounds against the table in
// candy.Fixed(). A mislabeled table is never live evidence for either mode.
const monitorQuestionMatchesKind = `((q.kind='fixed')=(q.numbers='{7,9,8,7,6,4}'::smallint[]))`

// Share the exact current run and report identity checks with the run and
// action readers. A previous valid score may outlive a skipped cycle for
// display, but only the latest attempt can contribute a live recommendation.
const monitorCurrentEvidence = `t.sequence=t.last_sequence AND t.last_sequence=rv.sequence
         AND t.last_attempt->>'run_id'=rv.id::text
         AND rv.decision=t.decision AND rv.streak=t.streak AND ev.id IS NOT NULL
         AND (t.last_valid->>'expires_at')::timestamptz>NOW()
         AND CASE WHEN ` + monitorReadContinuous + ` THEN
            t.last_attempt=t.last_valid AND t.last_valid=rv.result AND t.last_valid->>'report_id'=ev.id::text
            AND rv.result->>'mode'=ev.mode AND rv.result->>'effort'=ev.effort
            AND ev.mode IN ('fixed','random') AND ev.planned=1
            AND (t.last_valid->>'expires_at')::timestamptz=rv.finished_at+make_interval(secs=>(p.config->>'interval_seconds')::int)
            AND rv.started_at BETWEEN rv.scheduled_for AND ev.updated_at AND ev.created_at>=rv.scheduled_for
            AND ev.created_at<rv.scheduled_for+make_interval(secs=>(p.config->>'interval_seconds')::int)
            AND ev.updated_at BETWEEN ev.created_at AND rv.finished_at AND rv.finished_at<rv.window_end
            AND EXISTS (SELECT 1 FROM candy_monitor_revisions v WHERE v.policy_id=p.id AND v.version=p.version
                AND v.config=p.config AND v.run_mode=p.run_mode
                AND (rv.origin<>'retest' OR ` + monitorRevisionRecoveryMode + `<>'manual'))
            AND EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=ev.id AND q.number=1
                AND q.called AND NOT q.dispatch_uncertain AND q.error_code='' AND q.kind=ev.mode AND ` + monitorQuestionMatchesKind + `
                AND q.version='` + candy.Version + `'
                AND q.model=t.evidence->>'observed_model' AND q.effort=ev.effort
                AND q.status=CASE WHEN t.action_id IS NULL THEN 'incorrect' ELSE 'correct' END)
            AND NOT EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=ev.id AND q.number<>1)
            AND ((rv.origin='scheduled' AND t.action_id IS NULL AND (p.group_id=0 OR ag.account_id IS NOT NULL))
                 OR (rv.origin='retest' AND act.state='removed' AND act.sync='synced'
                     AND act.retest_until>NOW() AND act.auto_restore_until>NOW()
                     AND act.decision=t.decision AND act.streak=t.streak AND ` + monitorControlBinding + `))
         ELSE t.evidence->'scope'->>'revision'=p.version::text
         AND t.evidence->'scope'->>'account_id'=t.account_id::text AND t.evidence->'scope'->>'group_id'=p.group_id::text
         AND t.evidence->'scope'->>'policy_id'=p.id::text AND t.evidence->'scope'->>'origin'=rv.origin
         AND (t.evidence->'scope'->>'action_id') IS NOT DISTINCT FROM t.action_id::text
         AND t.evidence->'scope'->>'upstream_model'=t.upstream_model
         AND t.evidence->'scope'->>'model'=p.config->>'model' AND t.evidence->'scope'->>'effort'=p.config->>'effort'
         AND t.evidence->'last_valid'->>'run_id'=rv.id::text AND t.evidence->'last_valid'->>'report_id'=ev.id::text
         AND t.evidence->>'decision'=t.decision AND t.evidence->>'streak'=t.streak::text
         AND rv.scheduled_for+interval '6 hours'>NOW()
         AND (p.removal_until IS NULL OR p.removal_until>NOW())
         AND ((rv.origin='scheduled' AND t.action_id IS NULL AND ag.account_id IS NOT NULL)
              OR (rv.origin='retest' AND ag.account_id IS NULL AND act.state='removed' AND act.sync='synced'
                  AND act.retest_until>NOW() AND act.decision=t.decision AND act.streak=t.streak
                  AND h.phase='removed' AND h.permit_xid IS NULL AND h.priority=act.original_priority AND h.created_at=act.original_created_at
                  AND h.account_generation=act.account_generation AND h.group_generation=act.group_generation
                  AND h.account_generation=av.generation AND h.group_generation=gv.generation)) END`

const monitorValidResultJoin = `
	LEFT JOIN candy_monitor_runs rv ON rv.id=(t.last_valid->>'run_id')::bigint
	 AND rv.policy_id=p.id AND rv.version=p.version AND rv.admin_id=$1
	 AND rv.group_id=p.group_id AND rv.account_id=a.id AND rv.origin<>'once' AND rv.status='completed'
	 AND rv.finished_at>=` + candyCutoff + ` AND rv.action_id IS NOT DISTINCT FROM t.action_id
	LEFT JOIN candy_evaluation_reports ev ON ev.id=rv.report_id AND ev.account_id=a.id AND ev.admin_id=$1
	 AND ev.monitor_run_id=rv.id AND ev.model=p.config->>'model' AND ev.upstream_model=t.upstream_model
	 AND ev.effort=p.config->>'effort' AND ev.mode=p.config->>'mode' AND ev.planned=(p.config->>'rounds')::int
	 AND ev.created_at>=` + candyCutoff + ` AND ev.status='completed'`

// A pending or skipped run may have no report. Use its immutable config for
// the model and plan until report counters become available.
const monitorAttemptProjection = `COALESCE(r.attempt, ` + monitorRunProgress + `, CASE WHEN r.id IS NOT NULL THEN jsonb_build_object(
            'status',r.status,'reason',r.reason,'at',COALESCE(r.finished_at,r.started_at,r.scheduled_for),
            'model',r.config->>'model','upstream_model',r.upstream_model,'effort',r.config->>'effort',
            'mode',r.config->>'mode','planned',r.config->'rounds') END)`

// An immediate observation belongs to the account, independently of which
// policy currently owns the scheduled/retest row. It can also outlive an
// edit that removes the target. Read only the latest owned run per account
// and keep its counters and identifiers separate from scheduled evidence.
const monitorOnceAttempts = `
	SELECT a.id AS account_id,r.id AS run_id,er.id AS report_id,r.reason,` + monitorAttemptProjection + ` AS attempt
	FROM accounts a
	CROSS JOIN LATERAL (
		SELECT o.id,o.admin_id,o.account_id,o.report_id,o.status,o.reason,o.started_at,o.scheduled_for,o.finished_at,
		       o.result AS attempt,COALESCE(v.config,CASE WHEN o.version=p.version THEN p.config END) AS config,
		       CASE WHEN o.version=p.version THEN t.upstream_model END AS upstream_model
		FROM candy_monitor_runs o
		JOIN candy_monitor_policies p ON p.id=o.policy_id AND p.admin_id=o.admin_id
		LEFT JOIN candy_monitor_revisions v ON v.policy_id=o.policy_id AND v.version=o.version
		LEFT JOIN candy_monitor_targets t ON t.policy_id=o.policy_id AND t.account_id=o.account_id
		WHERE o.admin_id=$1 AND o.account_id=a.id AND o.origin='once'
		  AND (o.finished_at IS NULL OR o.finished_at>=` + candyCutoff + `)
		ORDER BY o.id DESC LIMIT 1
	) r
	` + monitorRunReportJoin + `
	WHERE $3 AND a.id=ANY($2::bigint[]) AND a.deleted_at IS NULL`

// Keep a single policy/group/model context in an account row. A pending
// disposition takes precedence over a more recent unrelated observation.
// $3 selects a page of accounts (one row each) or policies (all targets).
// A removal grant suspends the policy at expiry. Mirror the claim deadline
// even if the maintenance worker has not yet cleared the stored next_due.
const monitorTargetsSQL = `
WITH candidates AS (
	SELECT p.id AS policy_id,p.name AS policy_name,p.group_id,p.config,` + monitorPolicyState + ` AS state,
	       p.expires_at,p.removal_until,checked.grant_valid,t.manual_override,
	       t.account_id,COALESCE(a.name,'') AS account_name,t.upstream_model,t.next_due,
	       CASE WHEN t.rate_limit_until>NOW() AND r.status='failed' AND r.reason='rate_limited'
	                 AND r.version=p.version AND r.sequence=t.sequence AND r.sequence=t.last_sequence
	                 AND r.action_id IS NOT DISTINCT FROM t.action_id AND r.result=t.last_attempt
	                 AND r.result->>'upstream_model'=t.upstream_model AND r.finished_at<=NOW() AND r.finished_at<r.window_end
	            THEN t.rate_limit_until END AS rate_limit_until,
	       CASE WHEN t.rate_limit_until>NOW() AND p.state='enabled' AND $4 AND NOT t.manual_override
	            THEN ` + candyNewerObservationSQL + ` END AS available,
	       t.decision,t.streak,t.reason AS target_reason,
	       CASE WHEN act.state='removed' AND NOT checked.grant_valid THEN 'conflict'
	            ELSE COALESCE(act.state,'unchanged') END AS membership,
	       -- A closed action is historical. The pointer is cleared on restore
	       -- or takeover, but the displayed last disposition still has an ID.
	       CASE WHEN act.id=t.action_id AND act.state IN ('removed','conflict') THEN act.id
	            WHEN t.action_id IS NULL AND act.state IN ('restored','taken_over') THEN act.id END AS action_id,
	       COALESCE(act.control_kind,'') AS control_kind,COALESCE(act.target_group_id,0) AS target_group_id,
	       COALESCE(act.sync,'') AS sync,act.retest_until,act.retained_group_ids,
	       CASE WHEN ($3 AND t.action_id IS NULL) OR a.id IS NULL THEN '{}'::bigint[] ELSE ARRAY (
	            SELECT b.group_id FROM account_groups b JOIN groups g ON g.id=b.group_id AND g.deleted_at IS NULL
	            WHERE b.account_id=a.id AND (b.group_id<>p.group_id OR act.control_kind='pause') ORDER BY b.group_id) END AS remaining,
	       a.id IS NOT NULL AND (p.group_id=0 OR g.id IS NOT NULL) AND
	           CASE WHEN act.state='conflict' THEN FALSE
	                WHEN act.state='removed' THEN t.action_id IS NOT NULL AND act.id=t.action_id
	                     AND CASE WHEN ` + monitorReadContinuous + ` THEN ` + monitorControlBinding + `
	                              ELSE ag.account_id IS NULL END
	                ELSE t.action_id IS NULL AND (p.group_id=0 OR ag.account_id IS NOT NULL) END AS same_binding,
	       ` + monitorSameGeneration + ` AS same_version,
	       r.id,r.admin_id,r.report_id,r.status,r.reason,r.started_at,r.scheduled_for,r.finished_at,
	       CASE WHEN r.origin='scheduled' AND r.action_id IS NULL THEN r.origin
	            WHEN r.origin='retest' AND r.action_id=act.id THEN r.origin END AS attempt_origin,
	       CASE WHEN r.id IS NOT NULL AND r.status NOT IN ('pending','running','cancelling')
	            THEN t.last_attempt END AS attempt,
	       CASE WHEN ev.id IS NOT NULL THEN t.last_valid END AS valid,ev.id AS valid_report,
	       rv.id AS valid_run,rv.reason AS valid_reason,
	       LEAST(p.expires_at,act.retest_until,(t.last_valid->>'expires_at')::timestamptz,
	             CASE WHEN ` + monitorReadContinuous + `
	                  THEN rv.finished_at+make_interval(secs=>(p.config->>'interval_seconds')::int)
	                  ELSE rv.scheduled_for+make_interval(mins=>(p.config->>'interval_minutes')::int) END) AS valid_until,
	       (` + monitorReadContinuous + ` OR t.evidence->'scope'->>'version'=$5::text)
	           AND ` + monitorCurrentEvidence + ` AS current_evidence,
	       CASE WHEN t.streak BETWEEN 1 AND 100 THEN ` + monitorProofFields + ` END AS proof
	FROM candy_monitor_targets t
	JOIN candy_monitor_policies p ON p.id=t.policy_id AND p.admin_id=$1 AND p.deleted_at IS NULL
	CROSS JOIN (SELECT NOW() AS as_of) limit_clock
	` + monitorReadGrantJoin + `
	LEFT JOIN accounts a ON a.id=t.account_id AND a.deleted_at IS NULL
	` + monitorReadMembershipJoin + `
	LEFT JOIN LATERAL (
		SELECT x.id,x.state,x.sync,x.control_kind,x.target_group_id,x.retest_until,x.auto_restore_until,
		       x.retained_group_ids,x.decision,x.streak,x.removed_at,
		       x.original_priority,x.original_created_at,x.account_generation,x.group_generation
		FROM candy_monitor_actions x
		WHERE x.admin_id=$1 AND x.policy_id=p.id AND x.account_id=t.account_id AND x.group_id=p.group_id
		  AND (t.action_id IS NULL OR x.id=t.action_id)
		ORDER BY x.id DESC LIMIT 1
	) act ON TRUE
	LEFT JOIN LATERAL (
		SELECT live.id FROM candy_monitor_runs live
		WHERE live.policy_id=p.id AND live.account_id=a.id AND live.group_id=p.group_id AND live.admin_id=$1
		  AND live.version=p.version AND live.origin<>'once' AND live.status IN ('pending','running','cancelling')
		  AND live.sequence>t.last_sequence
		ORDER BY live.sequence DESC,live.id DESC LIMIT 1
	) pending ON TRUE
	LEFT JOIN candy_monitor_runs r ON r.id=COALESCE(pending.id,(t.last_attempt->>'run_id')::bigint)
	 AND r.policy_id=p.id AND r.account_id=a.id AND r.group_id=p.group_id AND r.admin_id=$1 AND r.origin<>'once'
	 AND (r.version=p.version OR p.state IN ('paused','expired'))
	 AND (r.finished_at IS NULL OR r.finished_at>=` + candyCutoff + `)
	` + monitorValidResultJoin + `
	WHERE ($3::boolean AND a.id=ANY($2::bigint[])) OR (NOT $3 AND p.id=ANY($2::bigint[]))
), projected AS (
	SELECT c.*,same_binding AND same_version AND grant_valid AS eligible,
	       $4::boolean AND grant_valid AND state='enabled' AND expires_at>NOW() AND same_binding AND same_version
	          AND (membership<>'removed' OR (retest_until>NOW()
	              AND (control_kind='' OR (sync='synced' AND remaining=retained_group_ids)))) AS active,
	       valid IS NOT NULL AND valid_until>NOW() AND current_evidence
	          AND (membership<>'removed' OR remaining=retained_group_ids) AS fresh
	FROM candidates c
), ranked AS (
	SELECT s.*,count(*) OVER w AS policy_count,
	       row_number() OVER (PARTITION BY account_id ORDER BY
	          CASE WHEN membership IN ('removed','conflict') THEN 0
	               WHEN sync NOT IN ('','synced') THEN 1
	               WHEN active AND fresh AND decision IN ('suggest_removal','suggest_restore') THEN 2
	               WHEN status IN ('pending','running','cancelling') THEN 3
	               ELSE 4 END,
	          COALESCE(finished_at,started_at,scheduled_for) DESC NULLS LAST,policy_id DESC) AS position
	FROM projected s WINDOW w AS (PARTITION BY account_id)
)
SELECT COALESCE(r.account_id,o.account_id),COALESCE(r.policy_id,0),COALESCE(r.policy_name,''),COALESCE(r.state,''),
       COALESCE(r.group_id,0),COALESCE(r.policy_count,0),COALESCE(r.account_name,''),COALESCE(r.upstream_model,''),
       CASE WHEN $3 THEN '{}'::bigint[] ELSE r.remaining END,
       COALESCE(r.membership,'unchanged'),COALESCE(r.sync,''),COALESCE(r.control_kind,''),COALESCE(r.target_group_id,0),
       COALESCE(r.eligible,FALSE),
       CASE WHEN r.active AND r.next_due<r.expires_at AND (r.membership<>'removed' OR r.next_due<r.retest_until)
            AND (r.removal_until IS NULL OR (r.removal_until>NOW() AND r.next_due<r.removal_until))
            THEN r.next_due END,
       CASE WHEN r.active AND r.fresh THEN r.decision ELSE 'none' END,
       CASE WHEN r.active AND r.fresh THEN r.streak ELSE 0 END,
       CASE WHEN NOT r.grant_valid THEN 'authorization_revoked'
            WHEN r.manual_override THEN 'manual_override'
            WHEN NOT r.same_binding THEN 'membership_changed'
            WHEN NOT r.same_version THEN 'config_changed'
            WHEN r.valid IS NOT NULL AND r.valid_until<=NOW() AND r.target_reason IN ('','collecting','threshold_met') THEN 'expired'
            WHEN r.streak>0 AND NOT COALESCE(r.active AND r.fresh,FALSE) THEN 'invalidated'
            ELSE COALESCE(r.target_reason,'') END,
       ` + monitorAttemptProjection + `,
       COALESCE(r.id,0),COALESCE(er.id::text,''),COALESCE(r.reason,''),
       CASE WHEN r.eligible THEN r.valid END,COALESCE(r.valid_run,0),COALESCE(r.valid_report::text,''),
       COALESCE(r.valid_reason,''),r.valid_until,
       CASE WHEN r.active AND r.fresh THEN r.proof END,
       o.attempt,COALESCE(o.run_id,0),COALESCE(o.report_id::text,''),COALESCE(o.reason,''),
       CASE WHEN r.action_id BETWEEN 1 AND 9007199254740991 THEN r.action_id ELSE 0 END,
       CASE WHEN r.report_id IS NULL OR er.id IS NOT NULL THEN COALESCE(r.attempt_origin,'') ELSE '' END,
       CASE WHEN r.active AND NOT r.manual_override THEN r.rate_limit_until END,
       r.finished_at,r.config->'interval_seconds',r.available,
       CASE WHEN r.rate_limit_until IS NOT NULL THEN NOW() END,
       CASE WHEN r.rate_limit_until IS NOT NULL THEN
            LEAST(r.expires_at,r.removal_until,CASE WHEN r.membership='removed' THEN r.retest_until END) END
FROM ranked r
` + monitorRunReportJoin + `
FULL JOIN (` + monitorOnceAttempts + `) o ON o.account_id=r.account_id
WHERE NOT $3 OR r.position=1 OR r.account_id IS NULL
ORDER BY r.policy_id,r.account_id`

type monitorTargetRow struct {
	candy.MonitorTarget
	policyID, groupID int64
	policyName        string
	policyState       string
	policyCount       int
	onceAttempt       *candy.MonitorResult
}

func (r monitorReader) targets(ctx context.Context, ids []int64, byAccount bool, consume func(monitorTargetRow)) error {
	rows, err := r.db.QueryContext(ctx, monitorTargetsSQL, r.adminID, pq.Array(ids), byAccount, r.enabled, candy.Version, service.AdminComplianceVersion)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row monitorTargetRow
		var attempt, valid, proof, once []byte
		var runID, validRunID, onceID int64
		var reportID, validReportID, onceReportID string
		var runReason, validReason, onceReason string
		var validUntil *time.Time
		var wait, finished, asOf, expires *time.Time
		var available sql.NullTime
		var interval []byte
		var seconds int
		err := rows.Scan(&row.AccountID, &row.policyID, &row.policyName, &row.policyState, &row.groupID, &row.policyCount, &row.Name, &row.UpstreamModel,
			pq.Array(&row.RemainingGroupIDs), &row.Membership, &row.Sync, &row.ControlKind, &row.TargetGroupID, &row.Eligible, &row.NextDue, &row.Decision,
			&row.Streak, &row.Reason, &attempt, &runID, &reportID, &runReason,
			&valid, &validRunID, &validReportID, &validReason, &validUntil, &proof,
			&once, &onceID, &onceReportID, &onceReason, &row.ActionID, &row.LastAttemptOrigin, &wait, &finished, &interval,
			&available, &asOf, &expires)
		if err != nil {
			return err
		}
		if row.LastAttempt, err = scanMonitorResult(attempt, runID, reportID, runReason); err != nil {
			return err
		}
		if wait != nil && row.NextDue != nil && finished != nil && row.LastAttempt != nil && asOf != nil &&
			verifiedCandyWait(row.LastAttempt.RateLimit, *finished, *wait) && json.Unmarshal(interval, &seconds) == nil &&
			seconds > 0 && seconds <= candy.ContinuousMaxInterval {
			until := candyWaitBoundary(row.LastAttempt.RateLimit, wait.UTC(), available)
			next := candyLimitTick(*row.NextDue, until, seconds)
			if expires != nil && !next.Before(*expires) {
				row.NextDue = nil
			} else {
				row.NextDue = &next
				if until.After(*asOf) {
					row.WaitUntil = &until
				}
			}
		}
		if row.onceAttempt, err = scanMonitorResult(once, onceID, onceReportID, onceReason); err != nil {
			return err
		}
		if row.LastValid, err = scanMonitorResult(valid, validRunID, validReportID, validReason); err != nil {
			return err
		}
		if row.LastValid != nil {
			row.LastValid.ExpiresAt = validUntil
		}
		if row.Streak != 0 || row.Decision != candy.DecisionNone {
			var p monitorReadProof
			if len(proof) == 0 || json.Unmarshal(proof, &p) != nil ||
				!p.current(r.now, row.policyID, row.AccountID, row.groupID, row.Decision, row.Streak) ||
				!p.matchesReport(runID, reportID) {
				row.Decision, row.Streak, row.Reason = candy.DecisionNone, 0, "invalidated"
			}
		}
		consume(row)
	}
	return rows.Err()
}

func (r monitorReader) summaries(ctx context.Context, ids []int64) (any, error) {
	manual, err := candyManualSummaries(ctx, r.db, r.adminID, ids)
	if err != nil {
		return nil, err
	}
	result := &candy.MonitorSummaries{AsOf: r.now, Enabled: r.enabled, Items: make([]candy.MonitorSummary, 0, len(manual))}
	items := make(map[int64]*candy.MonitorSummary, len(manual))
	for _, id := range ids {
		m, ok := manual[id]
		if !ok || items[id] != nil {
			continue
		}
		result.Items = append(result.Items, candy.MonitorSummary{
			AccountID: id, ManualAttempt: monitorResult(m.LastAttempt), ManualValid: monitorResult(m.LastValid),
			Membership: "unchanged", Decision: candy.DecisionNone,
		})
		items[id] = &result.Items[len(result.Items)-1]
	}
	if len(items) == 0 {
		return result, nil
	}
	err = r.targets(ctx, ids, true, func(t monitorTargetRow) {
		if s := items[t.AccountID]; s != nil {
			s.PolicyID, s.PolicyName, s.GroupID, s.PolicyCount = t.policyID, t.policyName, t.groupID, t.policyCount
			s.PolicyState, s.OnceAttempt = t.policyState, t.onceAttempt
			s.LastAttempt, s.LastValid, s.NextDue = t.LastAttempt, t.LastValid, t.NextDue
			s.Decision, s.Streak, s.Reason = t.Decision, t.Streak, t.Reason
			s.Membership, s.Sync = t.Membership, t.Sync
			s.ControlKind, s.TargetGroupID = t.ControlKind, t.TargetGroupID
		}
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
