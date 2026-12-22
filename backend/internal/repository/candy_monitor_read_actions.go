package repository

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// A revoked owner cannot release a guard. Another live administrator can
// find an open disposition for takeover, but never gets the former owner's
// policy name, evidence, retest authorizations, events or private reports.
const monitorActionState = `CASE WHEN x.admin_id<>$1 OR (x.state='removed' AND
	(NOT checked.grant_valid OR p.group_id IS DISTINCT FROM x.group_id))
	THEN 'conflict' ELSE x.state END`
const monitorActionSource = `
	FROM candy_monitor_actions x
	LEFT JOIN candy_monitor_policies p ON p.id=x.policy_id AND p.admin_id=x.admin_id
	    AND (p.group_id=x.group_id OR x.state IN ('restored','taken_over'))
	` + monitorReadGrantJoin + `
	LEFT JOIN users u ON u.id=x.admin_id AND u.role='admin' AND u.status='active' AND u.deleted_at IS NULL
	LEFT JOIN accounts a ON a.id=x.account_id AND a.deleted_at IS NULL
	LEFT JOIN groups sg ON sg.id=x.group_id AND sg.deleted_at IS NULL
	LEFT JOIN groups tg ON tg.id=x.target_group_id AND tg.deleted_at IS NULL
	WHERE (x.admin_id=$1 OR (x.state IN ('removed','conflict') AND u.id IS NULL))
	  AND ($2::bigint=0 OR x.id=$2) AND ($3::bigint=0 OR x.account_id=$3)
	  AND ($4::bigint=0 OR x.group_id=$4) AND ($5::bigint=0 OR x.policy_id=$5)
	  AND ($7::text='' OR ` + monitorActionState + `=$7)
	  AND ($8::text='' OR a.name ILIKE $8) AND ($9::text='' OR sg.name ILIKE $9)
	  AND ($10::text='' OR (x.admin_id=$1 AND x.policy_name ILIKE $10))`

// Both callers supply an owner-scoped policy p and a live account a. This
// is a read projection. The writer locks capacity and replays all reports.
const monitorRecommendationProof = `
	SELECT ` + monitorProofFields + `
	FROM candy_monitor_targets t
	LEFT JOIN candy_monitor_actions act ON act.id=t.action_id AND act.admin_id=$1 AND act.policy_id=p.id
	     AND act.account_id=t.account_id AND act.group_id=p.group_id
	` + monitorReadMembershipJoin + monitorValidResultJoin + `
	WHERE t.policy_id=p.id AND t.account_id=a.id AND p.admin_id=$1 AND p.state='enabled' AND p.deleted_at IS NULL AND p.expires_at>NOW()
	  AND (g.id IS NOT NULL OR (p.group_id=0 AND ` + monitorReadContinuous + `)) AND ` + monitorSameGeneration + `
	  AND ` + monitorCurrentEvidence

const monitorLiveGroupIDs = `ARRAY(
	SELECT b.group_id FROM account_groups b JOIN groups g ON g.id=b.group_id AND g.deleted_at IS NULL
	WHERE b.account_id=a.id ORDER BY b.group_id)`

// Guard admission (x.sync) and the cache projection are independent. A later
// action on the account must not lend its confirmation to a historical one.
const monitorActionProjection = `CASE WHEN x.control_kind<>'' THEN COALESCE((
	SELECT CASE WHEN s.confirmed_at IS NOT NULL THEN 'confirmed'
	            WHEN s.started_at<NOW()-interval '30 seconds' THEN 'timeout'
	            ELSE 'pending' END
	FROM candy_monitor_control_sync s
	WHERE s.account_id=x.account_id AND s.action_id=x.id
), 'superseded') ELSE '' END`

// A takeover must not reveal even the existence of the original evidence.
// Apply the same ownership gate before both expansion and counting.
const monitorOwnedTriggerIDs = `CASE WHEN x.admin_id=$1 THEN x.evidence_run_ids ELSE '{}'::bigint[] END`

