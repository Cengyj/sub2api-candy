package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

// Read uses one read-only snapshot for permissions, clocks, counts, and data.
// In particular, a list refresh cannot renew a lease or change a disposition.
func (r *candyMonitorRepository) Read(ctx context.Context, adminID int64, cmd candy.MonitorCommand) (any, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	value, err := readMonitor(ctx, tx, adminID, cmd)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return value, nil
}

type monitorReader struct {
	db      sqlQueryer
	adminID int64
	now     time.Time
	enabled bool
}

func readMonitor(ctx context.Context, db sqlQueryer, adminID int64, cmd candy.MonitorCommand) (any, error) {
	if adminID <= 0 || candy.MonitorRunID(ctx) != 0 {
		return nil, candy.ErrNotFound
	}
	switch cmd.Op {
	case "summaries":
		if len(cmd.AccountIDs) == 0 || len(cmd.AccountIDs) > 100 || (cmd.SummaryView != "" && cmd.SummaryView != "trend") {
			return nil, candy.ErrInvalid
		}
	case "policies", "runs", "actions":
		if cmd.ID != 0 || cmd.PageSize <= 0 || cmd.PageSize > 100 || cmd.Page <= 0 || cmd.Page > math.MaxInt/cmd.PageSize ||
			cmd.AccountID < 0 || cmd.GroupID < 0 || cmd.PolicyID < 0 || !cmd.ValidNameFilters() {
			return nil, candy.ErrInvalid
		}
	case "policy", "run", "action":
		if cmd.ID <= 0 {
			return nil, candy.ErrInvalid
		}
		cmd.Page, cmd.PageSize = 1, 1
	default:
		return nil, candy.ErrInvalid
	}
	reader := monitorReader{db: db, adminID: adminID}
	var enabled sql.NullBool
	err := scanSingleRow(ctx, db, `
		SELECT NOW(),s.enabled FROM users u LEFT JOIN candy_monitor_settings s ON s.singleton
		WHERE u.id=$1 AND u.deleted_at IS NULL AND u.role='admin' AND u.status='active'`,
		[]any{adminID}, &reader.now, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, candy.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !enabled.Valid {
		return nil, candy.ErrUnavailable
	}
	reader.enabled = enabled.Bool
	switch cmd.Op {
	case "summaries":
		if cmd.SummaryView == "trend" {
			return reader.trends(ctx, cmd.AccountIDs)
		}
		return reader.summaries(ctx, cmd.AccountIDs)
	case "policies", "policy":
		return reader.policies(ctx, cmd)
	case "runs", "run":
		page, err := monitorReadPage(ctx, reader, cmd, monitorRunFields, monitorRunSource, "r.id DESC", reader.scanMonitorRun)
		if err != nil {
			return nil, err
		}
		if cmd.ID == 0 {
			return page, nil
		}
		run := &page.Items[0]
		if run.Result != nil && run.Result.ReportID != "" {
			if err := reader.loadReport(ctx, run); err != nil {
				return nil, err
			}
		}
		return run, nil
	default:
		return reader.actions(ctx, cmd)
	}
}

// All fragments come from the repository's static queries. The same owner
// and visibility predicates apply to total, page and single-object requests.
func monitorReadPage[T any](ctx context.Context, r monitorReader, cmd candy.MonitorCommand, fields, source, order string, scan func(scannable, *T) error) (*candy.MonitorPage[T], error) {
	source, status := monitorListSource(cmd, source)
	args := []any{r.adminID, cmd.ID, cmd.AccountID, cmd.GroupID, cmd.PolicyID, service.AdminComplianceVersion, status,
		monitorNamePattern(cmd.AccountName), monitorNamePattern(cmd.GroupName), monitorNamePattern(cmd.PolicyName)}
	page := &candy.MonitorPage[T]{Items: make([]T, 0, cmd.PageSize), Page: cmd.Page, PageSize: cmd.PageSize}
	if cmd.ID == 0 {
		if err := scanSingleRow(ctx, r.db, "SELECT count(*) "+source, args, &page.Total); err != nil {
			return nil, err
		}
		if page.Total <= (cmd.Page-1)*cmd.PageSize {
			return page, nil
		}
	}
	args = append(args, cmd.PageSize, (cmd.Page-1)*cmd.PageSize)
	rows, err := r.db.QueryContext(ctx, "SELECT "+fields+" "+source+" ORDER BY "+order+" LIMIT $11 OFFSET $12", args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var item T
		if err := scan(rows, &item); err != nil {
			return nil, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cmd.ID > 0 && len(page.Items) == 0 {
		return nil, candy.ErrNotFound
	}
	return page, nil
}

// Both manual summaries and completed automatic reports already have Stats.
// Only a single-run detail request can separately load the report body.
func monitorResult(report *candy.Report) *candy.MonitorResult {
	if report == nil {
		return nil
	}
	stats := report.Stats
	return &candy.MonitorResult{
		Status: report.Status, At: report.UpdatedAt, Model: report.Model, UpstreamModel: report.UpstreamModel,
		Effort: report.Effort, Mode: report.Mode, Planned: report.Planned, ReportID: report.ID,
		Calls: stats.Calls, Scored: stats.Scored, Correct: stats.Correct, Incorrect: stats.Incorrect,
		Failed: stats.Failed, Ungradable: stats.Ungradable, Cancelled: stats.Cancelled,
		DispatchUncertain: stats.DispatchUncertain,
	}
}

// A multi-round observation can contain unrelated failures. Its detail
// keeps each round's cause, but the list must not attribute one to the run.
func singleLimitedResult(r *candy.MonitorResult) bool {
	return r != nil && r.Status == "failed" && r.Reason == "rate_limited" && r.Planned == 1 &&
		r.Calls == 1 && r.Failed == 1 && r.DispatchUncertain == 0 && r.Cancelled == 0 &&
		r.Scored == 0 && r.Correct == 0 && r.Incorrect == 0 && r.Ungradable == 0
}

func attachMonitorLimit(result *candy.MonitorResult, report *candy.Report) {
	if !singleLimitedResult(result) || report == nil || report.Status != "completed" ||
		report.Planned != 1 || len(report.Rounds) != 1 || result.ReportID == "" || report.ID != result.ReportID {
		return
	}
	q := report.Rounds[0]
	if q.Number == 1 {
		q.SetRateLimit(q.RateLimit)
		result.RateLimit = q.RateLimit
	}
}

// Mirror monitorCurrentGrant in every projection. Revocation and regrant
// between worker ticks must not revive an old recommendation or permission.
const monitorPolicyGrantJoin = `
	LEFT JOIN candy_monitor_authority auth ON auth.admin_id=p.admin_id
	CROSS JOIN LATERAL (SELECT COALESCE(
	    p.deleted_at IS NULL AND p.grant_epoch=COALESCE(auth.epoch,0) AND p.compliance_version=compliance.version,FALSE) AS grant_valid) checked`

const monitorReadGrantJoin = `CROSS JOIN (SELECT $6::text AS version) compliance` + monitorPolicyGrantJoin

const monitorPolicyState = `CASE WHEN p.state='enabled' AND p.expires_at<=NOW() THEN 'expired'
	WHEN p.state='enabled' AND NOT checked.grant_valid THEN 'paused' ELSE p.state END`
const monitorPolicyFields = `p.id,p.version,` + monitorPolicyState + `,p.config,p.expires_at,
	CASE WHEN checked.grant_valid THEN p.removal_until END,p.created_at,p.updated_at,
	COALESCE(sg.name,''),COALESCE(tg.name,'')`
const monitorPolicySource = `
	FROM candy_monitor_policies p
	LEFT JOIN groups sg ON sg.id=p.group_id AND sg.deleted_at IS NULL
	LEFT JOIN groups tg ON tg.id=(p.config->>'target_group_id')::bigint AND tg.deleted_at IS NULL
	` + monitorReadGrantJoin + `
	WHERE p.admin_id=$1 AND p.deleted_at IS NULL AND ($2::bigint=0 OR p.id=$2)
	  AND ($3::bigint=0 OR EXISTS (SELECT 1 FROM candy_monitor_targets t WHERE t.policy_id=p.id AND t.account_id=$3))
	  AND ($4::bigint=0 OR p.group_id=$4) AND ($5::bigint=0 OR p.id=$5)
	  AND ($7::text='' OR ` + monitorPolicyState + `=$7)
	  AND ($8::text='' OR EXISTS (
	      SELECT 1 FROM candy_monitor_targets t JOIN accounts a ON a.id=t.account_id AND a.deleted_at IS NULL
	      WHERE t.policy_id=p.id AND a.name ILIKE $8))
	  AND ($9::text='' OR sg.name ILIKE $9) AND ($10::text='' OR p.name ILIKE $10)`

func (r monitorReader) policies(ctx context.Context, cmd candy.MonitorCommand) (any, error) {
	page, err := monitorReadPage(ctx, r, cmd, monitorPolicyFields, monitorPolicySource, "p.id DESC", func(row scannable, p *candy.MonitorPolicy) error {
		var data []byte
		if err := row.Scan(&p.ID, &p.Version, &p.State, &data, &p.ExpiresAt, &p.RemovalUntil, &p.CreatedAt, &p.UpdatedAt,
			&p.GroupName, &p.TargetGroupName); err != nil {
			return err
		}
		p.Targets = []candy.MonitorTarget{}
		if err := json.Unmarshal(data, &p.Config); err != nil {
			return err
		}
		if p.Config.Continuous() {
			// A continuous schedule has no user-facing expiry or removal grant.
			p.ExpiresAt, p.RemovalUntil = nil, nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(page.Items) > 0 {
		ids := make([]int64, 0, len(page.Items))
		policies := make(map[int64]*candy.MonitorPolicy, len(page.Items))
		for i := range page.Items {
			p := &page.Items[i]
			ids = append(ids, p.ID)
			policies[p.ID] = p
		}
		err = r.targets(ctx, ids, false, func(t monitorTargetRow) {
			p := policies[t.policyID]
			p.Targets = append(p.Targets, t.MonitorTarget)
		})
		if err != nil {
			return nil, err
		}
	}
	if cmd.ID != 0 {
		return &page.Items[0], nil
	}
	return page, nil
}

// Match both directions of the link, including the account and admin. An
// expired report or corrupt cached JSON must never become a detail link.
const monitorRunReportJoin = `
	LEFT JOIN candy_evaluation_reports er ON er.id=r.report_id AND er.monitor_run_id=r.id
	 AND er.admin_id=r.admin_id AND er.account_id=r.account_id
	 AND er.created_at >= ` + candyCutoff

const monitorRunSource = `
	FROM candy_monitor_runs r
	JOIN candy_monitor_policies p ON p.id=r.policy_id AND p.admin_id=r.admin_id
	LEFT JOIN candy_monitor_revisions v ON v.policy_id=r.policy_id AND v.version=r.version
	JOIN accounts a ON a.id=r.account_id AND a.deleted_at IS NULL
	LEFT JOIN groups sg ON sg.id=r.group_id AND sg.deleted_at IS NULL
	` + monitorReadGrantJoin + monitorRunReportJoin + `
	WHERE r.admin_id=$1 AND ($2::bigint=0 OR r.id=$2)
	  AND ($3::bigint=0 OR r.account_id=$3) AND ($4::bigint=0 OR r.group_id=$4)
	  AND ($5::bigint=0 OR r.policy_id=$5) AND ($7::text='' OR r.status=$7)
	  AND ($8::text='' OR a.name ILIKE $8) AND ($9::text='' OR sg.name ILIKE $9)
	  AND ($10::text='' OR r.policy_name ILIKE $10)
	  AND (r.finished_at IS NULL OR r.finished_at >= ` + candyCutoff + `)`

// In-flight reports have no terminal projection. Only aggregate counters for
// this page are needed, never question text, answers, or provider errors.
const monitorRunProgress = `CASE WHEN er.id IS NOT NULL THEN (
	SELECT jsonb_build_object(
		'status',r.status, 'reason',r.reason, 'at',er.updated_at, 'model',er.model,
		'upstream_model',er.upstream_model, 'effort',er.effort, 'mode',er.mode, 'planned',er.planned,
		'calls',count(*) FILTER (WHERE q.called),
		'dispatch_uncertain',count(*) FILTER (WHERE q.dispatch_uncertain AND NOT q.called),
		'scored',count(*) FILTER (WHERE q.status IN ('correct','incorrect')),
		'correct',count(*) FILTER (WHERE q.status='correct'),
		'incorrect',count(*) FILTER (WHERE q.status='incorrect'),
		'failed',count(*) FILTER (WHERE q.status='failed'),
		'ungradable',count(*) FILTER (WHERE q.status='ungradable'),
		'cancelled',count(*) FILTER (WHERE q.status='cancelled'))
	FROM candy_evaluation_rounds q WHERE q.report_id=er.id)
	END`

const monitorRunFields = `r.id,r.policy_id,r.policy_name,r.account_id,r.group_id,r.origin,r.scheduled_for,
	r.finished_at,r.status,r.reason,r.decision,r.streak,
	COALESCE((v.config->>'interval_seconds')::int,0),COALESCE((v.config->>'failure_threshold')::int,0),
	p.deleted_at IS NOT NULL,COALESCE(CASE WHEN v.config ? 'interval_seconds' AND v.config->>'failure_action' IN ('pause','move')
	    THEN ` + monitorRevisionRecoveryMode + ` END,''),
 CASE WHEN checked.grant_valid AND r.version=p.version AND r.status='completed' AND r.origin<>'once'
           AND r.streak BETWEEN 1 AND 100 AND er.id IS NOT NULL
      THEN (` + monitorRecommendationProof + ` AND rv.id=r.id
            AND (t.action_id IS NULL OR act.retained_group_ids=` + monitorLiveGroupIDs + `)) END,
	COALESCE(er.id::text,''),
	COALESCE(r.result,` + monitorRunProgress + `),a.name,COALESCE(sg.name,''),r.version,` + monitorRunAction

func (r monitorReader) scanMonitorRun(row scannable, run *candy.MonitorRun) error {
	var reportID string
	var data, proof, action []byte
	if err := row.Scan(&run.ID, &run.PolicyID, &run.PolicyName, &run.AccountID, &run.GroupID, &run.Origin, &run.ScheduledFor,
		&run.FinishedAt, &run.Status, &run.Reason, &run.RecordedDecision, &run.RecordedStreak,
		&run.IntervalSeconds, &run.FailureThreshold, &run.PolicyDeleted, &run.RecoveryMode, &proof, &reportID, &data,
		&run.AccountName, &run.GroupName, &run.PolicyVersion, &action); err != nil {
		return err
	}
	if len(action) != 0 {
		// Only monitorRunAction's four fixed keys, never a stored JSON payload.
		if err := json.Unmarshal(action, run); err != nil {
			return err
		}
	}
	// Keep what was recorded at completion, even if a newer attempt in the
	// same revision has already interrupted the chain.
	run.Decision, run.Streak = candy.DecisionNone, 0
	var p monitorReadProof
	if r.enabled && len(proof) > 0 && json.Unmarshal(proof, &p) == nil &&
		p.current(r.now, run.PolicyID, run.AccountID, run.GroupID, run.RecordedDecision, run.RecordedStreak) &&
		p.matchesReport(run.ID, reportID) {
		run.Decision, run.Streak = run.RecordedDecision, run.RecordedStreak
	}
	var err error
	run.Result, err = scanMonitorResult(data, run.ID, reportID, run.Reason)
	return err
}

// Only the owner-checked, bidirectional link may become a detail link.
func scanMonitorResult(data []byte, runID int64, reportID, runReason string) (*candy.MonitorResult, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var result candy.MonitorResult
	if err := jsonv2.Unmarshal(data, &result, candyReportOptions); err != nil {
		return nil, err
	}
	if result.RateLimit != nil && (!singleLimitedResult(&result) || runReason != "rate_limited" ||
		result.RunID != runID || result.ReportID != reportID || reportID == "") {
		result.RateLimit = nil
	}
	result.RunID, result.ReportID = runID, reportID
	if result.Status == "completed" {
		// Some writers serialize the scores before deciding whether the
		// evidence is acceptable. Only this run knows that outcome after a
		// pause or stop replaces the target's reason. Keep unknown refusals.
		result.Reason = monitorResultWarning(result.Reason)
		if warning := monitorResultWarning(runReason); warning != "" {
			result.Reason = warning
		}
		if result.Reason == "" && reportID == "" {
			result.Reason = "report_mismatch"
		}
	}
	return &result, nil
}

func monitorResultWarning(reason string) string {
	switch reason {
	case "collecting", "threshold_met", "score_reset", "observation_only":
		return ""
	default:
		return reason
	}
}

// Before showing a streak, verify the private projection is still about this
// policy, target and attempt. The current page never inherits another run's
// count. A full recommendation also needs the complete, fresh evidence chain.
func (p *monitorReadProof) current(now time.Time, policyID, accountID, groupID int64, decision string, streak int) bool {
	if streak != p.Streak || decision != p.Decision {
		return false
	}
	if p.Config.Continuous() {
		return p.currentContinuous(now, policyID, accountID, groupID)
	}
	e := p.Evidence
	if streak != e.Streak || decision != e.Decision ||
		!e.HasCurrentStreak(now) || e.LastValid.Sequence != p.Sequence {
		return false
	}
	j := service.CandyMonitorJob{PolicyID: policyID, AccountID: accountID, GroupID: groupID, ActionID: p.ActionID,
		Version: p.Version, Config: p.Config, RunMode: p.Mode, UpstreamModel: p.Upstream}
	scope := candy.EvidenceScope{AccountID: accountID, GroupID: groupID, PolicyID: policyID, Revision: p.Version,
		Model: p.Config.Model, UpstreamModel: p.Upstream, Effort: p.Config.Effort, Origin: candy.EvidenceScheduled,
		ConfigHash: monitorConfigHash(j, p.AccountGen, p.GroupGen), Version: candy.Version, Interval: 6 * time.Hour}
	if p.ActionID > 0 {
		if p.RemovedAt.IsZero() || !e.Chain[0].ScheduledFor.After(p.RemovedAt) {
			return false
		}
		scope.ActionID, scope.Origin = strconv.FormatInt(p.ActionID, 10), candy.EvidenceRetest
	}
	return e.Scope == scope
}

func (p *monitorReadProof) matchesReport(runID int64, reportID string) bool {
	if p.Config.Continuous() {
		return p.RunID == runID && p.ReportID == reportID
	}
	return p.Evidence.LastValid != nil && p.Evidence.LastValid.RunID == runID && p.Evidence.LastValid.ReportID == reportID
}

func (p *monitorReadProof) currentContinuous(now time.Time, policyID, accountID, groupID int64) bool {
	j := service.CandyMonitorJob{
		ID: p.RunID, AdminID: p.AdminID, PolicyID: policyID, AccountID: accountID, GroupID: groupID, ActionID: p.ActionID,
		Version: p.Version, Config: p.Config, RunMode: p.Mode, UpstreamModel: p.Upstream, ReportID: p.ReportID,
		Sequence: p.Sequence, Origin: p.Origin, ScheduledFor: p.ScheduledFor,
	}
	e := p.Continuous
	if !validContinuousSample(j) || !e.matches(j, p.AccountGen, p.GroupGen) || j.ReportID == "" ||
		e.Decision != p.Decision || e.Streak != p.Streak || e.LastSequence != j.Sequence ||
		e.RunIDs[e.Streak-1] != j.ID || !e.ScheduledFor.Equal(j.ScheduledFor) {
		return false
	}
	interval := time.Duration(j.Config.IntervalSeconds) * time.Second
	if p.FinishedAt.After(now) || continuousNextAfter(j.ScheduledFor, p.FinishedAt, interval).IsZero() ||
		!e.ExpiresAt.Equal(p.FinishedAt.Add(interval)) || !e.ExpiresAt.After(now) {
		return false
	}
	// Sequence counts real runs, while their scheduled times stay on the
	// original phase even when an earlier call spans more than one slot.
	span := j.ScheduledFor.Sub(p.FirstScheduledFor)
	if p.FirstScheduledFor.IsZero() || span < time.Duration(e.Streak-1)*interval || span%interval != 0 {
		return false
	}
	return j.ActionID == 0 || (!p.RemovedAt.IsZero() && p.FirstScheduledFor.After(p.RemovedAt))
}

// Load the ordered body on the same repeatable-read transaction as the run.
// Calling the manual report store here would open a second snapshot and
// perform lease recovery. Recheck both edges and the owner before scanning.
func (r monitorReader) loadReport(ctx context.Context, run *candy.MonitorRun) error {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+candyReportCols+`,
		       (SELECT json_agg(q ORDER BY q.number) FROM candy_evaluation_rounds q WHERE q.report_id=r.id)
		FROM candy_evaluation_reports r
		WHERE `+candyScope+` AND r.created_at>=`+candyCutoff+`
		  AND EXISTS (SELECT 1 FROM candy_monitor_runs m
		              WHERE m.id=r.monitor_run_id AND m.report_id=r.id AND m.admin_id=r.admin_id
		                AND m.account_id=r.account_id AND m.policy_id=$5 AND m.group_id=$6)`,
		run.Result.ReportID, run.AccountID, r.adminID, run.ID, run.PolicyID, run.GroupID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return candy.ErrNotFound
	}
	report, err := scanCandyReport(rows)
	if err != nil {
		return err
	}
	run.Report = report
	// A damaged optional cache field must not invalidate the whole report.
	// An owner-checked detail can use the round itself as the source.
	if run.Result.RateLimit != nil {
		run.Result.RateLimit = nil
		attachMonitorLimit(run.Result, report)
	}
	return rows.Err()
}
