package repository

import (
	"context"
	"database/sql"
	jsonv1 "encoding/json"
	"encoding/json/v2"
	"errors"
	"math"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

type candyEvaluationRepository struct{ db *sql.DB }

func NewCandyEvaluationRepository(db *sql.DB) candy.Store {
	return &candyEvaluationRepository{db: db}
}

// Claim and ArmDispatch each start a fresh database-clock lease. The latter
// covers a 90s call plus bounded finalization. Reads and cancellation never
// renew it, so an abandoned sender cannot keep the account busy indefinitely.
const (
	candyLease      = "clock_timestamp() + INTERVAL '2 minutes'"
	candyCutoff     = "NOW() - INTERVAL '90 days'"
	candyLiveOwners = "a.deleted_at IS NULL AND u.deleted_at IS NULL AND u.role='admin' AND u.status='active'"
	candyVisible    = `EXISTS (SELECT 1 FROM accounts a, users u
		WHERE a.id=r.account_id AND u.id=r.admin_id AND ` + candyLiveOwners + ")"
	candyRetained    = "(r.created_at >= " + candyCutoff + " OR r.lease_until IS NOT NULL)"
	candySourceScope = "(($4::bigint=0 AND r.monitor_run_id IS NULL) OR ($4::bigint>0 AND r.monitor_run_id=$4::bigint))"
	candyScope       = "r.id=$1 AND r.account_id=$2 AND r.admin_id=$3 AND " + candySourceScope + " AND " + candyRetained + " AND " + candyVisible
	candyReportCols  = "id, account_id, admin_id, model, upstream_model, effort, mode, planned, status, created_at, updated_at"
)

// Only the application can supply the SQL scopes below. A single report lookup
// may not mutate another owner's report. Creation must also reclaim a stale
// lease left by a different administrator on the same account.
func expireCandyLeases(ctx context.Context, db sqlExecutor, scope string, args ...any) error {
	_, err := db.ExecContext(ctx, `
		WITH stale AS (
			UPDATE candy_evaluation_reports r
			SET status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'expired' END,
			    lease_until=NULL, updated_at=clock_timestamp()
			WHERE status IN ('running','cancelling') AND lease_until <= statement_timestamp()
			  AND `+scope+`
			RETURNING id, status
		)
		UPDATE candy_evaluation_rounds q
		SET status=CASE WHEN stale.status='cancelled' THEN 'cancelled' ELSE 'failed' END,
		    error_code=CASE WHEN stale.status='cancelled' THEN 'cancelled' ELSE 'interrupted' END
		FROM stale WHERE q.report_id=stale.id AND q.status='running'`, args...)
	return err
}

// Opportunistic, bounded maintenance on successful creation. Sweep abandoned
// reports even if their owners never return, then remove only old terminal
// reports. Cascading FKs delete at most 20 small, bounded rounds per report.
func maintainCandyHistory(ctx context.Context, tx *sql.Tx) error {
	err := expireCandyLeases(ctx, tx, `r.id IN (
		SELECT id FROM candy_evaluation_reports
		WHERE status IN ('running','cancelling') AND lease_until <= statement_timestamp()
		ORDER BY lease_until LIMIT 32 FOR UPDATE SKIP LOCKED
	)`)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		DELETE FROM candy_evaluation_reports WHERE id IN (
			SELECT id FROM candy_evaluation_reports
			WHERE created_at < `+candyCutoff+` AND lease_until IS NULL AND monitor_run_id IS NULL
			ORDER BY created_at LIMIT 32 FOR UPDATE SKIP LOCKED
		)`)
	return err
}

// A soft deletion leaves both FKs intact. Check live owners separately; a
// rate-limited or no longer schedulable account may still have visible history.
func checkCandyOwners(ctx context.Context, tx *sql.Tx, accountID, adminID int64, lock bool) error {
	query := `SELECT 1 FROM accounts a, users u WHERE a.id=$1 AND u.id=$2 AND ` + candyLiveOwners
	if lock {
		query += " FOR SHARE"
	}
	var found int
	err := tx.QueryRowContext(ctx, query, accountID, adminID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	return err
}

func (r *candyEvaluationRepository) Create(ctx context.Context, plan candy.Report) (*candy.Report, error) {
	// Automatic reports are inserted with their run and reservations, never
	// by the manual create/replay endpoint.
	if candy.MonitorRunID(ctx) != 0 {
		return nil, candy.ErrNotFound
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkCandyOwners(ctx, tx, plan.AccountID, plan.AdminID, true); err != nil {
		return nil, err
	}
	if err := expireCandyLeases(ctx, tx, "r.account_id=$1", plan.AccountID); err != nil {
		return nil, err
	}
	if plan.UpstreamModel == "" {
		plan.UpstreamModel = plan.Model
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_reports (id, account_id, admin_id, model, upstream_model, effort, mode, planned, status, lease_until, monitor_run_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'running',`+candyLease+`,NULL)
		ON CONFLICT DO NOTHING`, plan.ID, plan.AccountID, plan.AdminID, plan.Model, plan.UpstreamModel, plan.Effort, plan.Mode, plan.Planned)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 1 {
		if err := maintainCandyHistory(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	report, err := r.read(ctx, plan.Key())
	if errors.Is(err, candy.ErrNotFound) {
		return nil, candy.ErrConflict // busy account or ID belonging to another scope
	}
	if err != nil {
		return nil, err
	}
	// Compare only client settings. A replay returns the original effective
	// model. A fresh dispatch must revalidate it against the current mapping.
	if report.Model != plan.Model || report.Effort != plan.Effort || report.Mode != plan.Mode || report.Planned != plan.Planned {
		return nil, candy.ErrConflict
	}
	return report, nil
}

func (r *candyEvaluationRepository) Get(ctx context.Context, key candy.Key) (*candy.Report, error) {
	if err := expireCandyLeases(ctx, r.db, candyScope, key.ID, key.AccountID, key.AdminID, candy.MonitorRunID(ctx)); err != nil {
		return nil, err
	}
	return r.read(ctx, key)
}

// One statement keeps the report state and its ordered rounds on the same snapshot.
func (r *candyEvaluationRepository) read(ctx context.Context, key candy.Key) (*candy.Report, error) {
	return scanCandyReport(r.db.QueryRowContext(ctx, `
		SELECT `+candyReportCols+`,
		       (SELECT json_agg(q ORDER BY q.number) FROM candy_evaluation_rounds q WHERE q.report_id=r.id)
		FROM candy_evaluation_reports r WHERE `+candyScope, key.ID, key.AccountID, key.AdminID, candy.MonitorRunID(ctx)))
}

// Preserve the existing round decoder's semantics. Only optional diagnostics
// may be discarded independently when their stored shape is invalid.
var candyReportOptions = json.JoinOptions(jsonv1.DefaultOptionsV1(),
	json.WithUnmarshalers(json.UnmarshalFunc(func(data []byte, dst **candy.RateLimit) error {
		*dst = candy.DecodeRateLimit(data)
		return nil
	})))

func scanCandyReport(row scannable) (*candy.Report, error) {
	report := candy.Report{Rounds: []candy.Round{}}
	var rounds []byte
	err := row.Scan(&report.ID, &report.AccountID, &report.AdminID, &report.Model, &report.UpstreamModel, &report.Effort,
		&report.Mode, &report.Planned, &report.Status, &report.CreatedAt, &report.UpdatedAt, &rounds)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, candy.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(rounds) != 0 {
		if err := json.Unmarshal(rounds, &report.Rounds, candyReportOptions); err != nil {
			return nil, err
		}
		for i := range report.Rounds {
			q := &report.Rounds[i]
			if q.RateLimit != nil {
				q.SetRateLimit(q.RateLimit)
			}
		}
	}
	report.Summarize()
	return &report, nil
}

func (r *candyEvaluationRepository) List(ctx context.Context, accountID, adminID int64, page, pageSize int) ([]candy.Report, int64, error) {
	if candy.MonitorRunID(ctx) != 0 {
		return nil, 0, candy.ErrNotFound
	}
	if page < 1 || pageSize < 1 || pageSize > 100 || page > math.MaxInt/pageSize {
		return nil, 0, candy.ErrConflict
	}
	if err := expireCandyLeases(ctx, r.db, "r.account_id=$1 AND r.admin_id=$2 AND r.monitor_run_id IS NULL AND "+candyVisible, accountID, adminID); err != nil {
		return nil, 0, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkCandyOwners(ctx, tx, accountID, adminID, false); err != nil {
		return nil, 0, err
	}
	const source = " FROM candy_evaluation_reports r WHERE account_id=$1 AND admin_id=$2 AND r.monitor_run_id IS NULL AND " + candyRetained
	var total int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+source, accountID, adminID).Scan(&total); err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	if int64(offset) >= total {
		return []candy.Report{}, total, tx.Commit()
	}
	// Limit the parents first, then read only the counters on this page. A
	// deep offset must not aggregate skipped reports or read any answer text.
	rows, err := tx.QueryContext(ctx, `
		SELECT `+candyReportCols+`,
		       (SELECT json_agg(json_build_object('kind',kind,'called',called,'status',status,'dispatch_uncertain',dispatch_uncertain))
		        FROM candy_evaluation_rounds q WHERE q.report_id=r.id)
		FROM (SELECT `+candyReportCols+source+`
		      ORDER BY created_at DESC, id DESC LIMIT $3 OFFSET $4) r
		ORDER BY created_at DESC, id DESC`, accountID, adminID, pageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	reports := []candy.Report{}
	for rows.Next() {
		report, err := scanCandyReport(rows)
		if err != nil {
			return nil, 0, err
		}
		report.Rounds = nil
		reports = append(reports, *report)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return reports, total, tx.Commit()
}

func (r *candyEvaluationRepository) IsRunning(ctx context.Context, key candy.Key) (bool, error) {
	var active bool
	err := r.db.QueryRowContext(ctx, `
		SELECT status='running' AND lease_until > clock_timestamp()
		FROM candy_evaluation_reports r WHERE `+candyScope, key.ID, key.AccountID, key.AdminID, candy.MonitorRunID(ctx)).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, candy.ErrNotFound
	}
	return active, err
}

// All writers lock the scoped parent before touching a round. Nothing holds
// this transaction open while waiting for the model or another HTTP request.
func (r *candyEvaluationRepository) change(ctx context.Context, key candy.Key, beforeLock func(*sql.Tx) error, apply func(*sql.Tx, string, int) (string, error)) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// Monitor operations lock settings, policy, run and reservations before
	// the report, matching the ordering of pause/revoke/stop transactions.
	if beforeLock != nil {
		if err := beforeLock(tx); err != nil {
			return err
		}
	}
	runID := candy.MonitorRunID(ctx)
	var status string
	var planned int
	var stale bool
	err = tx.QueryRowContext(ctx, `
		SELECT status, planned, COALESCE(lease_until <= clock_timestamp(), false)
		FROM candy_evaluation_reports r WHERE `+candyScope+" FOR UPDATE", key.ID, key.AccountID, key.AdminID, runID).
		Scan(&status, &planned, &stale)
	if errors.Is(err, sql.ErrNoRows) {
		return candy.ErrNotFound
	}
	if err != nil {
		return err
	}
	if stale {
		// Never commit a budget change made before discovering an expired
		// report. Recovery rechecks the scoped lease in a separate statement.
		if err := tx.Rollback(); err != nil {
			return err
		}
		if err := expireCandyLeases(ctx, r.db, candyScope, key.ID, key.AccountID, key.AdminID, runID); err != nil {
			return err
		}
		return candy.ErrConflict
	}
	next, err := apply(tx, status, planned)
	if err != nil {
		return err
	}
	if next != "" {
		// A lock wait can cross the deadline, so check again at the actual
		// transition. On failure roll back the round change too.
		err = candyChanged(tx.ExecContext(ctx, `
			UPDATE candy_evaluation_reports r SET status=$5::varchar, updated_at=clock_timestamp(),
			       lease_until=CASE WHEN $5::varchar='running' THEN `+candyLease+` WHEN $5::varchar='cancelling' THEN lease_until END
			WHERE `+candyScope+` AND lease_until > clock_timestamp()`, key.ID, key.AccountID, key.AdminID, runID, next))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func candyChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return candy.ErrConflict
	}
	return err
}

func (r *candyEvaluationRepository) Claim(ctx context.Context, key candy.Key, round candy.Round) error {
	return r.change(ctx, key, nil, func(tx *sql.Tx, status string, planned int) (string, error) {
		if status != "running" || round.Number < 1 || round.Number > planned {
			return "", candy.ErrConflict
		}
		if round.Kind == "fixed" && round.Numbers != candy.Fixed() {
			return "", candy.ErrConflict
		}
		err := candyChanged(tx.ExecContext(ctx, `
			INSERT INTO candy_evaluation_rounds (report_id, number, kind, version, numbers, prompt, expected, circles, stars, status)
			SELECT $1,$2,$3::varchar,$4,$5,$6,$7,$8,$9,'running'
			FROM candy_evaluation_reports r
			WHERE r.id=$1 AND r.account_id=$10 AND r.admin_id=$11
			    AND $3::varchar = CASE WHEN r.mode='fixed' OR (r.mode='mixed' AND $2::smallint=1) THEN 'fixed' ELSE 'random' END
			    AND (SELECT COUNT(*) FROM candy_evaluation_rounds WHERE report_id=$1 AND status <> 'running') = $2::smallint - 1
			    AND ($3::varchar <> 'random' OR NOT EXISTS (
			        SELECT 1 FROM candy_evaluation_rounds WHERE report_id=$1 AND numbers=$5::smallint[]))
			ON CONFLICT DO NOTHING`, key.ID, round.Number, round.Kind, round.Version, pq.Array(round.Numbers[:]),
			round.Prompt, round.Expected, round.Circles, round.Stars, key.AccountID, key.AdminID))
		return "running", err
	})
}

// ArmDispatch commits the only permission to send. A lost acknowledgement or
// a crash after this point cannot make the same round eligible for a retry.
func (r *candyEvaluationRepository) ArmDispatch(ctx context.Context, key candy.Key, number int) error {
	err := r.armDispatch(ctx, key, number, false)
	if err != errCandyArmRolledBack {
		return err
	}
	// No permission was issued. Give the ordinary writer one short turn
	// without holding a DB connection or any locks. Re-run all checks
	// within the existing preflight deadline; never retry a commit.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(40 * time.Millisecond):
		return r.armDispatch(ctx, key, number, true)
	}
}

func (r *candyEvaluationRepository) armDispatch(ctx context.Context, key candy.Key, number int, retry bool) error {
	var authorize func(*sql.Tx) error
	if runID := candy.MonitorRunID(ctx); runID > 0 {
		authorize = func(tx *sql.Tx) error {
			// Check visibility without taking a report lock out of order. The
			// same scope is revalidated under lock in change before committing.
			var found int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM candy_evaluation_reports r WHERE `+candyScope, key.ID, key.AccountID, key.AdminID, runID).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				return candy.ErrNotFound
			}
			if err != nil {
				return err
			}
			return armCandyMonitorDispatch(ctx, tx, runID, key, number, retry)
		}
	}
	return r.change(ctx, key, authorize, func(tx *sql.Tx, status string, _ int) (string, error) {
		if status == "cancelled" || status == "cancelling" {
			return "", candy.ErrCancelled
		}
		if status != "running" {
			return "", candy.ErrConflict
		}
		err := candyChanged(tx.ExecContext(ctx, `
			UPDATE candy_evaluation_rounds SET dispatch_uncertain=true
			WHERE report_id=$1 AND number=$2 AND status='running' AND NOT called AND NOT dispatch_uncertain`, key.ID, number))
		return "running", err
	})
}

// MarkCalled records an observed dispatch, not a reservation. Cancellation
// might have committed between handing off the request and this confirmation.
func (r *candyEvaluationRepository) MarkCalled(ctx context.Context, key candy.Key, number int) error {
	return r.change(ctx, key, nil, func(tx *sql.Tx, status string, _ int) (string, error) {
		if status == "cancelled" {
			return "", candy.ErrCancelled
		}
		if status != "running" && status != "cancelling" {
			return "", candy.ErrConflict
		}
		err := candyChanged(tx.ExecContext(ctx, `
			UPDATE candy_evaluation_rounds SET called=true, dispatch_uncertain=false
			WHERE report_id=$1 AND number=$2 AND status='running' AND dispatch_uncertain AND NOT called`, key.ID, number))
		if status == "cancelling" && errors.Is(err, candy.ErrConflict) {
			return "", candy.ErrCancelled
		}
		return status, err
	})
}

func (r *candyEvaluationRepository) Finish(ctx context.Context, key candy.Key, round candy.Round) (*candy.Report, error) {
	err := r.change(ctx, key, nil, func(tx *sql.Tx, status string, planned int) (string, error) {
		if (status != "running" && status != "cancelling") || round.Status == "running" {
			return "", candy.ErrConflict
		}
		next := "running"
		if status == "cancelling" || round.Status == "cancelled" {
			next = "cancelled"
			round = candy.Round{
				Number: round.Number, Status: "cancelled", ErrorCode: "cancelled",
				Called: round.Called, DispatchUncertain: round.DispatchUncertain, ElapsedMS: round.ElapsedMS,
			}
		} else if round.Number == planned {
			next = "completed"
		}
		round.SetRateLimit(round.RateLimit)
		var detail any
		if round.RateLimit != nil {
			encoded, err := json.Marshal(round.RateLimit)
			if err != nil {
				return "", err
			}
			detail = string(encoded)
		}
		// Never downgrade a confirmed call. If its confirmation failed, the
		// worker can record it here, but only for a previously armed round.
		// A known pre-send exit clears the reservation without counting a call.
		err := candyChanged(tx.ExecContext(ctx, `
			UPDATE candy_evaluation_rounds
			SET status=$3, answer=$4, output=$5, error_code=$6, model=$7, effort=$8,
			    elapsed_ms=$9, input_tokens=$10, output_tokens=$11, reasoning_tokens=$12,
			    called=called OR $13, dispatch_uncertain=dispatch_uncertain AND NOT $13 AND $14,
			    rate_limit=$15::jsonb
			WHERE report_id=$1 AND number=$2 AND status='running'
			    AND (called OR dispatch_uncertain OR NOT ($13 OR $14))`,
			key.ID, round.Number, round.Status, round.Answer, round.Output, round.ErrorCode, round.Model, round.Effort,
			round.ElapsedMS, round.InputTokens, round.OutputTokens, round.ReasoningTokens, round.Called, round.DispatchUncertain, detail))
		return next, err
	})
	if round.Status != "running" && (errors.Is(err, candy.ErrNotFound) || errors.Is(err, candy.ErrConflict)) {
		// Revocation can race with dispatch or with the last guarded write.
		// Release the exact in-flight round without storing or returning output.
		if closed, closeErr := r.interruptRevoked(ctx, key, round); closeErr != nil {
			return nil, closeErr
		} else if closed {
			return nil, candy.ErrNotFound
		}
	}
	if err != nil {
		return nil, err
	}
	return r.read(ctx, key)
}

func (r *candyEvaluationRepository) interruptRevoked(ctx context.Context, key candy.Key, round candy.Round) (bool, error) {
	result, err := r.db.ExecContext(ctx, `
		WITH revoked AS (
			UPDATE candy_evaluation_reports r
			SET status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'expired' END,
			    lease_until=NULL, updated_at=clock_timestamp()
			WHERE r.id=$1 AND r.account_id=$2 AND r.admin_id=$3 AND `+candySourceScope+` AND status IN ('running','cancelling')
			  AND NOT `+candyVisible+`
			  AND EXISTS (SELECT 1 FROM candy_evaluation_rounds WHERE report_id=r.id AND number=$5 AND status='running')
			RETURNING id, status
		)
		UPDATE candy_evaluation_rounds q
		SET status=CASE WHEN revoked.status='cancelled' THEN 'cancelled' ELSE 'failed' END,
		    error_code=CASE WHEN revoked.status='cancelled' THEN 'cancelled' ELSE 'interrupted' END,
		    called=q.called OR (q.dispatch_uncertain AND $6),
		    dispatch_uncertain=q.dispatch_uncertain AND NOT $6 AND $7
		FROM revoked WHERE q.report_id=revoked.id AND q.number=$5 AND q.status='running'`,
		key.ID, key.AccountID, key.AdminID, candy.MonitorRunID(ctx), round.Number, round.Called, round.DispatchUncertain)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r *candyEvaluationRepository) Cancel(ctx context.Context, key candy.Key) (*candy.Report, error) {
	err := r.change(ctx, key, nil, func(tx *sql.Tx, status string, _ int) (string, error) {
		if status != "running" {
			return "", nil
		}
		var pending bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(SELECT 1 FROM candy_evaluation_rounds WHERE report_id=$1 AND status='running')`, key.ID).Scan(&pending)
		if pending {
			return "cancelling", err
		}
		return "cancelled", err
	})
	if errors.Is(err, candy.ErrConflict) {
		return r.Get(ctx, key)
	}
	if err != nil {
		return nil, err
	}
	return r.read(ctx, key)
}
