//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// This fixture exposes the boundaries where a process can lose the request or
// its database connection. Constraints and races in SQL are tested separately.
type evaluationStore struct {
	candy.Store
	mu                                             sync.Mutex
	plan                                           candy.Report
	claimErr, armErr, checkErr, markErr, finishErr error
	afterArm                                       func()
	cancelled, confirmLost                         atomic.Bool
	getCount, claims, arms, marks, finishes        atomic.Int32
}

func (db *evaluationStore) Get(_ context.Context, key candy.Key) (*candy.Report, error) {
	db.getCount.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.plan.Key() != key || db.plan.Status == "" {
		return nil, candy.ErrNotFound
	}
	copy := db.plan
	copy.Rounds = append([]candy.Round(nil), db.plan.Rounds...)
	return &copy, nil
}
func (db *evaluationStore) Create(ctx context.Context, report candy.Report) (*candy.Report, error) {
	db.mu.Lock()
	db.plan = report
	db.plan.Status = "running"
	db.mu.Unlock()
	return db.Get(ctx, report.Key())
}
func (db *evaluationStore) Claim(_ context.Context, key candy.Key, r candy.Round) error {
	db.claims.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.claimErr != nil {
		return db.claimErr
	}
	if db.plan.Key() != key || db.plan.Status != "running" || r.Number != len(db.plan.Rounds)+1 {
		return candy.ErrConflict
	}
	db.plan.Rounds = append(db.plan.Rounds, r)
	return nil
}
func (db *evaluationStore) ArmDispatch(ctx context.Context, _ candy.Key, _ int) error {
	db.arms.Add(1)
	if db.afterArm != nil {
		db.afterArm()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return db.armErr
}
func (db *evaluationStore) MarkCalled(ctx context.Context, _ candy.Key, _ int) error {
	db.marks.Add(1)
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		db.confirmLost.Store(true)
	}
	return db.markErr
}
func (db *evaluationStore) IsRunning(_ context.Context, _ candy.Key) (bool, error) {
	return !db.cancelled.Load(), db.checkErr
}
func (db *evaluationStore) Finish(ctx context.Context, key candy.Key, r candy.Round) (*candy.Report, error) {
	db.finishes.Add(1)
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		return nil, errors.New("unbounded or cancelled cleanup")
	}
	if db.finishErr != nil {
		return nil, db.finishErr
	}
	db.mu.Lock()
	if db.cancelled.Load() {
		db.plan.Status, r.Status, r.ErrorCode = "cancelled", "cancelled", "cancelled"
		r.Answer, r.Output = nil, ""
	} else if db.plan.Planned == r.Number {
		db.plan.Status = "completed"
	}
	db.plan.Rounds[r.Number-1] = r
	db.plan.Summarize()
	db.mu.Unlock()
	return db.Get(ctx, key)
}
func (db *evaluationStore) Cancel(ctx context.Context, key candy.Key) (*candy.Report, error) {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		return nil, errors.New("unbounded or cancelled cancel")
	}
	db.mu.Lock()
	db.cancelled.Store(true)
	db.plan.Status = "cancelling"
	db.mu.Unlock()
	return db.Get(ctx, key)
}

type evaluationUsers struct {
	UserRepository
	role string
}

func (u *evaluationUsers) GetByID(_ context.Context, id int64) (*User, error) {
	return &User{ID: id, Role: u.role, Status: StatusActive}, nil
}

type evaluationAccounts struct {
	AccountRepository
	account Account
	err     error
}

func (a *evaluationAccounts) GetByID(_ context.Context, id int64) (*Account, error) {
	if id != a.account.ID {
		return nil, ErrAccountNotFound
	}
	c := a.account
	return &c, a.err
}

type evaluationSlots struct {
	acquired        bool
	err             error
	calls, releases atomic.Int32
}

func (p *evaluationSlots) AcquireAccountSlot(_ context.Context, id int64, concurrency int) (*AcquireResult, error) {
	p.calls.Add(1)
	if id != 13 || concurrency != 3 {
		return nil, errors.New("wrong slot")
	}
	return &AcquireResult{Acquired: p.acquired, ReleaseFunc: func() { p.releases.Add(1) }}, p.err
}

type evaluationCaller struct {
	calls   atomic.Int32
	options candy.Options
	reject  bool
	reply   func(context.Context, string) candy.Observation
}

