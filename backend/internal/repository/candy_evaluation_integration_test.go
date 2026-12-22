//go:build integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Use committed fixtures so competing requests can use separate connections.
func candyFixture(t *testing.T) candy.Report {
	t.Helper()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Role: service.RoleAdmin})
	account := mustCreateAccount(t, client, &service.Account{
		Name: uuid.NewString(), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
	})
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(context.Background(), "DELETE FROM accounts WHERE id=$1", account.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(context.Background(), "DELETE FROM users WHERE id=$1", user.ID)
		require.NoError(t, err)
	})
	return candy.Report{ID: uuid.NewString(), AccountID: account.ID, AdminID: user.ID,
		Mode: "mixed", Planned: 2, Model: "gpt-5.4", Effort: "medium"}
}

func candyFixtureRound(n int) candy.Round {
	r := candy.Round{Number: n, Kind: "fixed", Version: candy.Version, Numbers: candy.Fixed(),
		Status: "running", Expected: 21, Circles: 9, Stars: 12}
	if n > 1 {
		r.Kind, r.Numbers = "random", candy.Numbers{3, 3, 3, 3, 3, 3}
		r.Expected, r.Circles, r.Stars = 11, 4, 7
	}
	r.Prompt = candy.Prompt(r.Numbers)
	return r
}

func TestCandyEvaluationHistory(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	key := plan.Key()
	created, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, "running", created.Status)
	require.NotZero(t, created.CreatedAt)
	require.Equal(t, key, created.Key())
	require.Equal(t, []candy.Round{}, created.Rounds)
	require.Equal(t, plan.Model, created.UpstreamModel)

	duplicate, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, created, duplicate)
	different := plan
	different.Effort = "high"
	_, err = repo.Create(ctx, different)
	require.ErrorIs(t, err, candy.ErrConflict)

	first, second := candyFixtureRound(1), candyFixtureRound(2)
	require.ErrorIs(t, repo.Claim(ctx, key, second), candy.ErrConflict)
	require.ErrorIs(t, repo.Claim(ctx, key, candyFixtureRound(0)), candy.ErrConflict)
	require.NoError(t, repo.Claim(ctx, key, first))
	require.ErrorIs(t, repo.Claim(ctx, key, second), candy.ErrConflict)
	require.NoError(t, repo.ArmDispatch(ctx, key, 1))
	require.NoError(t, repo.MarkCalled(ctx, key, 1))
	calls, err := repo.Get(ctx, key)
	require.NoError(t, err)
	require.Equal(t, 1, calls.Stats.Calls)
	require.Zero(t, calls.Stats.Completed)

	answer, zero, large := "21", int64(0), int64(123456)
	first.Answer, first.Output, first.Status = &answer, "取 9 圆及 12 星\r\nFINAL_ANSWER: 21", "correct"
	first.ElapsedMS, first.InputTokens, first.OutputTokens = &large, &zero, &large
	first.Model, first.Effort = plan.Model, plan.Effort
	done, err := repo.Finish(ctx, key, first)
	require.NoError(t, err)
	require.Equal(t, "running", done.Status)
	first.Called = true // The store derives this from MarkCalled, not Finish.
	require.Equal(t, []candy.Round{first}, done.Rounds)
	require.ErrorIs(t, repo.Claim(ctx, key, first), candy.ErrConflict)
	_, err = repo.Finish(ctx, key, first)
	require.ErrorIs(t, err, candy.ErrConflict)

	require.NoError(t, repo.Claim(ctx, key, second))
	require.NoError(t, repo.ArmDispatch(ctx, key, 2))
	require.NoError(t, repo.MarkCalled(ctx, key, 2))
	second.Status, second.Output, second.Called = "ungradable", "无法确定", true
	done, err = repo.Finish(ctx, key, second)
	require.NoError(t, err)
	require.Equal(t, "completed", done.Status)
	require.Equal(t, []candy.Round{first, second}, done.Rounds)
	require.Equal(t, 1, done.Fixed.Correct)
	require.Equal(t, 1, done.Random.Ungradable)
	require.Nil(t, done.Random.Accuracy)
	require.Equal(t, 2, done.Stats.Completed)
	require.Equal(t, 2, done.Stats.Calls)
	require.Equal(t, 1.0, *done.Stats.Accuracy)
	require.ErrorIs(t, repo.Claim(ctx, key, candyFixtureRound(3)), candy.ErrConflict)

	// A new process can replay a completed report without reopening it.
	repo = NewCandyEvaluationRepository(integrationDB)
	replayed, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, done, replayed)
	unchanged, err := repo.Cancel(ctx, key)
	require.NoError(t, err)
	require.Equal(t, done, unchanged)
	plan.ID = uuid.NewString()
	_, err = repo.Create(ctx, plan)
	require.NoError(t, err)
	page, total, err := repo.List(ctx, plan.AccountID, plan.AdminID, 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, page, 1)
	require.Equal(t, plan.ID, page[0].ID)
	page, total, err = repo.List(ctx, plan.AccountID, plan.AdminID, 2, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, page, 1)
	done.Rounds = nil
	require.Equal(t, *done, page[0], "history only projects summary fields")
	page, total, err = repo.List(ctx, plan.AccountID, plan.AdminID, 3, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Empty(t, page)
}

