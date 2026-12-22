package repository

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

const candyTrendLimit = 10

// Reports for one account share an exclusive lease across both origins,
// and rounds in a report are serial. Use the indexed history order and
// round number. updated_at can change on cancellation or lease recovery.
// First find at most 10 *nonempty* reports, then select their newest 10
// actual rounds. A skipped job, an empty cancellation or the unsent end
// of a plan must not displace an older result. The account list's public
// membership generation and scheduling flag are enough to trigger a refresh.
// Only scores and manual activity depend on the requesting administrator.
const candyMonitorTrendSQL = `
WITH visible AS MATERIALIZED (
	SELECT a.id,array_position($2::bigint[],a.id) AS ordinal,
		EXISTS (SELECT 1 FROM candy_evaluation_reports b
		        WHERE b.account_id=a.id AND b.admin_id=$1 AND b.monitor_run_id IS NULL
		          AND b.status IN ('running','cancelling') AND b.lease_until>NOW()
		          AND (SELECT x.id FROM candy_monitor_runs x WHERE x.report_id=b.id LIMIT 1) IS NULL) AS manual_busy,
		COALESCE(v.generation,0)::text||':'||CASE WHEN a.schedulable THEN '1' ELSE '0' END AS control_version
	FROM accounts a JOIN users u ON u.id=$1
	LEFT JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=a.id
	WHERE a.id=ANY($2::bigint[]) AND ` + candyLiveOwners + `
)
SELECT a.id,a.manual_busy,a.control_version,COALESCE(z.status,''),COALESCE(z.run_status,''),
       COALESCE(z.run_reason,''),COALESCE(z.result_reason,''),COALESCE(z.upstream,''),COALESCE(z.observed,'')
FROM visible a LEFT JOIN LATERAL (
	WITH reports AS MATERIALIZED (
		SELECT r.id,r.created_at,r.status,r.planned,r.mode,r.upstream_model,r.effort,
			r.lease_until>NOW() AND (r.monitor_run_id IS NULL OR m.lease_until>NOW()) AS live,
			m.status AS run_status,m.reason AS run_reason,m.result_reason,m.consistent,m.independent
		FROM candy_evaluation_reports r
		LEFT JOIN LATERAL (
			SELECT x.id,x.status,x.lease_until,x.reason,left(x.result->>'reason',96) AS result_reason,
				COALESCE(x.result->>'status',x.status)=x.status
				AND COALESCE(x.result->>'report_id',r.id::text)=r.id::text
				AND COALESCE(x.result->>'run_id',x.id::text)=x.id::text AS consistent,
				-- Only legacy observations grade rounds independently. A scheduled
				-- random pair and a seconds-based check require a final verdict.
				r.planned>1 AND x.action_id IS NULL
				AND ((x.origin='once' AND x.sequence=0) OR
				     (x.origin='scheduled' AND x.sequence>0 AND (r.mode<>'random' OR r.planned<>2)))
				AND COALESCE(plan.config->>'interval_seconds','0')='0'
				AND plan.config->>'mode'=r.mode AND plan.config->>'rounds'=r.planned::text
				AND plan.config->>'model'=r.model AND plan.config->>'effort'=r.effort AS independent
			FROM candy_monitor_runs x JOIN candy_monitor_policies p ON p.id=x.policy_id AND p.admin_id=x.admin_id
			LEFT JOIN candy_monitor_revisions v ON v.policy_id=x.policy_id AND v.version=x.version
				AND x.status<>'completed' AND r.planned>1
			CROSS JOIN LATERAL (SELECT COALESCE(v.config,CASE WHEN p.version=x.version THEN p.config END) AS config) plan
			WHERE x.id=r.monitor_run_id AND x.report_id=r.id AND x.admin_id=r.admin_id AND x.account_id=r.account_id
			  AND (x.finished_at>=` + candyCutoff + ` OR (x.finished_at IS NULL AND x.status IN ('running','cancelling')))
			LIMIT 1
		) m ON true
		WHERE r.account_id=a.id AND r.admin_id=$1 AND r.created_at>=` + candyCutoff + `
		  AND CASE WHEN r.monitor_run_id IS NULL THEN (
		          SELECT 1 FROM candy_monitor_runs x WHERE x.report_id=r.id LIMIT 1) IS NULL
		      ELSE m.id IS NOT NULL END
		  AND (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=r.id AND q.number<=r.planned LIMIT 1) IS NOT NULL
		ORDER BY r.created_at DESC,r.id DESC LIMIT $4
	)
	SELECT r.created_at,r.id,q.number,r.run_status,r.run_reason,r.result_reason,
		CASE WHEN r.run_status IS NOT NULL THEN r.upstream_model END AS upstream,
		CASE WHEN r.run_status IS NOT NULL THEN q.model END AS observed,
		CASE
		  WHEN q.status='running' AND r.live THEN 'running'
		  WHEN q.dispatch_uncertain THEN 'uncertain'
		  WHEN q.status='running' THEN CASE WHEN r.status IN ('cancelling','cancelled')
		      OR r.run_status IN ('cancelling','cancelled') THEN 'cancelled' ELSE 'failed' END
		  WHEN q.status IN ('failed','cancelled','ungradable') THEN q.status
		  WHEN q.status IN ('correct','incorrect') AND q.called AND q.error_code='' AND q.version=$3
		    AND (q.kind='fixed')=(r.mode='fixed' OR (r.mode='mixed' AND q.number=1))
		    AND (q.answer=q.expected::text)=(q.status='correct')
		    AND CASE
		      WHEN r.run_status IS NULL THEN TRUE
		      WHEN r.consistent IS NOT TRUE OR q.effort<>r.effort THEN FALSE
		      WHEN r.run_status='completed' THEN r.status='completed'
		      WHEN r.independent IS NOT TRUE THEN FALSE
		      WHEN r.run_status IN ('running','cancelling') THEN TRUE
		      WHEN r.run_status IN ('failed','expired','cancelled') AND q.number<r.planned THEN
		        r.status IN ('expired','cancelled') OR EXISTS (
		          SELECT 1 FROM candy_evaluation_rounds tail WHERE tail.report_id=r.id
		            AND tail.number BETWEEN q.number+1 AND r.planned
		            AND (tail.status IN ('failed','cancelled') OR tail.dispatch_uncertain))
		      ELSE FALSE
		    END
		    THEN q.status
		  ELSE 'unverified'
		END AS status
	FROM reports r CROSS JOIN LATERAL (
		SELECT number,kind,status,version,called,dispatch_uncertain,error_code,model,effort,answer,expected
		FROM candy_evaluation_rounds WHERE report_id=r.id AND number<=r.planned
		ORDER BY number DESC LIMIT $4
	) q
	ORDER BY r.created_at DESC,r.id DESC,q.number DESC LIMIT $4
) z ON true
ORDER BY a.ordinal,z.created_at,z.id,z.number`

