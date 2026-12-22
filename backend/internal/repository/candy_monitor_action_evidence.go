package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

type candyActionScope struct {
	job                                service.CandyMonitorJob
	policyState                        string
	expires, removalUntil, nextDue     *time.Time
	accountGen, groupGen               int64
	decision                           string
	streak                             int
	evidence                           candy.Evidence
	action                             candy.MonitorAction
	removedAccountGen, removedGroupGen int64
}

func lockCandyActionScope(ctx context.Context, tx *sql.Tx, ownerID, policyID, accountID int64) (*candyActionScope, error) {
	var s candyActionScope
	j := &s.job
	var config, proof []byte
	err := tx.QueryRowContext(ctx, `SELECT p.id,p.admin_id,p.group_id,p.version,p.state,p.run_mode,p.config,
        p.expires_at,p.removal_until,t.account_id,t.account_generation,t.group_generation,t.upstream_model,
        t.last_sequence,t.next_due,CASE WHEN t.sequence=t.last_sequence THEN t.evidence END,t.decision,t.streak,COALESCE(t.action_id,0)
        FROM candy_monitor_policies p JOIN candy_monitor_targets t ON p.id=t.policy_id
        WHERE p.id=$1 AND p.admin_id=$2 AND t.account_id=$3 FOR UPDATE OF p,t`,
		policyID, ownerID, accountID).Scan(&j.PolicyID, &j.AdminID, &j.GroupID, &j.Version, &s.policyState, &j.RunMode, &config,
		&s.expires, &s.removalUntil, &j.AccountID, &s.accountGen, &s.groupGen, &j.UpstreamModel,
		&j.Sequence, &s.nextDue, &proof, &s.decision, &s.streak, &j.ActionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, candy.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(config, &j.Config); err != nil {
		return nil, err
	}
	// Unreadable evidence grants no authority. Do not lock operators out of
	// a manual takeover or revocation because an old projection is malformed.
	if len(proof) > 0 && json.Unmarshal(proof, &s.evidence) != nil {
		s.evidence = candy.Evidence{}
	}
	j.Origin = candy.EvidenceScheduled
	if j.ActionID == 0 {
		return &s, nil
	}
	j.Origin = candy.EvidenceRetest
	a := &s.action
	err = tx.QueryRowContext(ctx, `SELECT id,policy_id,account_id,group_id,version,state,sync,original_priority,
        original_created_at,removed_at,retest_until,auto_restore_until,account_generation,group_generation,
        retained_group_ids,decision,streak
        FROM candy_monitor_actions WHERE id=$1 AND policy_id=$2 AND account_id=$3 AND group_id=$4
        AND admin_id=$5 FOR UPDATE`, j.ActionID, policyID, accountID, j.GroupID, ownerID).Scan(
		&a.ID, &a.PolicyID, &a.AccountID, &a.GroupID, &a.Version, &a.State, &a.Sync, &a.OriginalPriority,
		&a.OriginalCreatedAt, &a.RemovedAt, &a.RetestUntil, &a.AutoRestoreUntil, &s.removedAccountGen, &s.removedGroupGen,
		pq.Array(&a.RetainedGroupIDs), &a.Decision, &a.Streak)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, candy.ErrConflict
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *candyActionScope) validPolicy() bool {
	j, c := s.job, s.job.Config
	return j.RunMode == "standard" && j.GroupID > 0 && c.GroupID == j.GroupID &&
		len(c.AccountIDs) == 1 && c.AccountIDs[0] == j.AccountID && c.Mode == "random" &&
		c.Rounds == 2 && c.IntervalMinutes == 360 && c.AcceptUnknownCost
}

func (s *candyActionScope) enabled(now time.Time) bool {
	return s.policyState == "enabled" && s.expires != nil && s.expires.After(now)
}

func (s *candyActionScope) matchesJob(job service.CandyMonitorJob) bool {
	j := s.job
	latest := s.evidence.LastAttempt
	return job.ID > 0 && latest != nil && latest.RunID == job.ID && job.Version == j.Version &&
		job.Origin == j.Origin && job.ActionID == j.ActionID && job.GroupID == j.GroupID &&
		job.Sequence == j.Sequence && latest.ScheduledFor.Equal(job.ScheduledFor) &&
		latest.WindowEnd.Equal(job.WindowEnd) && job.RunMode == j.RunMode &&
		job.UpstreamModel == j.UpstreamModel && (job.ReportID == "" || job.ReportID == latest.ReportID)
}

func (s *candyActionScope) matchesRemoval() bool {
	a := s.action
	return a.ID > 0 && a.State == "removed" && a.Sync == "synced" && a.ID == s.job.ActionID &&
		s.removedAccountGen == s.accountGen && s.removedGroupGen == s.groupGen
}

func (s *candyActionScope) matchesMembership(m candyMembership) bool {
	if m.AccountGeneration != s.accountGen || m.GroupGeneration != s.groupGen {
		return false
	}
	if s.job.ActionID == 0 {
		return m.Bound
	}
	return !m.Bound && s.matchesRemoval() && slices.Equal(m.GroupIDs, s.action.RetainedGroupIDs)
}

func (s *candyActionScope) evidenceReady(now time.Time, automatic bool) bool {
	j, e := s.job, s.evidence
	if !s.validPolicy() || !e.Fresh(now) || automatic && !e.Actionable(now) ||
		e.Decision != s.decision || e.Streak != s.streak || e.LastValid.Sequence != j.Sequence {
		return false
	}
	actionID := ""
	if j.ActionID > 0 {
		a := s.action
		if !s.matchesRemoval() || a.Decision != candy.DecisionSuggestRestore || a.Streak != e.Streak ||
			a.RetestUntil == nil || !a.RetestUntil.After(now) || !e.Chain[0].ScheduledFor.After(a.RemovedAt) {
			return false
		}
		actionID = strconv.FormatInt(j.ActionID, 10)
	}
	return e.Scope == (candy.EvidenceScope{
		AccountID: j.AccountID, GroupID: j.GroupID, PolicyID: j.PolicyID, Revision: j.Version, Origin: j.Origin,
		ConfigHash: monitorConfigHash(j, s.accountGen, s.groupGen), ActionID: actionID, Model: j.Config.Model,
		UpstreamModel: j.UpstreamModel, Effort: j.Config.Effort, Version: candy.Version, Interval: 6 * time.Hour,
	})
}

// Rebuild the three cycles from their immutable, owner-scoped run/report
// links. A forged count, a manual report or a later cycle cannot authorize
// a mutation. No raw report content is copied into actions or events.
func (s *candyActionScope) verifyEvidence(ctx context.Context, tx *sql.Tx) error {
	j := s.job
	var newer bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM candy_monitor_runs
        WHERE policy_id=$1 AND account_id=$2 AND version=$3 AND origin<>'once'
          AND (sequence>$4 OR (sequence=$4 AND id<>$5)))`,
		j.PolicyID, j.AccountID, j.Version, j.Sequence, s.evidence.LastValid.RunID).Scan(&newer)
	if err != nil {
		return err
	}
	if newer {
		return candy.ErrConflict
	}
	var replay candy.Evidence
	for _, c := range s.evidence.Chain {
		if c.RunID <= 0 {
			return candy.ErrConflict
		}
		report, err := scanCandyReport(tx.QueryRowContext(ctx, `SELECT `+candyReportCols+`,
            (SELECT json_agg(q ORDER BY q.number) FROM candy_evaluation_rounds q WHERE q.report_id=r.id)
            FROM candy_evaluation_reports r WHERE `+candyScope+` AND r.status='completed'
            AND EXISTS(SELECT 1 FROM candy_monitor_runs m
                WHERE m.id=$4 AND m.report_id=r.id AND m.status='completed' AND m.admin_id=$3
                  AND m.account_id=$2 AND m.policy_id=$5 AND m.group_id=$6 AND m.version=$7
                  AND m.origin=$8 AND COALESCE(m.action_id,0)=$9 AND m.sequence=$10
                  AND m.scheduled_for=$11 AND m.window_end=$12 AND m.finished_at=$13
                FOR SHARE)
            FOR SHARE OF r`, c.ReportID, j.AccountID, j.AdminID, c.RunID, j.PolicyID, j.GroupID, j.Version,
			j.Origin, j.ActionID, c.Sequence, c.ScheduledFor, c.WindowEnd, c.FinishedAt))
		if errors.Is(err, candy.ErrNotFound) {
			return candy.ErrConflict
		}
		if err != nil {
			return err
		}
		replay = candy.EvaluateEvidence(replay, candy.EvidenceInput{
			AccountID: j.AccountID, GroupID: j.GroupID, PolicyID: j.PolicyID, Revision: j.Version,
			RunID: c.RunID, Sequence: c.Sequence, ConfigHash: s.evidence.Scope.ConfigHash,
			ActionID: s.evidence.Scope.ActionID, Origin: j.Origin, Model: j.Config.Model, UpstreamModel: j.UpstreamModel,
			Effort: j.Config.Effort, Interval: s.evidence.Scope.Interval, ScheduledFor: c.ScheduledFor,
			WindowEnd: c.WindowEnd, FinishedAt: c.FinishedAt, Report: report,
		}, c.FinishedAt)
		if replay.LastAttempt == nil || *replay.LastAttempt != c {
			return candy.ErrConflict
		}
	}
	if replay.Decision != s.decision || !slices.Equal(replay.Chain, s.evidence.Chain) {
		return candy.ErrConflict
	}
	return nil
}
