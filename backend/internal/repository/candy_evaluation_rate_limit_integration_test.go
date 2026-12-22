//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyEvaluationRateLimitHistory(t *testing.T) {
	ctx, store, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	key := plan.Key()
	_, err := store.Create(ctx, plan)
	require.NoError(t, err)
	reset := time.Date(2025, 12, 10, 5, 0, 0, 0, time.UTC)
	first := candyFixtureRound(1)
	require.NoError(t, store.Claim(ctx, key, first))
	require.NoError(t, store.ArmDispatch(ctx, key, 1))
	// Finish may confirm a dispatch even if the MarkCalled write was lost.
	first.Status, first.Called, first.ErrorCode = "failed", true, "rate_limited"
	first.RateLimit = &candy.RateLimit{
		Source: "http_429", Kind: "window", ResetAt: &reset,
		Windows: []candy.RateLimitWindow{{Minutes: 300, ResetAt: &reset}},
	}
	started, err := store.Finish(ctx, key, first)
	require.NoError(t, err)
	require.Equal(t, []candy.Round{first}, started.Rounds)
	require.Equal(t, candy.Stats{Calls: 1, Failed: 1, Completed: 1}, started.Stats)
	// Cancelling the next round discards its late refusal, not the first one.
	second := candyFixtureRound(2)
	require.NoError(t, store.Claim(ctx, key, second))
	require.NoError(t, store.ArmDispatch(ctx, key, 2))
	require.NoError(t, store.MarkCalled(ctx, key, 2))
	_, err = store.Cancel(ctx, key)
	require.NoError(t, err)
	second.Called, second.Status, second.ErrorCode = true, "failed", "rate_limited"
	second.RateLimit = first.RateLimit
	done, err := store.Finish(ctx, key, second)
	require.NoError(t, err)
	require.Equal(t, "cancelled", done.Status)
	require.Equal(t, candy.Stats{Calls: 2, Failed: 1, Cancelled: 1, Completed: 1}, done.Stats)
	require.Equal(t, first, done.Rounds[0])
	require.Nil(t, done.Rounds[1].RateLimit)
	var absent bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT rate_limit IS NULL
		FROM candy_evaluation_rounds WHERE report_id=$1 AND number=2`, key.ID).Scan(&absent))
	require.True(t, absent)
	peer := NewCandyEvaluationRepository(integrationDB)
	replay, err := peer.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, done, replay)
	_, err = peer.Finish(ctx, key, first)
	require.ErrorIs(t, err, candy.ErrConflict)
	page, total, err := peer.List(ctx, key.AccountID, key.AdminID, 1, 10)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, page, 1)
	require.Equal(t, done.Stats, page[0].Stats)
	require.Nil(t, page[0].Rounds)
	foreign := key
	foreign.AdminID = candyFixture(t).AdminID
	_, err = peer.Get(ctx, foreign)
	require.ErrorIs(t, err, candy.ErrNotFound)

	// A malformed optional field cannot hide a report, reveal unrecognized
	// data, attach a diagnostic to a cancelled round, or change its score.
	for _, corrupt := range []string{
		`null`, `1`, `{"kind":"private","source":"json"}`, `{"source":"sse","kind":"rate","raw":"private"}`,
		`{"kind":"rate","source":"sse","retry_at":"invalid"}`, `{"kind":"window","source":"http_429","windows":false}`,
	} {
		_, err = integrationDB.ExecContext(ctx, `UPDATE candy_evaluation_rounds
			SET rate_limit=CASE WHEN number=1 THEN $2::jsonb ELSE '{"kind":"rate","source":"json"}'::jsonb END
			WHERE report_id=$1`, key.ID, corrupt)
		require.NoError(t, err)
		loaded, err := peer.Get(ctx, key)
		require.NoError(t, err)
		require.Equal(t, done.Stats, loaded.Stats)
		require.Equal(t, "rate_limited", loaded.Rounds[0].ErrorCode)
		data, err := json.Marshal(loaded)
		require.NoError(t, err)
		require.NotContains(t, string(data), `"rate_limit":`)
		require.NotContains(t, string(data), "private")
	}
}

func TestCandyEvaluationRateLimitWriteScope(t *testing.T) {
	for _, tc := range []struct {
		name, code, kind  string
		called, uncertain bool
	}{
		{"preflight", "rate_limited", "rate", false, false},
		{"uncertain", "rate_limited", "rate", false, true},
		{"wrong_error", "timeout", "rate", true, false},
		{"unknown_kind", "rate_limited", "private", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, store, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			plan.Planned = 1
			_, err := store.Create(ctx, plan)
			require.NoError(t, err)
			key, q := plan.Key(), candyFixtureRound(1)
			require.NoError(t, store.Claim(ctx, key, q))
			if tc.called || tc.uncertain {
				require.NoError(t, store.ArmDispatch(ctx, key, 1))
			}
			q.Status, q.ErrorCode, q.Called, q.DispatchUncertain = "failed", tc.code, tc.called, tc.uncertain
			q.RateLimit = &candy.RateLimit{Kind: tc.kind, Source: "http_429"}
			report, err := store.Finish(ctx, key, q)
			require.NoError(t, err)
			q.RateLimit = nil
			require.Equal(t, []candy.Round{q}, report.Rounds)
			var absent bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT rate_limit IS NULL
				FROM candy_evaluation_rounds WHERE report_id=$1`, key.ID).Scan(&absent))
			require.True(t, absent)
		})
	}
}

