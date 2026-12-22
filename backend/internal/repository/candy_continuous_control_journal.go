package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// Automatic control follows the enabled lifetime of its policy. Store a
// finite value readable by database/sql and JSON for the legacy grant fields.
// A policy, administrator or site revocation still disables dispatch.
func (c continuousControl) open(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, after candyMembership, runIDs []int64, now time.Time) (int64, error) {
	created := c.source.CreatedAt
	if j.GroupID == 0 {
		created = now
	}
	var targetPriority, targetCreated any
	if j.Config.FailureAction == "move" {
		targetPriority, targetCreated = c.target.Priority, c.target.CreatedAt
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO candy_monitor_actions
		(policy_id,policy_name,admin_id,account_id,group_id,account_generation,group_generation,state,sync,
		original_priority,original_created_at,evidence_run_ids,retained_group_ids,control_kind,
		target_group_id,target_added,target_priority,target_created_at,retest_until,auto_restore_until)
		VALUES($1,$2,$3,$4,$5,$6,$7,'removed','synced',$8,$9,$10,$11,$12,$13,$14,$15,$16,
			TIMESTAMPTZ '9999-12-31 00:00:00+00',CASE WHEN $17 THEN TIMESTAMPTZ '9999-12-31 00:00:00+00' END)
		ON CONFLICT DO NOTHING RETURNING id`, j.PolicyID, j.Config.Name, j.AdminID, j.AccountID, j.GroupID,
		after.AccountGeneration, after.GroupGeneration, c.source.Priority, created, pq.Array(runIDs),
		pq.Array(after.GroupIDs), j.Config.FailureAction, j.Config.TargetGroupID, c.targetAdded,
		targetPriority, targetCreated, j.Config.RecoveryThreshold() > 0).Scan(&id)
	return id, continuousControlError(err)
}

func (c continuousControl) record(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, after candyMembership, runIDs []int64, now time.Time) error {
	before := c.source
	actionID, event := j.ActionID, "restored"
	var nextActionID int64
	var err error
	if actionID == 0 {
		actionID, err = c.open(ctx, tx, j, after, runIDs, now)
		nextActionID, event = actionID, "removed"
	} else {
		err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_actions SET state='restored',
			version=version+1,restored_at=clock_timestamp(),retest_until=NULL,auto_restore_until=NULL,
			decision='none',streak=0,reason='' WHERE id=$1 AND state='removed' AND control_kind=$2`,
			actionID, j.Config.FailureAction))
	}
	if err != nil {
		return err
	}
	// Preserve the latest attempt, valid result, sequence and cadence. Only
	// evidence for the old direction is invalid at this phase boundary.
	err = candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET evidence=NULL,rate_limit_until=NULL,
		decision='none',streak=0,reason='',action_id=NULLIF($3::bigint,0),account_generation=$4,group_generation=$5
		WHERE policy_id=$1 AND account_id=$2 AND COALESCE(action_id,0)=$6
		AND account_generation=$7 AND NOT manual_override`, j.PolicyID, j.AccountID, nextActionID,
		after.AccountGeneration, after.GroupGeneration, j.ActionID, before.AccountGeneration))
	if err != nil {
		return err
	}

	affected := mergeGroupIDs(before.GroupIDs, after.GroupIDs)
	eventType := service.SchedulerOutboxEventAccountGroupsChanged
	payload := buildSchedulerGroupPayload(affected)
	if j.Config.FailureAction == "pause" {
		// Two changes to the same roster must survive outbox deduplication.
		eventType = service.SchedulerOutboxEventAccountChanged
		payload = map[string]any{"group_ids": affected, "control_revision": after.AccountGeneration}
	}
	if err = enqueueSchedulerOutbox(ctx, tx, eventType, &j.AccountID, nil, payload); err != nil {
		return err
	}
	// Keep the recovery proof independent of the original failure proof.
	return candyChanged(tx.ExecContext(ctx, `INSERT INTO candy_monitor_events
		(admin_id,policy_id,account_id,action_id,run_id,kind,reason,detail)
		VALUES ($1,$2,$3,$4,$5,$6,'threshold_met',
			jsonb_build_object('control_kind',$7::text,'group_id',$8::bigint,'target_group_id',$9::bigint,
			'target_added',$10::boolean,'revision',$11::bigint,'account_before',$12::bigint,
			'account_after',$13::bigint,'group_before',$14::bigint,'group_after',$15::bigint,
			'evidence_run_ids',$16::bigint[]))`, j.AdminID, j.PolicyID, j.AccountID, actionID, j.ID, event,
		j.Config.FailureAction, j.GroupID, j.Config.TargetGroupID, c.targetAdded, j.Version,
		before.AccountGeneration, after.AccountGeneration, before.GroupGeneration, after.GroupGeneration, pq.Array(runIDs)))
}

// Takeover ends only this policy's control over this account. In particular,
// never reschedule an account or recreate a membership on a human's behalf.
func takeOverContinuousControl(ctx context.Context, tx *sql.Tx, actionID int64, reason string) error {
	if tx == nil || actionID <= 0 {
		return candy.ErrConflict
	}
	var owner, policy, account int64
	err := tx.QueryRowContext(ctx, `UPDATE candy_monitor_actions SET state='taken_over',version=version+1,
		retest_until=NULL,auto_restore_until=NULL,decision='none',streak=0,reason=$2
		WHERE id=$1 AND control_kind IN ('pause','move') AND state IN ('removed','conflict')
		RETURNING admin_id,policy_id,account_id`, actionID, reason).Scan(&owner, &policy, &account)
	if err != nil {
		return continuousControlError(err)
	}
	// A detached action can be closed even if its target has already been
	// retired. Never clear a different action or a replacement target.
	_, err = tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET manual_override=TRUE,
		next_due=NULL,rate_limit_until=NULL,action_id=NULL,evidence=NULL,decision='none',streak=0,reason='manual_override'
		WHERE policy_id=$1 AND account_id=$2 AND action_id=$3`, policy, account, actionID)
	if err != nil {
		return err
	}
	// Takeover has no terminal retest. Pin the revision at closure so a
	// later edit cannot change this action's historical recovery setting.
	// Missing policy data must never prevent a detached action from closing.
	return candyChanged(tx.ExecContext(ctx, `INSERT INTO candy_monitor_events
		(admin_id,policy_id,account_id,action_id,kind,reason,detail)
		SELECT x.admin_id,x.policy_id,x.account_id,x.id,'taken_over',$5,
			jsonb_build_object('revision',p.version,'control_kind',x.control_kind,
				'group_id',x.group_id,'target_group_id',x.target_group_id)
		FROM candy_monitor_actions x LEFT JOIN candy_monitor_policies p
			ON p.id=x.policy_id AND p.admin_id=x.admin_id AND p.group_id=x.group_id
		WHERE x.id=$1 AND x.admin_id=$2 AND x.policy_id=$3 AND x.account_id=$4`,
		actionID, owner, policy, account, reason))
}

