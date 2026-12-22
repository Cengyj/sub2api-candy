package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// Only the two selected reports contribute round counters. No prompt, answer,
// credentials, observation text or other administrator's record is projected.
// This is a read-only view: a stale lease is shown as it would be recovered
// by the writer, even if no one has opened the original report since expiry.
const candyManualProjection = `
	SELECT json_build_object(
	    'id',r.id, 'account_id',r.account_id, 'model',r.model,
	    'upstream_model',r.upstream_model, 'effort',r.effort,
	    'mode',r.mode, 'planned',r.planned, 'created_at',r.created_at,
	    'updated_at',CASE WHEN r.lease_until<=statement_timestamp() THEN r.lease_until ELSE r.updated_at END,
	    'status',CASE WHEN r.lease_until<=statement_timestamp()
	                  THEN CASE WHEN r.status='cancelling' THEN 'cancelled' ELSE 'expired' END
	                  ELSE r.status END,
	    'rounds',(SELECT json_agg(json_build_object(
	                'kind',q.kind, 'called',q.called, 'dispatch_uncertain',q.dispatch_uncertain,
	                'status',CASE WHEN q.status='running' AND r.lease_until<=statement_timestamp()
	                              THEN CASE WHEN r.status='cancelling' THEN 'cancelled' ELSE 'failed' END
	                              ELSE q.status END))
	              FROM candy_evaluation_rounds q WHERE q.report_id=r.id))
	FROM candy_evaluation_reports r
	WHERE r.admin_id=$1 AND r.account_id=a.id AND r.monitor_run_id IS NULL
	  AND (r.created_at >= ` + candyCutoff + ` OR r.lease_until>statement_timestamp())
`

const candyManualLatest = " ORDER BY r.created_at DESC, r.id DESC LIMIT 1"

// The last attempt and the latest completed, scorable report can differ.
// Both index lookups share the statement snapshot and the same owner filter.
const candyManualSummariesSQL = `
	SELECT a.id,
	       (` + candyManualProjection + candyManualLatest + `),
	       (` + candyManualProjection + `
	        AND r.status='completed'
	        AND EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=r.id AND q.status IN ('correct','incorrect'))
	        AND NOT EXISTS (SELECT 1 FROM candy_evaluation_rounds q WHERE q.report_id=r.id AND q.dispatch_uncertain)
	       ` + candyManualLatest + `)
	FROM accounts a JOIN users u ON u.id=$1
	WHERE a.id=ANY($2::bigint[]) AND ` + candyLiveOwners

func candyManualSummaries(ctx context.Context, db sqlQueryer, adminID int64, accountIDs []int64) (map[int64]candy.ManualSummary, error) {
	if adminID <= 0 || candy.MonitorRunID(ctx) != 0 {
		return nil, candy.ErrNotFound
	}
	if len(accountIDs) > 100 {
		return nil, candy.ErrInvalid
	}
	for _, id := range accountIDs {
		if id <= 0 {
			return nil, candy.ErrInvalid
		}
	}
	summaries := make(map[int64]candy.ManualSummary, len(accountIDs))
	if len(accountIDs) == 0 {
		return summaries, nil
	}
	rows, err := db.QueryContext(ctx, candyManualSummariesSQL, adminID, pq.Array(accountIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var attempt, valid []byte
		if err := rows.Scan(&id, &attempt, &valid); err != nil {
			return nil, err
		}
		latest, err := scanManualProjection(attempt, adminID, id)
		if err != nil {
			return nil, err
		}
		scored, err := scanManualProjection(valid, adminID, id)
		if err != nil {
			return nil, err
		}
		summaries[id] = candy.ManualSummary{LastAttempt: latest, LastValid: scored}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return summaries, nil
}

func scanManualProjection(data []byte, adminID, accountID int64) (*candy.Report, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var report candy.Report
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, err
	}
	if report.AccountID != accountID {
		return nil, candy.ErrNotFound
	}
	report.AdminID = adminID
	report.Summarize()
	report.Rounds = nil
	return &report, nil
}