func TestCandyEvaluationScopedToOwnerAndAccount(t *testing.T) {
	ctx, repo := t.Context(), NewCandyEvaluationRepository(integrationDB)
	plan, other := candyFixture(t), candyFixture(t)
	_, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	round := candyFixtureRound(1)
	require.NoError(t, repo.Claim(ctx, plan.Key(), round))
	for _, key := range []candy.Key{
		{ID: plan.ID, AccountID: other.AccountID, AdminID: plan.AdminID},
		{ID: plan.ID, AccountID: plan.AccountID, AdminID: other.AdminID},
	} {
		attempt := plan
		attempt.AdminID, attempt.AccountID = key.AdminID, key.AccountID
		_, err = repo.Create(ctx, attempt)
		require.ErrorIs(t, err, candy.ErrConflict)
		_, err = repo.Get(ctx, key)
		require.ErrorIs(t, err, candy.ErrNotFound)
		_, err = repo.Cancel(ctx, key)
		require.ErrorIs(t, err, candy.ErrNotFound)
		require.ErrorIs(t, repo.Claim(ctx, key, round), candy.ErrNotFound)
		require.ErrorIs(t, repo.ArmDispatch(ctx, key, 1), candy.ErrNotFound)
		require.ErrorIs(t, repo.MarkCalled(ctx, key, 1), candy.ErrNotFound)
		_, err = repo.Finish(ctx, key, round)
		require.ErrorIs(t, err, candy.ErrNotFound)
		active, err := repo.IsRunning(ctx, key)
		require.ErrorIs(t, err, candy.ErrNotFound)
		require.False(t, active)
		list, total, err := repo.List(ctx, key.AccountID, key.AdminID, 1, 20)
		require.NoError(t, err)
		require.Zero(t, total)
		require.Empty(t, list)
	}
	// Another administrator cannot start a second evaluation on the same account.
	other.AccountID = plan.AccountID
	_, err = repo.Create(ctx, other)
	require.ErrorIs(t, err, candy.ErrConflict)
	unchanged, err := repo.Get(ctx, plan.Key())
	require.NoError(t, err)
	require.Equal(t, "running", unchanged.Status)
	require.Equal(t, []candy.Round{round}, unchanged.Rounds)
}

func TestCandyEvaluationConcurrentReservations(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	// Use different connections and wait for all contenders before asserting.
	race := func(op func(int) error, wantSuccess int) {
		t.Helper()
		start, results := make(chan struct{}), make(chan error, 8)
		for i := range cap(results) {
			go func() {
				<-start
				results <- op(i)
			}()
		}
		close(start)
		var successes int
		var failures []error
		for range cap(results) {
			if err := <-results; err == nil {
				successes++
			} else if !errors.Is(err, candy.ErrConflict) {
				failures = append(failures, err)
			}
		}
		require.Empty(t, failures)
		require.Equal(t, wantSuccess, successes)
	}
	race(func(i int) error {
		attempt := plan
		attempt.ID = uuid.NewString()
		_, err := repo.Create(ctx, attempt)
		return err
	}, 1)
	page, total, err := repo.List(ctx, plan.AccountID, plan.AdminID, 1, 5)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	plan.ID = page[0].ID
	race(func(int) error {
		_, err := repo.Create(ctx, plan)
		return err
	}, 8)
	round := candyFixtureRound(1)
	race(func(int) error { return repo.Claim(ctx, plan.Key(), round) }, 1)
	race(func(int) error { return repo.ArmDispatch(ctx, plan.Key(), 1) }, 1)
	race(func(int) error { return repo.MarkCalled(ctx, plan.Key(), 1) }, 1)
	round.Status, round.ErrorCode = "failed", "timeout"
	race(func(int) error {
		_, err := repo.Finish(ctx, plan.Key(), round)
		return err
	}, 1)
	history, err := repo.Get(ctx, plan.Key())
	require.NoError(t, err)
	require.Len(t, history.Rounds, 1)
	require.Equal(t, 1, history.Stats.Calls)
	require.Equal(t, 1, history.Stats.Failed)
	require.Nil(t, history.Stats.Accuracy)
}

