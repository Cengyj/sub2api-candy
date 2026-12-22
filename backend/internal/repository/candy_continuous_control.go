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
	"github.com/lib/pq"
)

// The caller holds the settings, policy and target locks, has replayed each
// scored report and rolls back on any error. The mutation still checks the
// live account and exact relationship under the same locks as admission.
func applyContinuousControl(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, runIDs []int64, now time.Time) error {
	if tx == nil || now.IsZero() || !validContinuousControl(j, runIDs) {
		return candy.ErrConflict
	}
	if err := RequireCandyControlTx(ctx, tx, j.AccountID); err != nil {
		return err
	}
	before, err := lockCandyMembership(ctx, tx, j.AccountID, j.GroupID)
	if err != nil {
		return continuousControlError(err)
	}
	restore := j.ActionID > 0
	move := j.Config.FailureAction == "move"
	wantSource := j.GroupID > 0 && (!move || !restore)
	if before.Bound != wantSource {
		return candy.ErrConflict
	}

	control := continuousControl{source: before}
	if move {
		control.target, err = lockCandyMembership(ctx, tx, j.AccountID, j.Config.TargetGroupID)
		if err != nil {
			return continuousControlError(err)
		}
		control.targetAdded = !control.target.Bound
	}
	if err = lockContinuousControl(ctx, tx, j, before.AccountGeneration, restore && !move); err != nil {
		return err
	}
	if restore {
		if err = control.loadOriginal(ctx, tx, j); err != nil {
			return err
		}
	}

	if move {
		err = control.move(ctx, tx, restore)
	} else {
		err = candyChanged(tx.ExecContext(ctx, `UPDATE accounts SET schedulable=$2,updated_at=clock_timestamp()
			WHERE id=$1 AND schedulable<>$2 AND deleted_at IS NULL AND status='active'`, j.AccountID, restore))
	}
	if err != nil {
		return continuousControlError(err)
	}
	after, err := lockCandyMembership(ctx, tx, j.AccountID, j.GroupID)
	if err != nil {
		return continuousControlError(err)
	}
	if !control.matchesChange(after, move, restore) {
		return candy.ErrConflict
	}
	return control.record(ctx, tx, j, after, runIDs, now)
}

func validContinuousControl(j service.CandyMonitorJob, runIDs []int64) bool {
	if !validContinuousSample(j) || j.Config.FailureAction == "none" {
		return false
	}
	if (j.Config.FailureAction == "move" && j.RunMode != "standard") ||
		(j.RunMode != "standard" && j.RunMode != "shared" && j.RunMode != "isolated") {
		return false
	}
	threshold, _ := continuousThreshold(j)
	if threshold < 1 || len(runIDs) != threshold || runIDs[len(runIDs)-1] != j.ID {
		return false
	}
	for i, id := range runIDs {
		if id <= 0 || i > 0 && runIDs[i-1] >= id {
			return false
		}
	}
	return true
}

func continuousControlError(err error) error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, service.ErrAccountNotFound) || errors.Is(err, service.ErrGroupNotFound) {
		return candy.ErrConflict
	}
	return candyMembershipError(err)
}

// Group generations include edits to other members. Recheck group eligibility
// under lock, but use the account generation to detect edits and ABA changes
// to *this* membership. Admission takes FOR SHARE on the account, so upgrade
// to FOR UPDATE NOWAIT before either a pause or a move.
func lockContinuousControl(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, generation int64, paused bool) error {
	account := service.Account{Status: service.StatusActive, Schedulable: true, Platform: service.PlatformOpenAI}
	var extra []byte
	err := tx.QueryRowContext(ctx, `SELECT a.type,a.extra FROM accounts a
		JOIN candy_monitor_targets t ON t.account_id=a.id
		JOIN candy_monitor_policies p ON p.id=t.policy_id
		JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=a.id
		WHERE a.id=$1 AND t.policy_id=$2 AND t.account_generation=$3 AND v.generation=$3 AND v.active_count=0
		AND NOT t.manual_override AND COALESCE(t.action_id,0)=$4
		AND p.admin_id=$5 AND p.version=$6 AND p.state='enabled' AND p.group_id=$7 AND p.run_mode=$8
		AND p.deleted_at IS NULL AND `+continuousAccountTypeSQL+`
		AND COALESCE(p.config->>'recovery_mode','')=$11
		AND a.deleted_at IS NULL AND a.status='active' AND a.platform='openai'
		AND a.type IN ('oauth','apikey') AND a.parent_account_id IS NULL AND a.schedulable<>$9
		AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>clock_timestamp())
		AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at<=clock_timestamp())
		AND (a.overload_until IS NULL OR a.overload_until<=clock_timestamp())
		AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until<=clock_timestamp())
		AND NOT EXISTS (SELECT 1 FROM groups g WHERE g.id IN ($7,$10) AND (
			g.deleted_at IS NOT NULL OR g.status<>'active' OR g.platform<>a.platform
			OR (g.require_oauth_only AND a.type<>'oauth')
			OR (g.require_privacy_set AND a.extra->>'privacy_mode' IS DISTINCT FROM 'training_off')))
		AND NOT EXISTS (SELECT 1 FROM candy_monitor_actions x WHERE x.account_id=a.id
			AND x.state IN ('removed','conflict') AND x.id<>$4)
		FOR UPDATE OF a,t NOWAIT`, j.AccountID, j.PolicyID, generation, j.ActionID, j.AdminID, j.Version,
		j.GroupID, j.RunMode, paused, j.Config.TargetGroupID, j.Config.RecoveryMode).Scan(&account.Type, &extra)
	if err != nil {
		return continuousControlError(err)
	}
	// Quota counters can change without a configuration revision. Check
	// eligibility with just this action's own pause lifted on a local copy.
	if len(extra) > 0 && json.Unmarshal(extra, &account.Extra) != nil || !account.IsSchedulable() {
		return candy.ErrConflict
	}
	return nil
}