func (p *evaluationCaller) CandyOptions(_ context.Context, account *Account) candy.Options {
	if !account.Schedulable {
		return candy.Options{UnavailableReason: "account_unavailable"}
	}
	return p.options
}
func (p *evaluationCaller) CallCandy(ctx context.Context, a *Account, model, upstream, effort, prompt string, arm func() error, called func()) (candy.Observation, error) {
	if p.reject {
		return candy.Observation{ErrorCode: "mapping_changed"}, nil
	}
	if a.ID != 13 || model != "gpt-5.4" || upstream != "gpt-5.5" || effort != "medium" {
		return candy.Observation{}, errors.New("unexpected target")
	}
	if err := arm(); err != nil {
		return candy.Observation{}, err
	}
	if err := ctx.Err(); err != nil {
		return candy.Observation{}, err
	}
	p.calls.Add(1)
	called()
	return p.reply(ctx, prompt), nil
}

type evaluationFixture struct {
	s  *CandyEvaluationService
	db *evaluationStore
	*evaluationCaller
	slots    *evaluationSlots
	accounts *evaluationAccounts
	users    *evaluationUsers
	key      candy.Key
}

func newEvaluationFixture(t *testing.T) *evaluationFixture {
	t.Helper()
	key := candy.Key{ID: uuid.NewString(), AccountID: 13, AdminID: 7}
	db := &evaluationStore{plan: candy.Report{ID: key.ID, AccountID: key.AccountID, AdminID: key.AdminID, Model: "gpt-5.4", UpstreamModel: "gpt-5.5", Effort: "medium", Mode: "mixed", Planned: 1, Status: "running"}}
	accounts := &evaluationAccounts{account: Account{ID: 13, Concurrency: 3, Schedulable: true}}
	users := &evaluationUsers{role: RoleAdmin}
	p := &evaluationCaller{options: candy.Options{Models: []candy.Model{{ID: "gpt-5.4", UpstreamModel: "gpt-5.5", Efforts: []string{"medium"}}}}, reply: func(context.Context, string) candy.Observation { return candy.Observation{Output: "FINAL_ANSWER: 21"} }}
	slots := &evaluationSlots{acquired: true}
	s := NewCandyEvaluationService(db, accounts, users, nil, nil)
	s.caller, s.slots = p, slots
	t.Cleanup(s.Stop)
	return &evaluationFixture{s, db, p, slots, accounts, users, key}
}

