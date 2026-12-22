//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorCompleteContention(t *testing.T) {
	for _, scenario := range []string{"continuous", "ordinary", "still busy", "revoked", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCandyWorkerFixture(t)
			var job service.CandyMonitorJob
			if scenario == "continuous" {
				cfg := continuousEvidenceJob(1, "none", 3, false).Config
				f.policy = f.apply(f.continuousPreview(cfg, true))
				jobs, err := f.first.Due(t.Context(), 1)
				require.NoError(t, err)
				require.Len(t, jobs, 1)
				job = f.continuousClaim(jobs[0], cfg.Model)
				f.finishContinuousReport(job)
			} else {
				job = f.claim()
				f.dispatched(job, true)
				f.budget(0, 0, 2, 1)
			}
			// Sequences survive rollback. Count attempts without relying on
			// sleeps or inferring a retry from the final result.
			f.exec(`CREATE SEQUENCE settle_attempts;
				CREATE FUNCTION count_settlement() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					PERFORM nextval('settle_attempts');
					RETURN NULL;
				END $$;
				CREATE TRIGGER note_attempt AFTER UPDATE ON candy_monitor_reservations
					FOR EACH STATEMENT EXECUTE FUNCTION count_settlement()`)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writer, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = writer.Rollback() }()
			_, err = writer.ExecContext(t.Context(), `SELECT id FROM accounts WHERE id=$1 FOR UPDATE`, f.account)
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				defer close(done)
				_, err := f.second.Complete(ctx, job, "")
				done <- err
			}()
			defer func() {
				cancel()
				// Ensure all queries end before the test drops its schema.
				<-done
			}()
			require.Eventually(t, func() bool {
				var attempts int
				if err := f.db.QueryRowContext(t.Context(), "SELECT last_value FROM settle_attempts").Scan(&attempts); err != nil {
					return false
				}
				if scenario == "continuous" {
					return attempts >= 5 // Outlast an ordinary half-second writer.
				}
				return attempts >= 2
			}, 3*time.Second, time.Millisecond)
			switch scenario {
			case "ordinary", "continuous":
				require.NoError(t, writer.Commit())
				require.NoError(t, <-done)
				f.status(job.ID, "completed", "")
			case "still busy":
				require.ErrorIs(t, <-done, candy.ErrConflict)
				f.continuousQuery("SELECT last_value=6 FROM settle_attempts")
				f.budget(0, 0, 2, 1)
				require.NoError(t, writer.Rollback())
				// The production fallback waits for lease expiry and must never
				// count the response as a success or re-send the original call.
				f.exec("UPDATE candy_monitor_runs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", job.ID)
				require.NoError(t, f.first.Recover(t.Context()))
				f.status(job.ID, "expired", "lease_expired")
			case "cancelled":
				cancel()
				require.Error(t, <-done)
				f.budget(0, 0, 2, 1)
				require.NoError(t, writer.Rollback())
				_, err = f.first.Complete(t.Context(), job, "")
				require.NoError(t, err)
			case "revoked":
				// A previously approved round must be fully reauthorized.
				f.exec("UPDATE users SET role='user' WHERE id=$1", workerOwner)
				require.NoError(t, writer.Commit())
				require.NoError(t, <-done)
				f.status(job.ID, "failed", "authorization_revoked")
			}
			if scenario == "continuous" {
				f.continuousQuery("SELECT state='confirmed' FROM candy_monitor_reservations WHERE run_id=$1", job.ID)
				f.continuousQuery("SELECT count(*)=1 AND bool_and(called) FROM candy_evaluation_rounds WHERE report_id=$1", job.ReportID)
				f.continuousQuery("SELECT (last_valid->>'run_id')::bigint=$1 FROM candy_monitor_targets WHERE policy_id=$2 AND account_id=$3", job.ID, f.policy, f.account)
			} else {
				f.budget(2, 0, 0, 0)
				f.continuousQuery("SELECT count(*)=2 AND bool_and(called) FROM candy_evaluation_rounds WHERE report_id=$1", job.ReportID)
			}
			f.continuousQuery("SELECT count(*)=1 FROM candy_monitor_events WHERE run_id=$1 AND kind IN ('completed','failed','expired')", job.ID)
			_, err = f.first.Complete(t.Context(), job, "")
			require.ErrorIs(t, err, candy.ErrNotFound)
		})
	}
}