func TestCandyEvaluationCancel(t *testing.T) {
	for _, stage := range []string{"idle", "claimed", "sent"} {
		t.Run(stage, func(t *testing.T) {
			ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			key := plan.Key()
			_, err := repo.Create(ctx, plan)
			require.NoError(t, err)
			round := candyFixtureRound(1)
			if stage != "idle" {
				require.NoError(t, repo.Claim(ctx, key, round))
			}
			if stage == "sent" {
				require.NoError(t, repo.ArmDispatch(ctx, key, 1))
				require.NoError(t, repo.MarkCalled(ctx, key, 1))
			}
			cancelled, err := repo.Cancel(ctx, key)
			require.NoError(t, err)
			active, err := repo.IsRunning(ctx, key)
			require.NoError(t, err)
			require.False(t, active)
			require.ErrorIs(t, repo.ArmDispatch(ctx, key, 1), candy.ErrCancelled)
			require.ErrorIs(t, repo.MarkCalled(ctx, key, 1), candy.ErrCancelled)
			plan.ID = uuid.NewString()
			if stage != "idle" {
				require.Equal(t, "cancelling", cancelled.Status)
				_, err = repo.Create(ctx, plan)
				require.ErrorIs(t, err, candy.ErrConflict)
				answer, elapsed := "21", int64(123)
				round.Status, round.Answer, round.Output = "correct", &answer, "late output"
				round.ElapsedMS = &elapsed
				cancelled, err = repo.Finish(ctx, key, round)
				require.NoError(t, err)
				require.Equal(t, 1, cancelled.Stats.Cancelled)
				require.Equal(t, stage == "sent", cancelled.Rounds[0].Called)
				require.Empty(t, cancelled.Rounds[0].Output)
				require.Nil(t, cancelled.Rounds[0].Answer)
				require.Equal(t, &elapsed, cancelled.Rounds[0].ElapsedMS)
			}
			require.Equal(t, "cancelled", cancelled.Status)
			require.Nil(t, cancelled.Stats.Accuracy)
			_, err = repo.Create(ctx, plan)
			require.NoError(t, err)
			_, err = repo.Cancel(ctx, key)
			require.NoError(t, err)
			active, err = repo.IsRunning(ctx, plan.Key())
			require.NoError(t, err)
			require.True(t, active, "stale cancel must not affect the next report")
		})
	}
}

func TestCandyEvaluationLeaseRecovery(t *testing.T) {
	for _, trigger := range []string{"get", "list", "create", "claim", "cancelling"} {
		t.Run(trigger, func(t *testing.T) {
			ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			key := plan.Key()
			_, err := repo.Create(ctx, plan)
			require.NoError(t, err)
			round := candyFixtureRound(1)
			require.NoError(t, repo.Claim(ctx, key, round))
			require.NoError(t, repo.ArmDispatch(ctx, key, 1))
			require.NoError(t, repo.MarkCalled(ctx, key, 1))
			if trigger == "cancelling" {
				_, err = repo.Cancel(ctx, key)
				require.NoError(t, err)
			}
			_, err = integrationDB.ExecContext(ctx, "UPDATE candy_evaluation_reports SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1", key.ID)
			require.NoError(t, err)
			repo = NewCandyEvaluationRepository(integrationDB)
			active, err := repo.IsRunning(ctx, key)
			require.NoError(t, err)
			require.False(t, active)
			plan.ID = uuid.NewString()
			switch trigger {
			case "list":
				list, _, err := repo.List(ctx, key.AccountID, key.AdminID, 1, 5)
				require.NoError(t, err)
				require.Equal(t, "expired", list[0].Status)
				require.Equal(t, 1, list[0].Stats.Failed)
			case "create", "cancelling":
				_, err = repo.Create(ctx, plan)
				require.NoError(t, err)
			case "claim":
				require.ErrorIs(t, repo.Claim(ctx, key, candyFixtureRound(2)), candy.ErrConflict)
			}
			got, err := repo.Get(ctx, key)
			require.NoError(t, err)
			require.Equal(t, 1, got.Stats.Calls)
			if trigger == "cancelling" {
				require.Equal(t, "cancelled", got.Status)
				require.Equal(t, 1, got.Stats.Cancelled)
			} else {
				require.Equal(t, "expired", got.Status)
				require.Equal(t, "interrupted", got.Rounds[0].ErrorCode)
				require.Equal(t, 1, got.Stats.Failed)
			}
			round.Status = "correct"
			_, err = repo.Finish(ctx, key, round)
			require.ErrorIs(t, err, candy.ErrConflict, "a late completion must not revive a stale round")
			_, err = repo.Create(ctx, plan)
			require.NoError(t, err)
		})
	}
}

