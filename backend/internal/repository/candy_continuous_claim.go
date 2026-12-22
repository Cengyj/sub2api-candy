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
)

// The (kind, object_id) primary key makes this a single lookup. Keep the
// pre-migration default for missing rows, including on legacy heartbeats.
const candyAccountGenerationSQL = `t.account_generation=COALESCE((SELECT generation
    FROM candy_monitor_membership_versions WHERE kind='account' AND object_id=t.account_id),0)`

// A paused account may be evaluated only by the exact retest that owns
// that pause. Moved accounts must still be in the destination and absent
// from the source. Other members' changes do not revoke that ownership.
//
// Keep optional lookups behind their own predicates. Flattening every
// possible control into the join tree makes the planner enumerate joins for
// groups, destinations and actions on every poll, even for observation only.
// The revision's (policy_id, version) is unique. A missing row compares as
// NULL and cannot authorize the job.
const continuousMembershipBase = `
    NOT t.manual_override AND p.deleted_at IS NULL AND p.config ? 'interval_seconds'
    AND (p.config,p.run_mode)=(
        SELECT v.config,v.run_mode FROM candy_monitor_revisions v
        WHERE v.policy_id=r.policy_id AND v.version=r.version)
    AND p.group_id=r.group_id AND t.action_id IS NOT DISTINCT FROM r.action_id
    AND a.deleted_at IS NULL AND a.status='active' AND a.platform='openai'
    AND a.type IN ('oauth','apikey') AND a.parent_account_id IS NULL
    AND ` + continuousAccountTypeSQL + `
    AND a.schedulable=(r.action_id IS NULL OR p.config->>'failure_action'='move')
    AND (p.group_id=0 OR (
        (b.account_id IS NULL)=(r.action_id IS NOT NULL AND p.config->>'failure_action'='move')
        AND EXISTS (SELECT 1 FROM groups g WHERE g.id=p.group_id
                    AND g.status='active' AND g.deleted_at IS NULL AND g.platform=a.platform)))`

const continuousControlledMembership = continuousMembershipBase + `
    AND (p.config->>'failure_action'<>'move' OR (p.run_mode='standard' AND EXISTS (
        SELECT 1 FROM groups d WHERE d.id=(p.config->>'target_group_id')::bigint
        AND d.status='active' AND d.deleted_at IS NULL AND d.platform=a.platform
        AND (r.action_id IS NULL OR EXISTS (SELECT 1 FROM account_groups dest
                                           WHERE dest.account_id=a.id AND dest.group_id=d.id)))))
    AND ((r.action_id IS NULL AND r.origin='scheduled') OR (r.origin='retest' AND EXISTS (
        SELECT 1 FROM candy_monitor_actions x WHERE x.id=r.action_id
        AND x.state='removed' AND x.sync='synced' AND x.account_generation=t.account_generation
        AND x.admin_id=p.admin_id AND x.policy_id=p.id AND x.account_id=a.id AND x.group_id=p.group_id
        AND x.control_kind=p.config->>'failure_action' AND x.target_group_id=COALESCE((p.config->>'target_group_id')::bigint,0)
        AND x.retest_until>clock_timestamp()
        AND CASE WHEN p.config->>'recovery_mode'='manual' THEN x.auto_restore_until IS NULL
                 ELSE x.auto_restore_until>clock_timestamp() END)))`

// Planning the destination and recovery subqueries is expensive even
// when they never execute. Only omit them when the database itself proves
// both alternatives of the full predicate. A stale job cannot skip checks
// on a move, a live action, or a retest.
func continuousMembershipSQL(j service.CandyMonitorJob) string {
	if j.ActionID == 0 && j.Origin == candy.EvidenceScheduled &&
		(j.Config.FailureAction == "none" || j.Config.FailureAction == "pause") {
		return continuousMembershipBase + `
    AND p.config->>'failure_action' IN ('none','pause')
    AND r.action_id IS NULL AND r.origin='scheduled'`
	}
	return continuousControlledMembership
}