// Reconcile changed accounts even if they are no longer in the source group.
// A different member joining or leaving and temporary provider failures are
// not manual overrides. Per-account generations also detect edits that were
// later reverted to identical values between two patrols.
func reconcileContinuousControls(ctx context.Context, tx *sql.Tx) error {
	if tx == nil {
		return candy.ErrConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT x.id,
		CASE WHEN NOT scope.changed AND x.state='removed' AND m.generation>x.account_generation
			AND EXISTS (SELECT 1 FROM candy_monitor_targets t WHERE t.policy_id=x.policy_id
				AND t.account_id=x.account_id AND t.action_id=x.id AND NOT t.manual_override
				AND t.account_generation=x.account_generation)
			THEN m.generation ELSE 0 END
		FROM candy_monitor_actions x
		LEFT JOIN accounts a ON a.id=x.account_id AND a.deleted_at IS NULL
		LEFT JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
		LEFT JOIN candy_monitor_control_maintenance m ON m.account_id=x.account_id
			AND m.action_id=x.id AND m.generation=v.generation
		LEFT JOIN groups g ON g.id=x.group_id AND g.deleted_at IS NULL
		LEFT JOIN groups d ON d.id=x.target_group_id AND d.deleted_at IS NULL
		CROSS JOIN LATERAL (SELECT a.id IS NULL OR a.status<>'active'
				OR a.schedulable IS DISTINCT FROM (x.control_kind='move')
				OR (x.group_id>0 AND (g.id IS NULL OR g.status<>'active' OR g.platform<>a.platform))
				OR (x.control_kind='move' AND (d.id IS NULL OR d.status<>'active' OR d.platform<>a.platform))
			AS changed) scope
		WHERE x.control_kind IN ('pause','move') AND x.state IN ('removed','conflict')
			AND (v.generation IS DISTINCT FROM x.account_generation OR scope.changed)
		ORDER BY x.id LIMIT 100 FOR UPDATE OF x SKIP LOCKED`)
	if err != nil {
		return err
	}
	type change struct{ id, generation int64 }
	var changes []change
	for rows.Next() {
		var c change
		if err = rows.Scan(&c.id, &c.generation); err != nil {
			_ = rows.Close()
			return err
		}
		changes = append(changes, c)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, c := range changes {
		if c.generation > 0 {
			err = resumeContinuousControl(ctx, tx, c.id, c.generation)
		} else {
			err = takeOverContinuousControl(ctx, tx, c.id, "manual_override")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Never transfer an outstanding permit to a new generation. The membership
// reconciliation that follows will cancel stale work. A later tick can then
// resume retests at the original cadence with a fresh streak. If the account
// changed again, leave the mismatch visible to the next reconciliation.
func resumeContinuousControl(ctx context.Context, tx *sql.Tx, actionID, generation int64) error {
	_, err := tx.ExecContext(ctx, `WITH resumed AS (
		UPDATE candy_monitor_targets t SET account_generation=$2,evidence=NULL,rate_limit_until=NULL,
			streak=0,decision='none',reason=''
		FROM candy_monitor_actions x JOIN candy_monitor_membership_versions v
			ON v.kind='account' AND v.object_id=x.account_id
		WHERE x.id=$1 AND x.state='removed' AND v.generation=$2
			AND t.policy_id=x.policy_id AND t.account_id=x.account_id AND t.action_id=x.id
			AND NOT t.manual_override AND t.account_generation=x.account_generation
			AND NOT EXISTS (SELECT 1 FROM candy_monitor_runs r WHERE r.policy_id=t.policy_id
				AND r.account_id=t.account_id AND r.status IN ('pending','running','cancelling'))
		RETURNING t.action_id
	)
	UPDATE candy_monitor_actions x SET account_generation=$2,version=version+1,
		decision='none',streak=0,reason='' FROM resumed WHERE x.id=resumed.action_id`, actionID, generation)
	return err
}