func TestCandyEvaluationAtomicFailureAndRetention(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	key, round := plan.Key(), candyFixtureRound(1)
	_, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.NoError(t, repo.Claim(ctx, key, round))
	require.NoError(t, repo.ArmDispatch(ctx, key, 1))
	require.NoError(t, repo.MarkCalled(ctx, key, 1))
	round.Status, round.Output = "ungradable", strings.Repeat("a", 32769)
	_, err = repo.Finish(ctx, key, round)
	require.Error(t, err)
	unchanged, err := repo.Get(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "running", unchanged.Status)
	require.Equal(t, "running", unchanged.Rounds[0].Status)
	round.Status, round.Output, round.ErrorCode = "cancelled", "", "cancelled"
	done, err := repo.Finish(ctx, key, round)
	require.NoError(t, err)
	require.Equal(t, "cancelled", done.Status)

	_, err = integrationDB.ExecContext(ctx, "UPDATE candy_evaluation_reports SET created_at=NOW()-INTERVAL '91 days' WHERE id=$1", key.ID)
	require.NoError(t, err)
	_, err = repo.Get(ctx, key)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, count, err := repo.List(ctx, key.AccountID, key.AdminID, 1, 10)
	require.NoError(t, err)
	require.Zero(t, count)
	plan.ID = uuid.NewString()
	_, err = repo.Create(ctx, plan)
	require.NoError(t, err)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM candy_evaluation_rounds WHERE report_id=$1", key.ID).Scan(&count))
	require.Zero(t, count, "retention cleanup must cascade to rounds")
}

// A committed arm is not evidence of an HTTP call. A lost confirmation can
// be repaired at Finish, but process death must leave the outcome uncertain.
func TestCandyEvaluationDispatchEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		cancel, confirm, crash, called, unknown bool
		status                                  string
	}{
		{"before_send", false, false, false, false, false, "completed"},
		{"cancel_before_send", true, false, false, false, false, "cancelled"},
		{"cancel_before_confirmation", true, true, false, true, false, "cancelled"},
		{"finish_repairs_lost_confirmation", false, false, false, true, false, "completed"},
		{"unknown_delivery", false, false, false, false, true, "completed"},
		{"crash", false, false, true, false, true, "expired"},
		{"cancel_then_crash", true, false, true, false, true, "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			plan.Planned = 1
			key, round := plan.Key(), candyFixtureRound(1)
			_, err := repo.Create(ctx, plan)
			require.NoError(t, err)
			require.NoError(t, repo.Claim(ctx, key, round))
			require.ErrorIs(t, repo.MarkCalled(ctx, key, 1), candy.ErrConflict)
			round.Called, round.Status = true, "failed"
			_, err = repo.Finish(ctx, key, round)
			require.ErrorIs(t, err, candy.ErrConflict, "an unarmed round cannot be confirmed")
			require.NoError(t, repo.ArmDispatch(ctx, key, 1))
			require.ErrorIs(t, repo.ArmDispatch(ctx, key, 1), candy.ErrConflict)
			armed, err := repo.Get(ctx, key)
			require.NoError(t, err)
			require.Equal(t, 1, armed.Stats.DispatchUncertain)
			require.Zero(t, armed.Stats.Calls)
			if tc.cancel {
				_, err = repo.Cancel(ctx, key)
				require.NoError(t, err)
				require.ErrorIs(t, repo.ArmDispatch(ctx, key, 1), candy.ErrCancelled)
			}
			if tc.confirm {
				require.NoError(t, repo.MarkCalled(ctx, key, 1))
			}
			if tc.crash {
				_, err = integrationDB.ExecContext(ctx, `UPDATE candy_evaluation_reports SET lease_until=NOW() WHERE id=$1`, key.ID)
				require.NoError(t, err)
				repo = NewCandyEvaluationRepository(integrationDB)
			} else {
				round.Called = tc.called && !tc.confirm
				round.DispatchUncertain = tc.unknown
				round.ErrorCode = "transport_error"
				_, err = repo.Finish(ctx, key, round)
				require.NoError(t, err)
			}
			got, err := repo.Get(ctx, key)
			require.NoError(t, err)
			require.Equal(t, tc.status, got.Status)
			require.Equal(t, tc.called, got.Rounds[0].Called)
			require.Equal(t, tc.unknown, got.Rounds[0].DispatchUncertain)
			require.Equal(t, tc.called, got.Stats.Calls == 1)
			require.Equal(t, tc.unknown, got.Stats.DispatchUncertain == 1)
			require.Equal(t, got.Stats, got.Fixed)
			require.Error(t, repo.ArmDispatch(ctx, key, 1))
			require.Error(t, repo.MarkCalled(ctx, key, 1))
			_, err = repo.Finish(ctx, key, round)
			require.ErrorIs(t, err, candy.ErrConflict)
			items, total, err := repo.List(ctx, key.AccountID, key.AdminID, 1, 10)
			require.NoError(t, err)
			require.EqualValues(t, 1, total)
			got.Rounds = nil
			require.Equal(t, []candy.Report{*got}, items)
		})
	}
}