func TestCandyServicePlanAndOwner(t *testing.T) {
	f := newEvaluationFixture(t)
	plan := f.db.plan
	f.db.plan.Status = ""
	plan.UpstreamModel = "untrusted"
	plan.Effort = "ultra"
	_, err := f.s.Create(t.Context(), plan)
	require.ErrorIs(t, err, candy.ErrInvalid)
	plan.Effort = "medium"
	f.users.role = RoleUser
	_, err = f.s.Create(t.Context(), plan)
	require.ErrorIs(t, err, candy.ErrNotFound)
	f.users.role = RoleAdmin
	created, err := f.s.Create(t.Context(), plan)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.5", created.UpstreamModel)
	f.accounts.err = errors.New("unavailable")
	existing, err := f.s.Create(t.Context(), plan)
	require.NoError(t, err)
	require.Equal(t, created, existing)
	plan.Planned++
	_, err = f.s.Create(t.Context(), plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.Zero(t, f.slots.calls.Load())
	require.Zero(t, f.calls.Load())
}
func TestCandyServiceSequentialMixedAndReplay(t *testing.T) {
	f := newEvaluationFixture(t)
	f.db.plan.Planned = 5
	// Fixed table then a duplicate and four distinct tables with known answers.
	f.s.random = bytes.NewReader([]byte{4, 6, 5, 4, 3, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 11, 11, 11, 11, 11, 11, 0, 11, 0, 11, 0, 0, 4, 3, 1, 4, 6, 5})
	want := []candy.Numbers{candy.Fixed(), {3, 3, 3, 3, 3, 3}, {14, 14, 14, 14, 14, 14}, {3, 14, 3, 14, 3, 3}, {7, 6, 4, 7, 9, 8}}
	outputs := []string{"29\nFINAL_ANSWER: 21", "FINAL_ANSWER: 11", "FINAL_ANSWER: 45", "FINAL_ANSWER: 14 颗", ""}
	f.reply = func(_ context.Context, prompt string) candy.Observation {
		i := int(f.calls.Load()) - 1
		require.Equal(t, candy.Prompt(want[i]), prompt)
		if i == 4 {
			return candy.Observation{ErrorCode: "upstream_error", Output: "never save"}
		}
		return candy.Observation{Output: outputs[i]}
	}
	_, err := f.s.RunRound(t.Context(), f.key, 2)
	require.ErrorIs(t, err, candy.ErrConflict)
	for i := range want {
		r, err := f.s.RunRound(t.Context(), f.key, i+1)
		require.NoError(t, err)
		require.Equal(t, i+1, r.Stats.Calls)
		require.Equal(t, i+1, r.Stats.Completed)
		require.Equal(t, want[i], r.Rounds[i].Numbers)
		replay, err := f.s.RunRound(t.Context(), f.key, i+1)
		require.NoError(t, err)
		require.Equal(t, r, replay)
	}
	f.accounts.err = ErrAccountNotFound
	got, err := f.s.RunRound(t.Context(), f.key, 1)
	require.NoError(t, err)
	require.Equal(t, "completed", got.Status)
	require.Equal(t, []int{2, 1, 1, 1}, []int{got.Stats.Correct, got.Stats.Incorrect, got.Stats.Ungradable, got.Stats.Failed})
	require.Equal(t, 2.0/3, *got.Stats.Accuracy)
	require.Equal(t, 1.0, *got.Fixed.Accuracy)
	require.Equal(t, 0.5, *got.Random.Accuracy)
	require.Empty(t, got.Rounds[4].Output)
	require.EqualValues(t, 5, f.calls.Load())
	require.EqualValues(t, 5, f.slots.releases.Load())
	require.EqualValues(t, 5, f.db.marks.Load())
}
func TestCandyServiceRateLimitReplay(t *testing.T) {
	for _, tc := range []struct {
		code, kind string
		keep       bool
	}{
		{"rate_limited", "requests", true},
		{"rate_limited", "private", false},
		{"upstream_error", "requests", false},
	} {
		t.Run(tc.code+"_"+tc.kind, func(t *testing.T) {
			f := newEvaluationFixture(t)
			detail := &candy.RateLimit{Source: "sse", Kind: tc.kind}
			f.reply = func(context.Context, string) candy.Observation {
				return candy.Observation{ErrorCode: tc.code, RateLimit: detail, Output: "discard this error body"}
			}
			report, err := f.s.RunRound(t.Context(), f.key, 1)
			require.NoError(t, err)
			require.Equal(t, candy.Stats{Calls: 1, Completed: 1, Failed: 1}, report.Stats)
			require.Len(t, report.Rounds, 1)
			round := report.Rounds[0]
			require.Equal(t, tc.code, round.ErrorCode)
			require.Empty(t, round.Output)
			if tc.keep {
				require.Equal(t, detail, round.RateLimit)
			} else {
				require.Nil(t, round.RateLimit)
			}
			replay, err := f.s.RunRound(t.Context(), f.key, 1)
			require.NoError(t, err)
			require.Equal(t, report, replay)
			require.EqualValues(t, 1, f.calls.Load())
			require.EqualValues(t, 1, f.db.arms.Load())
			require.EqualValues(t, 1, f.slots.releases.Load())
		})
	}
}

func TestCandyServiceZeroDispatch(t *testing.T) {
	failure := errors.New("database write failed")
	for _, tc := range []struct {
		name    string
		setup   func(*evaluationFixture)
		release int32
	}{
		{"missing", func(f *evaluationFixture) { f.accounts.err = ErrAccountNotFound }, 0},
		{"not_acquired", func(f *evaluationFixture) { f.slots.acquired = false }, 0},
		{"slot_error", func(f *evaluationFixture) { f.slots.err = failure }, 1},
		{"preflight", func(f *evaluationFixture) { f.reject = true }, 1},
		{"arm", func(f *evaluationFixture) { f.db.armErr = failure }, 1},
		{"last_check", func(f *evaluationFixture) { f.db.checkErr = failure }, 1},
		{"cancel_after_arm", func(f *evaluationFixture) { f.db.afterArm = func() { f.db.cancelled.Store(true) } }, 1},
		{"changed_credentials", func(f *evaluationFixture) {
			f.db.afterArm = func() { f.accounts.account.Credentials = map[string]any{"base_url": "changed"} }
		}, 1},
		{"changed_proxy", func(f *evaluationFixture) { f.db.afterArm = func() { f.accounts.account.Proxy = &Proxy{ID: 2} } }, 1},
		{"removed_model", func(f *evaluationFixture) { f.db.afterArm = func() { f.options.Models[0].UpstreamModel = "gpt-5.4" } }, 1},
		{"unschedulable", func(f *evaluationFixture) { f.db.afterArm = func() { f.accounts.account.Schedulable = false } }, 1},
		{"lost_role", func(f *evaluationFixture) { f.db.afterArm = func() { f.users.role = RoleUser } }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEvaluationFixture(t)
			tc.setup(f)
			got, err := f.s.RunRound(t.Context(), f.key, 1)
			require.NoError(t, err)
			require.Zero(t, f.calls.Load())
			require.Zero(t, f.db.marks.Load())
			require.Equal(t, tc.release, f.slots.releases.Load())
			require.Zero(t, got.Stats.Calls)
			require.Zero(t, got.Stats.DispatchUncertain)
			require.Equal(t, 1, got.Stats.Failed+got.Stats.Cancelled)
			require.Nil(t, got.Stats.Accuracy)
			require.EqualValues(t, 1, f.db.finishes.Load())
		})
	}
}
func TestCandyServiceRandomUnavailableAndClaimFailure(t *testing.T) {
	f := newEvaluationFixture(t)
	f.s.random = iotest.ErrReader(errors.New("unavailable"))
	f.db.plan.Mode = "random"
	_, err := f.s.RunRound(t.Context(), f.key, 1)
	require.ErrorIs(t, err, candy.ErrRandomSource)
	require.Zero(t, f.db.claims.Load())
	f.db.plan.Mode = "fixed"
	f.db.claimErr = errors.New("claim failed")
	_, err = f.s.RunRound(t.Context(), f.key, 1)
	require.ErrorIs(t, err, f.db.claimErr)
	require.Zero(t, f.slots.calls.Load())
	require.Zero(t, f.calls.Load())
}
func TestCandyServiceFinishAndConfirmationLoss(t *testing.T) {
	for _, finishFails := range []bool{false, true} {
		t.Run(strconv.FormatBool(finishFails), func(t *testing.T) {
			f := newEvaluationFixture(t)
			f.db.markErr = errors.New("confirmation failed")
			if finishFails {
				f.db.finishErr = errors.New("finish failed")
			}
			got, err := f.s.RunRound(t.Context(), f.key, 1)
			if finishFails {
				require.ErrorIs(t, err, f.db.finishErr)
				require.Nil(t, got)
				_, err = f.s.RunRound(t.Context(), f.key, 1)
				require.ErrorIs(t, err, candy.ErrConflict)
			} else {
				require.NoError(t, err)
				require.Equal(t, 1, got.Stats.Calls)
				require.Equal(t, "correct", got.Rounds[0].Status)
			}
			require.False(t, f.db.confirmLost.Load())
			require.EqualValues(t, 1, f.calls.Load())
			require.EqualValues(t, 1, f.slots.releases.Load())
		})
	}
}
func TestCandyServiceCancellationAndShutdown(t *testing.T) {
	for _, stage := range []string{"local", "other_process", "disconnect_first", "disconnect_only", "deadline", "shutdown"} {
		t.Run(stage, func(t *testing.T) {
			f := newEvaluationFixture(t)
			if stage == "deadline" {
				f.s.callTimeout = 50 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started := make(chan struct{})
			f.reply = func(ctx context.Context, _ string) candy.Observation {
				close(started)
				<-ctx.Done()
				return candy.Observation{Output: "late\nFINAL_ANSWER: 21"}
			}
			done := make(chan error, 1)
			go func() { _, err := f.s.RunRound(ctx, f.key, 1); done <- err }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("not dispatched")
			}
			_, err := f.s.RunRound(t.Context(), f.key, 1)
			require.ErrorIs(t, err, candy.ErrConflict)
			switch stage {
			case "local", "disconnect_first":
				if stage == "disconnect_first" {
					cancel()
					time.Sleep(30 * time.Millisecond)
				}
				cancelling, err := f.s.Cancel(ctx, f.key)
				require.NoError(t, err)
				require.Equal(t, "cancelling", cancelling.Status)
			case "disconnect_only":
				cancel()
			case "other_process":
				f.db.cancelled.Store(true)
			case "shutdown":
				f.s.Stop()
			}
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(4 * time.Second):
				t.Fatal("leaked worker")
			}
			got, err := f.s.Get(t.Context(), f.key)
			require.NoError(t, err)
			require.Equal(t, 1, got.Stats.Calls)
			require.Empty(t, got.Rounds[0].Output)
			require.Nil(t, got.Rounds[0].Answer)
			switch stage {
			case "disconnect_only", "shutdown":
				require.Equal(t, 1, got.Stats.Failed)
				require.Equal(t, "interrupted", got.Rounds[0].ErrorCode)
			case "deadline":
				require.Equal(t, "timeout", got.Rounds[0].ErrorCode)
			default:
				require.Equal(t, "cancelled", got.Status)
			}
			require.EqualValues(t, 1, f.slots.releases.Load())
			require.Empty(t, f.s.active)
		})
	}
}
func TestCandyServiceAnswerPrecisionAndUnknownDispatch(t *testing.T) {
	f := newEvaluationFixture(t)
	f.reply = func(context.Context, string) candy.Observation {
		return candy.Observation{Output: fmt.Sprintf("FINAL_ANSWER: %d", int64(9223372036854775807))}
	}
	got, err := f.s.RunRound(t.Context(), f.key, 1)
	require.NoError(t, err)
	require.Equal(t, "9223372036854775807", *got.Rounds[0].Answer)
	require.Equal(t, 1, got.Stats.Incorrect)
	got.Rounds = append(got.Rounds, candy.Round{Number: 2, Kind: "random", Status: "failed", DispatchUncertain: true})
	got.Summarize()
	require.Equal(t, 1, got.Stats.Calls)
	require.Equal(t, 1, got.Stats.DispatchUncertain)
	require.Equal(t, 1, got.Random.DispatchUncertain)
	require.Zero(t, got.Fixed.DispatchUncertain)
}

