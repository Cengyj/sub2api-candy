//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// A report link alone must never confer dispatch rights. These fixtures have
// no active monitor worker, policy authorization or budget reservation.
func insertCandyMonitorReport(t *testing.T, plan candy.Report, runID int64) {
	t.Helper()
	_, err := integrationDB.ExecContext(t.Context(), `
		INSERT INTO candy_evaluation_reports
		    (id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,lease_until,monitor_run_id)
		VALUES ($1,$2,$3,$4,$4,$5,$6,$7,'running',NOW()+INTERVAL '2 minutes',$8)`,
		plan.ID, plan.AccountID, plan.AdminID, plan.Model, plan.Effort, plan.Mode, plan.Planned, runID)
	require.NoError(t, err)
}

func requireCandyReportHidden(t *testing.T, ctx context.Context, store candy.Store, key candy.Key) {
	t.Helper()
	report, err := store.Get(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Nil(t, report)
	running, err := store.IsRunning(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.False(t, running)
	round := candyFixtureRound(1)
	require.ErrorIs(t, store.Claim(ctx, key, round), candy.ErrNotFound)
	require.ErrorIs(t, store.ArmDispatch(ctx, key, 1), candy.ErrNotFound)
	require.ErrorIs(t, store.MarkCalled(ctx, key, 1), candy.ErrNotFound)
	round.Status = "failed"
	got, err := store.Finish(ctx, key, round)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Nil(t, got)
	got, err = store.Cancel(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Nil(t, got)
}

func TestCandyEvaluationMonitorIsolation(t *testing.T) {
	ctx, store, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	runID := int64(1<<50) + plan.AccountID
	auto := candy.WithMonitorRun(ctx, runID)
	wrong := candy.WithMonitorRun(ctx, runID+1)
	insertCandyMonitorReport(t, plan, runID)
	key := plan.Key()
	read, err := store.Get(auto, key)
	require.NoError(t, err)
	require.Equal(t, key, read.Key())
	items, total, err := store.List(ctx, key.AccountID, key.AdminID, 1, 10)
	require.NoError(t, err)
	require.Empty(t, items)
	require.Zero(t, total)
	_, _, err = store.List(auto, key.AccountID, key.AdminID, 1, 10)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = store.Create(auto, plan)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = store.Create(ctx, plan)
	require.ErrorIs(t, err, candy.ErrConflict, "UUID collision cannot replay automatic data")
	manual := plan
	manual.ID = uuid.NewString()
	_, err = store.Create(ctx, manual)
	require.ErrorIs(t, err, candy.ErrConflict, "the account lease is shared across origins")

	requireCandyReportHidden(t, ctx, store, key)
	requireCandyReportHidden(t, wrong, store, key)
	require.NoError(t, store.Claim(auto, key, candyFixtureRound(1)))
	require.Error(t, store.ArmDispatch(auto, key, 1), "a valid link alone must not authorize a dispatch")
	requireCandyReportHidden(t, ctx, store, key)
	requireCandyReportHidden(t, wrong, store, key)
	got, err := store.Get(auto, key)
	require.NoError(t, err)
	require.Equal(t, "running", got.Status)
	require.Equal(t, []candy.Round{candyFixtureRound(1)}, got.Rounds)
	cancelled, err := store.Cancel(auto, key)
	require.NoError(t, err)
	require.Equal(t, "cancelling", cancelled.Status)
	_, err = store.Create(ctx, manual)
	require.ErrorIs(t, err, candy.ErrConflict)
	round := candyFixtureRound(1)
	round.Status = "failed"
	cancelled, err = store.Finish(context.WithoutCancel(auto), key, round)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	requireCandyReportHidden(t, ctx, store, key)
	_, err = store.Create(ctx, plan)
	require.ErrorIs(t, err, candy.ErrConflict, "terminal monitor plans cannot become manual replays")

	created, err := store.Create(ctx, manual)
	require.NoError(t, err)
	requireCandyReportHidden(t, auto, store, manual.Key())
	requireCandyReportHidden(t, candy.WithMonitorRun(ctx, 0), store, manual.Key())
	requireCandyReportHidden(t, candy.WithMonitorRun(ctx, -1), store, manual.Key())
	items, total, err = store.List(ctx, key.AccountID, key.AdminID, 1, 10)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.EqualValues(t, 1, total)
	require.Equal(t, created.ID, items[0].ID)
}

func TestCandyEvaluationMonitorScopedRecovery(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		name := "expired"
		if revoked {
			name = "revoked"
		}
		t.Run(name, func(t *testing.T) {
			ctx, store, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			runID := int64(1<<50) + plan.AccountID
			auto := candy.WithMonitorRun(ctx, runID)
			key, round := plan.Key(), candyFixtureRound(1)
			insertCandyMonitorReport(t, plan, runID)
			require.NoError(t, store.Claim(auto, key, round))
			if revoked {
				_, err := integrationDB.ExecContext(ctx, "UPDATE users SET status='disabled' WHERE id=$1", key.AdminID)
				require.NoError(t, err)
			} else {
				_, err := integrationDB.ExecContext(ctx, "UPDATE candy_evaluation_reports SET lease_until=NOW() WHERE id=$1", key.ID)
				require.NoError(t, err)
				items, total, err := store.List(ctx, key.AccountID, key.AdminID, 1, 10)
				require.NoError(t, err)
				require.Zero(t, total)
				require.Empty(t, items)
			}
			requireCandyReportHidden(t, ctx, store, key)
			requireCandyReportHidden(t, candy.WithMonitorRun(ctx, runID+1), store, key)
			readStatus := func() string {
				t.Helper()
				var status string
				require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT status FROM candy_evaluation_reports WHERE id=$1", key.ID).Scan(&status))
				return status
			}
			require.Equal(t, "running", readStatus(), "wrong-source calls must not mutate stale or revoked reports")
			if revoked {
				round.Status = "failed"
				got, err := store.Finish(auto, key, round)
				require.ErrorIs(t, err, candy.ErrNotFound)
				require.Nil(t, got)
			} else {
				got, err := store.Get(auto, key)
				require.NoError(t, err)
				require.Equal(t, "interrupted", got.Rounds[0].ErrorCode)
			}
			require.Equal(t, "expired", readStatus())
		})
	}
}

// Count calls across the repository boundary, including accidentally added
// owner lookups. A 100-account page must still be a single result set.
type candySummaryQueryCounter struct {
	sqlQueryer
	calls int
}

func (q *candySummaryQueryCounter) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.calls++
	return q.sqlQueryer.QueryContext(ctx, query, args...)
}

func TestCandyEvaluationManualSummaries(t *testing.T) {
	ctx, plan, other := t.Context(), candyFixture(t), candyFixture(t)
	counter := &candySummaryQueryCounter{sqlQueryer: integrationDB}
	list := func(adminID int64, ids ...int64) map[int64]candy.ManualSummary {
		t.Helper()
		before := counter.calls
		items, err := candyManualSummaries(ctx, counter, adminID, ids)
		require.NoError(t, err)
		require.Equal(t, before+1, counter.calls)
		return items
	}
	empty := list(plan.AdminID, plan.AccountID, other.AccountID, plan.AccountID)
	require.Len(t, empty, 2)
	require.Equal(t, candy.ManualSummary{}, empty[plan.AccountID])
	// Dense ties in created_at must be ordered by UUID. Other owners and
	// newer automatic results are deliberately more recent than all of them.
	validID := "f0000000-1234-4a12-8b34-123456789012"
	attemptID := "f0000000-1234-4a12-8b34-123456789013"
	const insert = `
		INSERT INTO candy_evaluation_reports (id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at,monitor_run_id)
		VALUES
		 ('a0000000-1234-4a12-8b34-123456789012',$1,$2,'gpt-5.4','gpt-5.4','medium','fixed',1,'completed',NOW()-INTERVAL '1 day',NULL),
		 ($3,$1,$2,'gpt-5.4','gpt-5.4','medium','fixed',1,'completed',NOW()-INTERVAL '1 day',NULL),
		 ($4,$1,$2,'gpt-5.4','gpt-5.4','medium','fixed',2,'completed',NOW()-INTERVAL '1 day',NULL),
		 ($5,$1,$6,'gpt-5.5','gpt-5.5','high','fixed',1,'completed',NOW(),NULL),
		 ($7,$1,$2,'gpt-5.5','gpt-5.5','high','fixed',1,'completed',NOW(),$8),
		 ($9,$10,$2,'gpt-5.5','gpt-5.5','high','fixed',1,'completed',NOW()-INTERVAL '91 days',NULL)`
	otherID := uuid.NewString()
	_, err := integrationDB.ExecContext(ctx, insert, plan.AccountID, plan.AdminID, validID, attemptID, otherID, other.AdminID, uuid.NewString(), int64(1<<50)+plan.AccountID, uuid.NewString(), other.AccountID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `
		INSERT INTO candy_evaluation_rounds (report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called,answer,output)
		SELECT id,1,'fixed','candy-v1','{7,9,8,7,6,4}','private question',21,9,12,'correct',true,'21','private answer'
		FROM candy_evaluation_reports WHERE account_id IN ($1,$2)`, plan.AccountID, other.AccountID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `
		INSERT INTO candy_evaluation_rounds (report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,dispatch_uncertain)
		VALUES ($1,2,'fixed','candy-v1','{7,9,8,7,6,4}','private',21,9,12,'failed',true)`, attemptID)
	require.NoError(t, err)
	ids := []int64{plan.AccountID, other.AccountID}
	for len(ids) < 100 {
		ids = append(ids, int64(1<<50)+int64(len(ids)))
	}
	items := list(plan.AdminID, ids...)
	require.Len(t, items, 2)
	require.Equal(t, candy.ManualSummary{}, items[other.AccountID], "90-day cutoff applies without waiting for deletion")
	summary := items[plan.AccountID]
	require.NotNil(t, summary.LastAttempt)
	require.NotNil(t, summary.LastValid)
	require.Equal(t, attemptID, summary.LastAttempt.ID)
	require.Equal(t, 1, summary.LastAttempt.Stats.DispatchUncertain)
	require.Equal(t, 1, summary.LastAttempt.Stats.Failed)
	require.Equal(t, validID, summary.LastValid.ID)
	require.Equal(t, 1, summary.LastValid.Stats.Scored)
	require.Equal(t, summary.LastValid.Fixed, summary.LastValid.Stats)
	require.Nil(t, summary.LastValid.Rounds)
	require.Nil(t, summary.LastAttempt.Rounds)
	data, err := json.Marshal(summary)
	require.NoError(t, err)
	for _, forbidden := range []string{"private", "admin_id", "rounds", "prompt", "output", "answer", "monitor_run_id"} {
		require.NotContains(t, string(data), forbidden)
	}
	others := list(other.AdminID, plan.AccountID)
	require.Equal(t, otherID, others[plan.AccountID].LastValid.ID)
	_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", plan.AccountID)
	require.NoError(t, err)
	require.Empty(t, list(plan.AdminID, plan.AccountID))
	_, err = integrationDB.ExecContext(ctx, "UPDATE users SET role='user' WHERE id=$1", plan.AdminID)
	require.NoError(t, err)
	require.Empty(t, list(plan.AdminID, other.AccountID))
}

func TestCandyEvaluationManualSummariesBoundaries(t *testing.T) {
	ctx, plan := t.Context(), candyFixture(t)
	counter := &candySummaryQueryCounter{sqlQueryer: integrationDB}
	empty, err := candyManualSummaries(ctx, counter, plan.AdminID, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
	for _, ids := range [][]int64{{0}, {-1}, make([]int64, 101)} {
		_, err = candyManualSummaries(ctx, counter, plan.AdminID, ids)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
	_, err = candyManualSummaries(candy.WithMonitorRun(ctx, 42), counter, plan.AdminID, []int64{plan.AccountID})
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = candyManualSummaries(ctx, counter, 0, []int64{plan.AccountID})
	require.ErrorIs(t, err, candy.ErrNotFound)
	require.Zero(t, counter.calls)
	// Verify that the correlated lookups can use the existing history index
	// even in this nearly empty integration database.
	tx := testTx(t)
	_, err = tx.ExecContext(ctx, "SET LOCAL enable_seqscan = off")
	require.NoError(t, err)
	var queryPlan []byte
	require.NoError(t, tx.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON, COSTS OFF) "+candyManualSummariesSQL, plan.AdminID, pq.Array([]int64{plan.AccountID})).Scan(&queryPlan))
	require.Contains(t, string(queryPlan), "idx_candy_evaluation_history")
}

func TestCandyEvaluationManualSummariesStaleLease(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		want := "expired"
		if cancel {
			want = "cancelled"
		}
		t.Run(want, func(t *testing.T) {
			ctx, store, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			key := plan.Key()
			_, err := store.Create(ctx, plan)
			require.NoError(t, err)
			require.NoError(t, store.Claim(ctx, key, candyFixtureRound(1)))
			require.NoError(t, store.ArmDispatch(ctx, key, 1))
			if cancel {
				_, err = store.Cancel(ctx, key)
				require.NoError(t, err)
			}
			_, err = integrationDB.ExecContext(ctx, "UPDATE candy_evaluation_reports SET lease_until=NOW() WHERE id=$1", key.ID)
			require.NoError(t, err)
			tx, err := integrationDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			rows, err := candyManualSummaries(ctx, tx, key.AdminID, []int64{key.AccountID})
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			latest := rows[key.AccountID]
			require.Nil(t, latest.LastValid)
			require.NotNil(t, latest.LastAttempt)
			require.Equal(t, want, latest.LastAttempt.Status)
			require.Equal(t, 1, latest.LastAttempt.Stats.DispatchUncertain)
			require.Zero(t, latest.LastAttempt.Stats.Calls)
			recovered, err := store.Get(ctx, key)
			require.NoError(t, err)
			require.Equal(t, recovered.Stats, latest.LastAttempt.Stats)
			require.Equal(t, recovered.Status, latest.LastAttempt.Status)
		})
	}
}

func TestCandyEvaluationMonitorExpiredArmRollback(t *testing.T) {
	ctx, plan := t.Context(), candyFixture(t)
	runID := int64(1<<50) + plan.AccountID
	auto := candy.WithMonitorRun(ctx, runID)
	key := plan.Key()
	insertCandyMonitorReport(t, plan, runID)
	_, err := integrationDB.ExecContext(ctx, "UPDATE candy_evaluation_reports SET lease_until=NOW() WHERE id=$1", key.ID)
	require.NoError(t, err)
	r := &candyEvaluationRepository{db: integrationDB}
	// Simulate the pre-lock authorization update using a marker on this
	// isolated fixture. It must roll back even though lease recovery commits.
	err = r.change(auto, key, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE candy_evaluation_reports SET effort='high' WHERE id=$1", key.ID)
		return err
	}, func(*sql.Tx, string, int) (string, error) {
		t.Fatal("an expired lease cannot dispatch")
		return "", nil
	})
	require.ErrorIs(t, err, candy.ErrConflict)
	var status, effort string
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT status,effort FROM candy_evaluation_reports WHERE id=$1", key.ID).Scan(&status, &effort))
	require.Equal(t, "expired", status)
	require.Equal(t, plan.Effort, effort)
}