func TestCandyEvaluationLiveOwners(t *testing.T) {
	for _, tc := range []struct {
		name, query    string
		admin, cascade bool
	}{
		{"account_soft", "UPDATE accounts SET deleted_at=NOW() WHERE id=$1", false, false},
		{"administrator_soft", "UPDATE users SET deleted_at=NOW() WHERE id=$1", true, false},
		{"demoted", "UPDATE users SET role='user' WHERE id=$1", true, false},
		{"disabled", "UPDATE users SET status='disabled' WHERE id=$1", true, false},
		{"account_hard", "DELETE FROM accounts WHERE id=$1", false, true},
		{"administrator_hard", "DELETE FROM users WHERE id=$1", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
			key, round := plan.Key(), candyFixtureRound(1)
			_, err := repo.Create(ctx, plan)
			require.NoError(t, err)
			require.NoError(t, repo.Claim(ctx, key, round))
			id := key.AccountID
			if tc.admin {
				id = key.AdminID
			}
			_, err = integrationDB.ExecContext(ctx, tc.query, id)
			require.NoError(t, err)
			_, err = repo.Create(ctx, plan)
			require.ErrorIs(t, err, candy.ErrNotFound)
			_, err = repo.Get(ctx, key)
			require.ErrorIs(t, err, candy.ErrNotFound)
			_, _, err = repo.List(ctx, key.AccountID, key.AdminID, 1, 10)
			require.ErrorIs(t, err, candy.ErrNotFound)
			require.ErrorIs(t, repo.Claim(ctx, key, round), candy.ErrNotFound)
			require.ErrorIs(t, repo.ArmDispatch(ctx, key, 1), candy.ErrNotFound)
			require.ErrorIs(t, repo.MarkCalled(ctx, key, 1), candy.ErrNotFound)
			active, err := repo.IsRunning(ctx, key)
			require.ErrorIs(t, err, candy.ErrNotFound)
			require.False(t, active)
			_, err = repo.Cancel(ctx, key)
			require.ErrorIs(t, err, candy.ErrNotFound)
			_, err = repo.Finish(ctx, key, round)
			require.ErrorIs(t, err, candy.ErrNotFound)
			var report, child bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `
				SELECT EXISTS(SELECT 1 FROM candy_evaluation_reports WHERE id=$1),
				       EXISTS(SELECT 1 FROM candy_evaluation_rounds WHERE report_id=$1)`, key.ID).Scan(&report, &child))
			require.Equal(t, !tc.cascade, report)
			require.Equal(t, !tc.cascade, child)
		})
	}
}