type continuousControl struct {
	source, target candyMembership
	targetAdded    bool
}

// Restoring a move is the inverse of the original write. Retain a target
// relationship that already existed when the policy first moved the account.
func (c *continuousControl) loadOriginal(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob) error {
	var priority int
	var created time.Time
	var targetPriority sql.NullInt64
	var targetCreated sql.NullTime
	var retained []int64
	err := tx.QueryRowContext(ctx, `SELECT original_priority,original_created_at,target_added,
			target_priority,target_created_at,retained_group_ids
		FROM candy_monitor_actions WHERE id=$1 AND policy_id=$2 AND admin_id=$3 AND account_id=$4
		AND group_id=$5 AND control_kind=$6 AND target_group_id=$7 AND account_generation=$8
		AND state='removed' AND sync='synced' AND retest_until>clock_timestamp()
		AND auto_restore_until>clock_timestamp() FOR UPDATE NOWAIT`,
		j.ActionID, j.PolicyID, j.AdminID, j.AccountID, j.GroupID, j.Config.FailureAction, j.Config.TargetGroupID,
		c.source.AccountGeneration).Scan(&priority, &created, &c.targetAdded, &targetPriority, &targetCreated, pq.Array(&retained))
	if err != nil {
		return continuousControlError(err)
	}
	if !slices.Equal(retained, c.source.GroupIDs) {
		return candy.ErrConflict
	}
	if j.Config.FailureAction == "move" {
		if !c.target.Bound || !targetPriority.Valid || !targetCreated.Valid ||
			int64(c.target.Priority) != targetPriority.Int64 || !c.target.CreatedAt.Equal(targetCreated.Time) {
			return candy.ErrConflict
		}
		c.source.Priority, c.source.CreatedAt = priority, created
	} else if c.targetAdded || targetPriority.Valid || targetCreated.Valid ||
		c.source.Bound && (c.source.Priority != priority || !c.source.CreatedAt.Equal(created)) {
		return candy.ErrConflict
	}
	return nil
}

func (c *continuousControl) move(ctx context.Context, tx *sql.Tx, restore bool) error {
	// Reuse the version-checked edit path for endpoints with a legacy guard
	// history. Do not arm a group-wide guard that would block new members.
	if _, err := tx.ExecContext(ctx, `SELECT candy_monitor_prepare_membership_edit('account',$1,$2)`,
		c.source.AccountID, c.source.AccountGeneration); err != nil {
		return err
	}
	add, remove := &c.target, &c.source
	if restore {
		add, remove = &c.source, &c.target
	} else if c.targetAdded {
		c.target.Priority = c.source.Priority
	}
	if restore || c.targetAdded {
		err := withCandyInsertLockTimeout(ctx, tx, func() error {
			// Preserve the exact source timestamp on restoration. A newly
			// created destination receives its own creation time.
			var created *time.Time
			if restore {
				created = &add.CreatedAt
			}
			var actualPriority int
			var actualCreated time.Time
			err := tx.QueryRowContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority,created_at)
				VALUES ($1,$2,$3,COALESCE($4::timestamptz,clock_timestamp()))
				ON CONFLICT DO NOTHING RETURNING priority,created_at`,
				add.AccountID, add.GroupID, add.Priority, created).Scan(&actualPriority, &actualCreated)
			if err != nil {
				return err
			}
			if actualPriority != add.Priority || restore && !actualCreated.Equal(add.CreatedAt) {
				return candy.ErrConflict
			}
			add.CreatedAt = actualCreated
			return nil
		})
		if err != nil {
			return err
		}
	}
	if restore && !c.targetAdded {
		return nil
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM account_groups
		WHERE account_id=$1 AND group_id=$2 FOR UPDATE NOWAIT`, remove.AccountID, remove.GroupID).Scan(&exists); err != nil {
		return err
	}
	return candyChanged(tx.ExecContext(ctx, `DELETE FROM account_groups
		WHERE account_id=$1 AND group_id=$2 AND priority=$3 AND created_at=$4`,
		remove.AccountID, remove.GroupID, remove.Priority, remove.CreatedAt))
}

func (c continuousControl) matchesChange(after candyMembership, move, restore bool) bool {
	before := c.source
	if !move {
		return after.AccountGeneration == before.AccountGeneration+1 &&
			after.GroupGeneration == before.GroupGeneration && slices.Equal(before.GroupIDs, after.GroupIDs)
	}
	// The explicit edit, one source write and optional destination write
	// must each have advanced the account generation via migration 256.
	expected := before.AccountGeneration + 2
	if c.targetAdded {
		expected++
	}
	add, remove := c.target.GroupID, before.GroupID
	if restore {
		add, remove = remove, add
		if !c.targetAdded {
			remove = 0
		}
	}
	ids := mergeGroupIDs(before.GroupIDs, []int64{add})
	ids = slices.DeleteFunc(ids, func(id int64) bool { return id == remove })
	slices.Sort(ids)
	return after.AccountGeneration == expected && after.GroupGeneration == before.GroupGeneration+1 &&
		slices.Equal(ids, after.GroupIDs) && after.Bound == restore &&
		(!restore || after.Priority == before.Priority && after.CreatedAt.Equal(before.CreatedAt))
}