const monitorActionFields = `
	x.id,x.policy_id,CASE WHEN x.admin_id=$1 THEN x.policy_name ELSE '' END,
	x.account_id,x.group_id,x.version,` + monitorActionState + `,x.sync,x.control_kind,x.target_group_id,
	` + monitorActionProjection + `,
	CASE WHEN x.admin_id<>$1 THEN 'invalidated'
	     WHEN x.state IN ('removed','conflict') AND NOT checked.grant_valid THEN 'authorization_revoked'
	     ELSE x.reason END,
	x.original_priority,x.original_created_at,x.removed_at,x.restored_at,
	CASE WHEN x.admin_id=$1 AND checked.grant_valid THEN x.retest_until END,
	CASE WHEN x.admin_id=$1 AND checked.grant_valid THEN x.auto_restore_until END,
	CASE WHEN x.admin_id=$1 AND checked.grant_valid THEN x.decision ELSE 'none' END,
	CASE WHEN x.admin_id=$1 AND checked.grant_valid THEN x.streak ELSE 0 END,
	cardinality(` + monitorOwnedTriggerIDs + `),
	ARRAY(SELECT r.id FROM unnest(` + monitorOwnedTriggerIDs + `) WITH ORDINALITY e(id,position)
	      JOIN candy_monitor_runs r ON r.id=e.id AND r.admin_id=$1 AND r.account_id=a.id
	       AND r.group_id=x.group_id AND r.policy_id=x.policy_id AND r.finished_at>=` + candyCutoff + `
	      WHERE x.admin_id=$1 AND ` + monitorTriggerRun + ` AND x.id=` + monitorTriggerAction + `
	        AND EXISTS (SELECT 1 FROM candy_monitor_policies owner WHERE owner.id=x.policy_id AND owner.admin_id=$1)
	      GROUP BY r.id ORDER BY min(e.position)),
	x.retained_group_ids,
	` + monitorLiveGroupIDs + `,
	CASE WHEN x.admin_id=$1 AND checked.grant_valid AND x.state='removed' THEN (` + monitorRecommendationProof + ` AND act.id=x.id) END,
	COALESCE(a.name,''),COALESCE(sg.name,''),COALESCE(tg.name,''),
	CASE WHEN x.admin_id=$1 AND p.group_id=x.group_id AND p.deleted_at IS NULL THEN ` + monitorPolicyState + ` ELSE '' END,
	x.admin_id=$1 AND p.deleted_at IS NOT NULL,
	CASE WHEN x.admin_id=$1 AND x.control_kind='move' THEN x.target_added END,
	` + monitorActionRecoveryMode