func TestCandyEvaluationPinnedConfigurationAndKinds(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	plan.UpstreamModel = "gpt-5.5"
	key := plan.Key()
	created, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, plan.UpstreamModel, created.UpstreamModel)
	wrong := candyFixtureRound(2)
	wrong.Number = 1
	require.ErrorIs(t, repo.Claim(ctx, key, wrong), candy.ErrConflict)
	first := candyFixtureRound(1)
	require.NoError(t, repo.Claim(ctx, key, first))
	first.Status, first.ErrorCode = "failed", "transport_error"
	got, err := repo.Finish(ctx, key, first)
	require.NoError(t, err)
	require.Zero(t, got.Stats.Calls)
	first.Kind, first.Number = "random", 2
	require.ErrorIs(t, repo.Claim(ctx, key, first), candy.ErrConflict, "mixed mode may not redraw its fixed question")
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, key.AccountID)
	require.NoError(t, err)
	plan.UpstreamModel = "gpt-5.6"
	replay, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.Equal(t, got, replay, "replaying a plan cannot change its original effective model")
	read, err := repo.Get(ctx, key)
	require.NoError(t, err)
	require.Equal(t, got, read)
	cancelled, err := repo.Cancel(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	require.Equal(t, got.Rounds, cancelled.Rounds)
	require.Zero(t, cancelled.Stats.Cancelled, "a future unstarted round is not a cancellation")
}

func TestCandyEvaluationCancelFinishRace(t *testing.T) {
	ctx, plan := t.Context(), candyFixture(t)
	plan.Planned = 1
	// Independently opened pools emulate different workers sharing only the database.
	other, err := sql.Open("postgres", integrationDSN)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, other.Close()) })
	writer, canceller := NewCandyEvaluationRepository(integrationDB), NewCandyEvaluationRepository(other)
	for range 12 {
		plan.ID = uuid.NewString()
		key, round := plan.Key(), candyFixtureRound(1)
		_, err = writer.Create(ctx, plan)
		require.NoError(t, err)
		require.NoError(t, writer.Claim(ctx, key, round))
		require.NoError(t, writer.ArmDispatch(ctx, key, 1))
		require.NoError(t, writer.MarkCalled(ctx, key, 1))
		answer := "21"
		round.Answer, round.Status, round.Output = &answer, "correct", "FINAL_ANSWER: 21"
		start, result := make(chan struct{}), make(chan error, 2)
		go func() {
			<-start
			_, finishErr := writer.Finish(ctx, key, round)
			result <- finishErr
		}()
		go func() {
			<-start
			_, cancelErr := canceller.Cancel(ctx, key)
			result <- cancelErr
		}()
		close(start)
		first, second := <-result, <-result
		require.NoError(t, first)
		require.NoError(t, second)
		got, err := canceller.Get(ctx, key)
		require.NoError(t, err)
		require.Equal(t, 1, got.Stats.Calls)
		switch got.Status {
		case "completed":
			require.Equal(t, 1, got.Stats.Correct)
			require.Equal(t, round.Output, got.Rounds[0].Output)
		case "cancelled":
			require.Equal(t, 1, got.Stats.Cancelled)
			require.Empty(t, got.Rounds[0].Output)
			require.Nil(t, got.Rounds[0].Answer)
		default:
			t.Fatalf("round not terminal after both transactions committed: %s", got.Status)
		}
		_, err = writer.Finish(ctx, key, round)
		require.ErrorIs(t, err, candy.ErrConflict)
		replayed, err := canceller.Cancel(ctx, key)
		require.NoError(t, err)
		require.Equal(t, got, replayed)
	}
}