// A second worker can win and even complete a round after our initial read
// but before the claim is attempted. A replay must only return its result.
type competingCandyStore struct {
	*evaluationStore
	finished     bool
	winnerEffort string
}

func (d *competingCandyStore) Claim(_ context.Context, _ candy.Key, r candy.Round) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.finished {
		if d.winnerEffort != "" {
			d.plan.Effort = d.winnerEffort
		}
		r.Status, r.Called, r.Output = "correct", true, "FINAL_ANSWER: 21"
		answer := "21"
		r.Answer = &answer
		d.plan.Status = "completed"
	}
	d.plan.Rounds = []candy.Round{r}
	d.plan.Summarize()
	return candy.ErrConflict
}

func TestCandyServiceLosingClaimReadsWinner(t *testing.T) {
	for _, finished := range []bool{true, false} {
		f := newEvaluationFixture(t)
		f.s.store = &competingCandyStore{evaluationStore: f.db, finished: finished}
		report, err := f.s.RunRound(t.Context(), f.key, 1)
		if finished {
			require.NoError(t, err)
			require.Equal(t, "completed", report.Status)
			require.Equal(t, 1, report.Stats.Correct)
		} else {
			require.ErrorIs(t, err, candy.ErrConflict)
			require.Nil(t, report)
		}
		require.EqualValues(t, 2, f.db.getCount.Load())
		require.Zero(t, f.slots.calls.Load())
		require.Zero(t, f.calls.Load())
		require.Zero(t, f.db.arms.Load())
	}
}