func TestCandyEvaluationRateLimitMonitor(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "pause", 1, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, true))
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
	jobs, err := f.first.Due(ctx, 1)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	j := f.continuousClaim(jobs[0], cfg.Model)
	reports := NewCandyEvaluationRepository(f.db)
	auto, key := candy.WithMonitorRun(ctx, j.ID), workerKey(j)
	q := continuousReportFor(j, false).Rounds[0]
	require.NoError(t, reports.Claim(auto, key, q))
	// Simulate only the dispatch markers inside this private schema.
	f.exec("UPDATE candy_monitor_reservations SET state='uncertain' WHERE run_id=$1", j.ID)
	f.exec("UPDATE candy_evaluation_rounds SET dispatch_uncertain=true WHERE report_id=$1", key.ID)
	require.NoError(t, reports.MarkCalled(auto, key, 1))
	q.Status, q.Answer, q.Output, q.ErrorCode = "failed", nil, "", "rate_limited"
	q.RateLimit = &candy.RateLimit{Kind: "tokens", Source: "json"}
	_, err = reports.Finish(auto, key, q)
	require.NoError(t, err)
	_, err = reports.Get(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	decide, err := f.first.Complete(ctx, j, "")
	require.NoError(t, err)
	require.False(t, decide)
	run := readMonitorAs[candy.MonitorRun](t, f.db, j.AdminID, candy.MonitorCommand{Op: "run", ID: j.ID})
	require.NotNil(t, run.Report)
	require.Equal(t, []candy.Round{q}, run.Report.Rounds)
	require.Equal(t, candy.Stats{Calls: 1, Completed: 1, Failed: 1}, run.Report.Stats)
	require.Equal(t, "rate_limited", run.Reason)
	f.continuousQuery("SELECT state='confirmed' FROM candy_monitor_reservations WHERE run_id=$1", j.ID)
	f.continuousQuery("SELECT streak=0 AND decision='none' AND last_valid IS NULL FROM candy_monitor_targets")
	f.continuousQuery("SELECT NOT EXISTS(SELECT 1 FROM candy_monitor_actions)")
}

func TestCandyEvaluationRateLimitDoesNotChangeReplay(t *testing.T) {
	f := newContinuousEvidenceFixture(t, "pause", false)
	first := f.terminal(1, "")
	f.terminal(0, "")
	f.exec(`UPDATE candy_evaluation_rounds SET rate_limit='{"kind":42}'::jsonb
		WHERE report_id=(SELECT report_id FROM candy_monitor_runs WHERE id=$1)`, first)
	c := f.preflight()
	require.NoError(t, continuousDecision(t.Context(), f.tx, f.job, f.site, c))
	f.check("SELECT state='removed' AND control_kind='pause' FROM candy_monitor_actions")
}