func (r monitorReader) actions(ctx context.Context, cmd candy.MonitorCommand) (any, error) {
	page, err := monitorReadPage(ctx, r, cmd, monitorActionFields, monitorActionSource, "x.id DESC", func(row scannable, a *candy.MonitorAction) error {
		var data []byte
		var triggerCount int
		if err := row.Scan(&a.ID, &a.PolicyID, &a.PolicyName, &a.AccountID, &a.GroupID, &a.Version, &a.State, &a.Sync,
			&a.ControlKind, &a.TargetGroupID, &a.Projection, &a.Reason,
			&a.OriginalPriority, &a.OriginalCreatedAt, &a.RemovedAt, &a.RestoredAt, &a.RetestUntil, &a.AutoRestoreUntil,
			&a.Decision, &a.Streak, &triggerCount, pq.Array(&a.EvidenceRunIDs), pq.Array(&a.RetainedGroupIDs), pq.Array(&a.CurrentGroupIDs), &data,
			&a.AccountName, &a.GroupName, &a.TargetGroupName, &a.PolicyState, &a.PolicyDeleted, &a.TargetAdded, &a.RecoveryMode); err != nil {
			return err
		}
		// A chain may straddle the retention cutoff. Keep its verified links
		// without exposing withheld IDs or the size of the original chain.
		a.TriggerEvidenceIncomplete = triggerCount > len(a.EvidenceRunIDs)
		a.RecoveryUnverified = a.State == "removed" && a.ControlKind != "" && a.RecoveryMode == ""
		if a.State == "removed" || a.State == "conflict" {
			reviewMonitorRetest(a, data, r.now, r.enabled)
		}
		if a.ControlKind != "" {
			// The continuous policy controls retesting. It does not expose the
			// internal open-ended deadline as a legacy authorization.
			a.RetestUntil, a.AutoRestoreUntil = nil, nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if cmd.ID == 0 {
		return page, nil
	}
	a := &page.Items[0]
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.created_at,e.kind,e.reason
		FROM candy_monitor_events e JOIN candy_monitor_actions x ON x.id=e.action_id AND x.admin_id=$1
		WHERE e.action_id=$2 AND e.admin_id=$1
		ORDER BY e.id DESC LIMIT 100`, r.adminID, a.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var event candy.MonitorEvent
		if err := rows.Scan(&event.At, &event.Kind, &event.Reason); err != nil {
			return nil, err
		}
		a.Events = append(a.Events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := r.loadRecoveryRuns(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// Only the current, verifiable evidence contributes a live streak.
type monitorReadProof struct {
	Evidence          candy.Evidence      `json:"evidence"`
	Continuous        continuousChain     `json:"continuous"`
	AdminID           int64               `json:"admin_id"`
	Origin            string              `json:"origin"`
	FinishedAt        time.Time           `json:"finished_at"`
	RunID             int64               `json:"run_id"`
	ReportID          string              `json:"report_id"`
	ScheduledFor      time.Time           `json:"scheduled_for"`
	FirstScheduledFor time.Time           `json:"first_scheduled_for"`
	Decision          string              `json:"decision"`
	Streak            int                 `json:"streak"`
	Sequence          int64               `json:"sequence"`
	Config            candy.MonitorConfig `json:"config"`
	Version           int64               `json:"version"`
	Mode              string              `json:"mode"`
	Upstream          string              `json:"upstream"`
	AccountGen        int64               `json:"account_generation"`
	GroupGen          int64               `json:"group_generation"`
	ActionID          int64               `json:"action_id"`
	RemovedAt         time.Time           `json:"removed_at"`
}

func reviewMonitorRetest(a *candy.MonitorAction, data []byte, now time.Time, enabled bool) {
	a.CanRestore, a.StreakExpiresAt = false, nil
	var proof monitorReadProof
	if !enabled || a.State != "removed" || a.Sync != "synced" || a.RetestUntil == nil || !a.RetestUntil.After(now) ||
		len(data) == 0 || json.Unmarshal(data, &proof) != nil || !slices.Equal(a.CurrentGroupIDs, a.RetainedGroupIDs) ||
		proof.ActionID != a.ID || !proof.current(now, a.PolicyID, a.AccountID, a.GroupID, a.Decision, a.Streak) {
		a.Decision, a.Streak = candy.DecisionNone, 0
		return
	}
	if a.ControlKind != "" || proof.Config.Continuous() {
		// A continuous action restores automatically or can be taken over.
		// Never offer the legacy three-cycle manual restore operation.
		// A missing mode here means the revision could not be verified. Old
		// revisions with no explicit setting were normalized by the query.
		threshold := (candy.MonitorConfig{RecoveryMode: a.RecoveryMode}).RecoveryThreshold()
		if !proof.Config.Continuous() || a.RecoveryMode == "" || threshold != proof.Config.RecoveryThreshold() ||
			a.Streak < 1 || a.Streak > threshold || a.AutoRestoreUntil == nil || !a.AutoRestoreUntil.After(now) {
			a.Decision, a.Streak = candy.DecisionNone, 0
			return
		}
		expires := proof.Continuous.ExpiresAt
		a.StreakExpiresAt = &expires
		return
	}
	s := candyActionScope{
		action: *a, evidence: proof.Evidence, decision: proof.Decision, streak: proof.Streak,
		accountGen: proof.AccountGen, groupGen: proof.GroupGen, removedAccountGen: proof.AccountGen, removedGroupGen: proof.GroupGen,
	}
	s.job.AccountID, s.job.GroupID, s.job.PolicyID, s.job.ActionID = a.AccountID, a.GroupID, a.PolicyID, a.ID
	s.job.Origin, s.job.Sequence, s.job.UpstreamModel = candy.EvidenceRetest, proof.Sequence, proof.Upstream
	s.job.Config, s.job.Version, s.job.RunMode = proof.Config, proof.Version, proof.Mode
	a.CanRestore = s.evidenceReady(now, false)
	if !a.CanRestore && a.Decision != candy.DecisionNone {
		a.Decision, a.Streak = candy.DecisionNone, 0
	}
}