const continuousSourceBindingJoin = `
    LEFT JOIN account_groups b ON b.account_id=a.id AND b.group_id=p.group_id`

func (r *candyMonitorRepository) ContinuousCheck(ctx context.Context, j service.CandyMonitorJob) (service.CandyMonitorCheck, error) {
	return continuousSnapshot(ctx, r.db, j)
}

func continuousSnapshot(ctx context.Context, q candyGuardQuerier, j service.CandyMonitorJob) (service.CandyMonitorCheck, error) {
	c := service.CandyMonitorCheck{AccountID: j.AccountID, RunMode: j.RunMode}
	err := readContinuousMembership(ctx, q, j, &c)
	return c, err
}

// Read the same live predicates both before and inside the transaction.
// Only preflight needs the projection. The three locked gates only need
// the match, not another copy of the dispatch pool and group generations.
func readContinuousMembership(ctx context.Context, q candyGuardQuerier, j service.CandyMonitorJob, c *service.CandyMonitorCheck) error {
	if !validContinuousSample(j) {
		return candy.ErrConflict
	}
	cfg, err := json.Marshal(j.Config)
	if err != nil {
		return err
	}
	const snapshot = `SELECT t.account_generation,
        COALESCE((SELECT config_generation FROM candy_monitor_membership_versions
                  WHERE kind='group' AND object_id=p.group_id),0),
        COALESCE((SELECT config_generation FROM candy_monitor_membership_versions
                  WHERE kind='group' AND object_id=(p.config->>'target_group_id')::bigint),0),
        b.account_id IS NOT NULL,clock_timestamp()`
	const scope = `
        FROM candy_monitor_runs r JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.version=r.version AND p.admin_id=r.admin_id
        JOIN candy_monitor_targets t ON t.policy_id=p.id AND t.account_id=r.account_id AND t.sequence=r.sequence
        JOIN accounts a ON a.id=t.account_id` + continuousSourceBindingJoin + `
        WHERE r.id=$1 AND p.id=$2 AND p.version=$3 AND p.admin_id=$4 AND p.run_mode=$5 AND p.config=$6::jsonb
          AND r.account_id=$7 AND r.group_id=$8 AND COALESCE(r.action_id,0)=$9 AND r.sequence=$10 AND r.origin=$11
          AND p.state='enabled' AND p.expires_at>clock_timestamp() AND r.status IN ('pending','running','completed')
          AND ` + candyAccountGenerationSQL + ` AND `
	args := []any{j.ID, j.PolicyID, j.Version, j.AdminID, j.RunMode, cfg, j.AccountID, j.GroupID, j.ActionID, j.Sequence, j.Origin}
	var generation int64
	if c == nil {
		var match int
		err = q.QueryRowContext(ctx, "SELECT 1"+scope+continuousMembershipSQL(j), args...).Scan(&match)
	} else {
		err = q.QueryRowContext(ctx, snapshot+scope+continuousMembershipSQL(j), args...).Scan(
			&c.AccountGeneration, &c.GroupGeneration, &generation, &c.Bound, &c.Capacity.CheckedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrConflict
	}
	if err != nil || c == nil {
		return err
	}
	c.Capacity.AccountIDs = []int64{j.AccountID}
	c.Capacity.AccountGenerations = map[int64]int64{j.AccountID: c.AccountGeneration}
	c.Capacity.GroupGenerations = map[int64]int64{}
	if j.GroupID > 0 {
		c.Capacity.GroupIDs = []int64{j.GroupID}
		c.Capacity.GroupGenerations[j.GroupID] = c.GroupGeneration
	}
	if target := j.Config.TargetGroupID; target > 0 {
		c.Capacity.GroupIDs = append(c.Capacity.GroupIDs, target)
		slices.Sort(c.Capacity.GroupIDs)
		c.Capacity.GroupGenerations[target] = generation
	}
	return nil
}

func continuousEligible(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob) (string, error) {
	if j.Config.FailureAction != "none" {
		if err := RequireCandyControlTx(ctx, tx, j.AccountID); err != nil {
			if errors.Is(err, candy.ErrConflict) {
				return "fleet_unconfirmed", nil
			}
			return "", err
		}
	}
	for _, group := range []int64{j.GroupID, j.Config.TargetGroupID} {
		if group == 0 && j.GroupID != 0 {
			continue
		}
		_, err := lockCandyMembership(ctx, tx, j.AccountID, group)
		if errors.Is(err, service.ErrAccountNotFound) || errors.Is(err, service.ErrGroupNotFound) {
			return "membership_changed", nil
		}
		if err != nil {
			return "", err
		}
		if j.GroupID == 0 {
			break
		}
	}
	err := readContinuousMembership(ctx, tx, j, nil)
	if errors.Is(err, candy.ErrConflict) {
		return "membership_changed", nil
	}
	return "", err
}

// The seconds-based authorization buys one call per distinct tick. A
// separate legacy quota must not terminate a continuing policy after eight
// checks. Site concurrency, per-account exclusion and manual slots still
// apply. A sibling never depends on the same group for failover capacity.
func continuousRoom(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, s candy.MonitorSettings) (string, time.Time, error) {
	var workers int
	var busy, sibling bool
	err := tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(bool_or(r.account_id=$1 OR $1=ANY(r.capacity_accounts)),false),
			COALESCE(bool_or(r.account_id=$1 AND COALESCE(v.config->>'interval_seconds','0')<>'0'),false)
        FROM candy_monitor_runs r LEFT JOIN candy_monitor_revisions v ON v.policy_id=r.policy_id AND v.version=r.version
        WHERE r.lease_until IS NOT NULL`, j.AccountID).Scan(&workers, &busy, &sibling)
	if err != nil {
		return "", time.Time{}, err
	}
	if busy {
		if j.ActionID != 0 || sibling {
			// Retry only inside this tick, without reserving a slot.
			return "cluster_busy", s.AsOf.Add(250 * time.Millisecond), nil
		}
		return "overlap_skipped", time.Time{}, nil
	}
	if workers >= s.Concurrency {
		return "cluster_busy", s.AsOf.Add(250 * time.Millisecond), nil
	}
	return "", time.Time{}, nil
}

// Bind the account's real upstream mapping only after membership and capacity
// are checked. Evidence can never span two different mappings.
func bindContinuousModel(ctx context.Context, tx *sql.Tx, j *service.CandyMonitorJob, model string) error {
	if model == j.UpstreamModel {
		return nil
	}
	if model == "" || len(model) > 128 {
		return candy.ErrConflict
	}
	if err := candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_targets SET upstream_model=$3,evidence=NULL,
       streak=0,decision='none',last_valid=NULL WHERE policy_id=$1 AND account_id=$2 AND upstream_model=$4
       AND sequence=$5 AND NOT manual_override`, j.PolicyID, j.AccountID, model, j.UpstreamModel, j.Sequence)); err != nil {
		return err
	}
	j.UpstreamModel = model
	return nil
}

// A second patrol can consume the spare slot before precheck, or finish
// between precheck and Claim. Only retry a blocked task for a real
// overlapping patrol. Ordinary business pressure must not start a retry loop.
func continuousBlockedAttempt(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings) (string, time.Time, error) {
	if why, err := monitorEligible(ctx, tx, j, site); err != nil || why != "" {
		return why, time.Time{}, err
	}
	var overlap bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM candy_monitor_runs WHERE account_id=$1 AND lease_until IS NOT NULL)
		OR EXISTS (SELECT 1 FROM candy_monitor_runs
		   WHERE account_id=$1 AND started_at IS NOT NULL AND origin<>'once'
		     AND finished_at >= (SELECT retry_at FROM candy_monitor_runs WHERE id=$2))`, j.AccountID, j.ID).Scan(&overlap)
	if err != nil || !overlap {
		return "account_busy", time.Time{}, err
	}
	return "cluster_busy", site.AsOf.Add(250 * time.Millisecond), nil
}