func TestCandyServiceContinuousReplayPinsEffort(t *testing.T) {
	for _, tc := range []struct {
		authorized, saved, winner string
		reads                     int32
	}{
		{"high", "high", "low", 2}, // Competitor completed another configuration.
		{"high", "medium", "", 1},
		{"high", "", "", 1},
		{"", "", "", 1},
		{"ultra", "ultra", "", 1},
	} {
		f := newEvaluationFixture(t)
		f.db.plan.Mode, f.db.plan.Effort = "fixed", tc.saved
		f.s.store = &competingCandyStore{evaluationStore: f.db, finished: true, winnerEffort: tc.winner}
		permit := monitorPermit{token: "worker", continuousMode: "fixed", continuousEffort: tc.authorized}
		ctx := context.WithValue(candy.WithMonitorRun(t.Context(), 7), monitorPermitKey{}, permit)
		report, err := f.s.RunRound(ctx, f.key, 1)
		require.ErrorIs(t, err, candy.ErrConflict)
		require.Nil(t, report)
		require.Equal(t, tc.reads, f.db.getCount.Load())
		require.Zero(t, f.db.arms.Load())
		require.Zero(t, f.calls.Load())
	}
}

func TestCandyServiceWatcherCapacityAndDrain(t *testing.T) {
	f := newEvaluationFixture(t)
	for i := 0; i < candyMaxInFlight; i++ {
		_, done, err := f.s.begin(t.Context(), f.key)
		require.NoError(t, err)
		t.Cleanup(done)
	}
	_, err := f.s.RunRound(t.Context(), f.key, 1)
	require.ErrorIs(t, err, candy.ErrUnavailable)
	require.Zero(t, f.db.claims.Load())
	require.Zero(t, f.calls.Load())
}