// Keep the immutable run's evidence verdict separate from the current
// policy, membership and action. A new owner, revision, pause or restoration
// cannot retroactively validate an untrusted answer.
type candyTrendPoint struct {
	status, runStatus, runReason, resultReason, upstream, observed string
}

func (p candyTrendPoint) outcome() string {
	switch p.status {
	case "running", "failed", "cancelled", "uncertain", "ungradable":
		return p.status
	case "correct", "incorrect":
		if p.runStatus == "" {
			return p.status
		}
		if !candy.MatchesObservedModel(p.upstream, p.observed) {
			return "unverified"
		}
		switch p.runStatus {
		case "completed":
			if monitorResultWarning(p.runReason) == "" && monitorResultWarning(p.resultReason) == "" {
				return p.status
			}
		case "running", "cancelling", "cancelled":
			// A later cancellation does not discard previously graded
			// rounds in a multi-round observation.
			if retainedTrendReason(p.runReason) && retainedTrendReason(p.resultReason) {
				return p.status
			}
		case "failed", "expired":
			// SQL limits this path to a verified earlier round of a multi-round
			// observation. A rejection or unknown reason still invalidates it.
			if interruptedObservation(p.runReason) && (p.resultReason == "" || interruptedObservation(p.resultReason)) {
				return p.status
			}
		}
	}
	return "unverified"
}

func interruptedObservation(reason string) bool {
	switch reason {
	case "failed", "incomplete", "interrupted", "lease_expired", "dispatch_uncertain", "account_busy", "account_unavailable",
		"timeout", "transport_error", "upstream_error", "rate_limited":
		return true
	default:
		return false
	}
}

func retainedTrendReason(reason string) bool {
	switch reason {
	case "cancelled", "paused", "disabled", "emergency_stop", "config_changed", "authorization_revoked", "authorization_expired":
		return true
	default:
		return monitorResultWarning(reason) == ""
	}
}

func (r monitorReader) trends(ctx context.Context, ids []int64) (any, error) {
	if r.adminID <= 0 || candy.MonitorRunID(ctx) != 0 {
		return nil, candy.ErrNotFound
	}
	if len(ids) == 0 || len(ids) > 100 {
		return nil, candy.ErrInvalid
	}
	for _, id := range ids {
		if id <= 0 || id > 1<<53-1 {
			return nil, candy.ErrInvalid
		}
	}
	rows, err := r.db.QueryContext(ctx, candyMonitorTrendSQL, r.adminID, pq.Array(ids), candy.Version, candyTrendLimit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	page := &candy.MonitorTrendPage{AsOf: r.now, Enabled: r.enabled, Items: make([]candy.MonitorTrend, 0, len(ids))}
	for rows.Next() {
		var item candy.MonitorTrend
		var p candyTrendPoint
		if err := rows.Scan(&item.AccountID, &item.ManualBusy, &item.ControlVersion, &p.status,
			&p.runStatus, &p.runReason, &p.resultReason, &p.upstream, &p.observed); err != nil {
			return nil, err
		}
		if len(page.Items) == 0 || page.Items[len(page.Items)-1].AccountID != item.AccountID {
			item.RecentRounds = []string{}
			page.Items = append(page.Items, item)
		}
		if p.status != "" {
			current := &page.Items[len(page.Items)-1]
			current.RecentRounds = append(current.RecentRounds, p.outcome())
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return page, nil
}