func TestCandyEvaluationBoundedHistory(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	items, total, err := repo.List(ctx, plan.AccountID, plan.AdminID, 1, 10)
	require.NoError(t, err)
	require.Equal(t, []candy.Report{}, items)
	require.Zero(t, total)
	for _, p := range [][2]int{{0, 1}, {1, 0}, {1, 101}, {math.MaxInt, 2}} {
		_, _, err = repo.List(ctx, plan.AccountID, plan.AdminID, p[0], p[1])
		require.ErrorIs(t, err, candy.ErrConflict)
	}
	const insert = `INSERT INTO candy_evaluation_reports (id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,created_at)
		SELECT gen_random_uuid(),$1,$2,'gpt-5.4','gpt-5.4','medium','mixed',5,'cancelled',
		       NOW()-CASE WHEN n<=33 THEN INTERVAL '91 days' ELSE INTERVAL '1 day' END
		FROM generate_series(1,36) AS n`
	_, err = integrationDB.ExecContext(ctx, insert, plan.AccountID, plan.AdminID)
	require.NoError(t, err)
	// All three visible rows have identical timestamps.
	ids := []string{}
	for page := 1; page <= 3; page++ {
		items, total, err = repo.List(ctx, plan.AccountID, plan.AdminID, page, 1)
		require.NoError(t, err)
		require.EqualValues(t, 3, total)
		require.Len(t, items, 1)
		require.False(t, slices.Contains(ids, items[0].ID))
		ids = append(ids, items[0].ID)
	}
	require.Greater(t, ids[0], ids[1])
	require.Greater(t, ids[1], ids[2])

	_, err = repo.Create(ctx, plan)
	require.NoError(t, err)
	countOld := func() int {
		t.Helper()
		var count int
		require.NoError(t, integrationDB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM candy_evaluation_reports WHERE account_id=$1
			AND created_at<NOW()-INTERVAL '90 days' AND lease_until IS NULL`, plan.AccountID).Scan(&count))
		return count
	}
	require.Equal(t, 1, countOld(), "cleanup batch size must be bounded")
	_, err = integrationDB.ExecContext(ctx, `UPDATE candy_evaluation_reports SET created_at=NOW()-INTERVAL '91 days' WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	_, err = repo.Create(ctx, candyFixture(t))
	require.NoError(t, err)
	require.Zero(t, countOld())
	var retained bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM candy_evaluation_reports WHERE id=$1 AND lease_until>NOW())`, plan.ID).Scan(&retained))
	require.True(t, retained, "never reap a valid lease")
	active, err := repo.Get(ctx, plan.Key())
	require.NoError(t, err)
	require.Equal(t, "running", active.Status)
}

func TestCandyEvaluationDispatchRollback(t *testing.T) {
	ctx, repo, plan := t.Context(), NewCandyEvaluationRepository(integrationDB), candyFixture(t)
	key := plan.Key()
	_, err := repo.Create(ctx, plan)
	require.NoError(t, err)
	require.NoError(t, repo.Claim(ctx, key, candyFixtureRound(1)))
	// The parent lock is acquired, but its round is held by a different worker.
	blocker := testTx(t)
	var num int
	require.NoError(t, blocker.QueryRowContext(ctx, `SELECT number FROM candy_evaluation_rounds WHERE report_id=$1 FOR UPDATE`, key.ID).Scan(&num))
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	err = repo.ArmDispatch(short, key, num)
	require.Error(t, err)
	require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
	require.NoError(t, blocker.Rollback())
	got, err := repo.Get(ctx, key)
	require.NoError(t, err)
	require.Zero(t, got.Stats.Calls)
	require.Zero(t, got.Stats.DispatchUncertain)
	require.NoError(t, repo.ArmDispatch(ctx, key, num))
	_, err = integrationDB.ExecContext(ctx, `UPDATE candy_evaluation_rounds SET called=true WHERE report_id=$1`, key.ID)
	require.Error(t, err, "dispatch certainty and uncertainty must be mutually exclusive")
	_, err = integrationDB.ExecContext(ctx, `UPDATE candy_evaluation_rounds SET elapsed_ms=-1 WHERE report_id=$1`, key.ID)
	require.Error(t, err, "negative observations are invalid")
	require.NoError(t, repo.MarkCalled(ctx, key, num))
	round := candyFixtureRound(num)
	round.Status, round.Output = "incorrect", "FINAL_ANSWER: 9223372036854775808"
	answer := "9223372036854775808"
	round.Answer = &answer
	_, err = repo.Finish(ctx, key, round)
	require.Error(t, err, "out-of-range answer should fail atomically")
	answer, round.Output = "9223372036854775807", "FINAL_ANSWER: 9223372036854775807"
	got, err = repo.Finish(ctx, key, round)
	require.NoError(t, err)
	require.Equal(t, &answer, got.Rounds[0].Answer)
	require.Equal(t, 1, got.Stats.Incorrect)
}

func TestCandyEvaluationMigrationFromDraft(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	// The entire upgrade runs in a temporary namespace inside a rolled-back
	// transaction. Do not alter the integration harness's public schema.
	_, err := tx.ExecContext(ctx, `
		CREATE SCHEMA candy_migration_fixture;
		SET LOCAL search_path TO candy_migration_fixture;
		CREATE TABLE users(id BIGINT PRIMARY KEY);
		CREATE TABLE accounts(id BIGINT PRIMARY KEY);
		INSERT INTO users VALUES (1);
		INSERT INTO accounts VALUES (1)`)
	require.NoError(t, err)
	base, err := migrations.FS.ReadFile("253_candy_evaluations.sql")
	require.NoError(t, err)
	upgrade, err := migrations.FS.ReadFile("254_candy_evaluation_dispatch.sql")
	require.NoError(t, err)
	diagnostics, err := migrations.FS.ReadFile("265_candy_evaluation_rate_limit.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(base))
	require.NoError(t, err)
	id := uuid.NewString()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,effort,mode,planned,status,lease_until)
		VALUES ($1,1,1,'gpt-5.4','medium','fixed',2,'running',NOW()+INTERVAL '1 minute')`, id)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO candy_evaluation_rounds(report_id,number,kind,version,numbers,prompt,expected,circles,stars,status,called)
		VALUES ($1,1,'fixed','candy-v1','{7,9,8,7,6,4}',$2,21,9,12,'failed',TRUE),
		       ($1,2,'fixed','candy-v1','{7,9,8,7,6,4}',$2,21,9,12,'running',TRUE)`, id, candy.Prompt(candy.Fixed()))
	require.NoError(t, err)
	for pass := range 2 {
		_, err = tx.ExecContext(ctx, string(upgrade))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(diagnostics))
		require.NoError(t, err)
		var oldRows int
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM candy_evaluation_rounds WHERE rate_limit IS NULL").Scan(&oldRows))
		require.Equal(t, 2, oldRows)
		var model string
		var confirmed, unknown int
		require.NoError(t, tx.QueryRowContext(ctx, `
			SELECT upstream_model, COUNT(*) FILTER (WHERE called), COUNT(*) FILTER (WHERE dispatch_uncertain)
			FROM candy_evaluation_reports r JOIN candy_evaluation_rounds q ON r.id=q.report_id
			WHERE r.id=$1 GROUP BY upstream_model`, id).Scan(&model, &confirmed, &unknown))
		require.Equal(t, "gpt-5.4", model)
		require.Equal(t, 1+pass, confirmed)
		require.Equal(t, 1-pass, unknown)
		_, err = tx.ExecContext(ctx, `UPDATE candy_evaluation_rounds SET called=true,dispatch_uncertain=false WHERE report_id=$1`, id)
		require.NoError(t, err)
	}
}

func TestCandyEvaluationRevokedFinisher(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		called, cancel                    bool
		reportStatus, roundStatus, reason string
	}{
		{"before_send", false, false, "expired", "failed", "interrupted"},
		{"after_send", true, false, "expired", "failed", "interrupted"},
		{"while_cancelling", true, true, "cancelled", "cancelled", "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, repo := t.Context(), NewCandyEvaluationRepository(integrationDB)
			plan, other := candyFixture(t), candyFixture(t)
			key, round := plan.Key(), candyFixtureRound(1)
			_, err := repo.Create(ctx, plan)
			require.NoError(t, err)
			require.NoError(t, repo.Claim(ctx, key, round))
			require.NoError(t, repo.ArmDispatch(ctx, key, 1))
			if tc.cancel {
				_, err = repo.Cancel(ctx, key)
				require.NoError(t, err)
			}
			_, err = integrationDB.ExecContext(ctx, "UPDATE users SET role='user' WHERE id=$1", plan.AdminID)
			require.NoError(t, err)
			round.Called = tc.called
			round.Status, round.Output = "failed", "discard this late response"
			badRound := round
			badRound.Number++
			_, err = repo.Finish(ctx, key, badRound)
			require.ErrorIs(t, err, candy.ErrNotFound)
			wrong := key
			wrong.AdminID = other.AdminID
			_, err = repo.Finish(ctx, wrong, round)
			require.ErrorIs(t, err, candy.ErrNotFound)
			other.AccountID = key.AccountID
			_, err = repo.Create(ctx, other)
			require.ErrorIs(t, err, candy.ErrConflict, "only the original active round can release the lease")

			got, err := repo.Finish(ctx, key, round)
			require.ErrorIs(t, err, candy.ErrNotFound)
			require.Nil(t, got)
			var reportStatus, roundStatus, reason, output string
			var called, uncertain bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `
				SELECT r.status,q.status,q.error_code,q.output,q.called,q.dispatch_uncertain
				FROM candy_evaluation_reports r JOIN candy_evaluation_rounds q ON q.report_id=r.id
				WHERE r.id=$1 AND q.number=1`, plan.ID).Scan(&reportStatus, &roundStatus, &reason, &output, &called, &uncertain))
			require.Equal(t, tc.reportStatus, reportStatus)
			require.Equal(t, tc.roundStatus, roundStatus)
			require.Equal(t, tc.reason, reason)
			require.Empty(t, output)
			require.Equal(t, tc.called, called)
			require.False(t, uncertain)
			_, err = repo.Create(ctx, other)
			require.NoError(t, err)
		})
	}
}
