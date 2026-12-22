package service

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
)

const (
	candyCallTimeout  = 90 * time.Second
	candyWriteTimeout = 3 * time.Second
	candyPollInterval = 300 * time.Millisecond
	// Bound concurrent cancellation watchers, independently of per-account
	// slots. Nothing is queued in memory and no background worker advances a plan.
	candyMaxInFlight = 64
)

type candyCaller interface {
	CandyOptions(context.Context, *Account) candy.Options
	CallCandy(context.Context, *Account, string, string, string, string, func() error, func()) (candy.Observation, error)
}

type candySlotProvider interface {
	AcquireAccountSlot(context.Context, int64, int) (*AcquireResult, error)
}

// CandyEvaluationService coordinates exactly one requested round. Ownership,
// dispatch rights, cancellations and replay survive a process change in Store.
type CandyEvaluationService struct {
	store       candy.Store
	accounts    AccountRepository
	users       UserRepository
	caller      candyCaller
	slots       candySlotProvider
	random      io.Reader
	callTimeout time.Duration

	mu      sync.Mutex
	stopped bool
	active  map[*candyAttempt]struct{}
	wg      sync.WaitGroup
}

type candyAttempt struct {
	key    candy.Key
	cancel context.CancelFunc
}

func NewCandyEvaluationService(store candy.Store, accounts AccountRepository, users UserRepository,
	caller *AccountTestService, slots *ConcurrencyService) *CandyEvaluationService {
	return &CandyEvaluationService{
		store: store, accounts: accounts, users: users, caller: caller, slots: slots,
		random: rand.Reader, callTimeout: candyCallTimeout, active: make(map[*candyAttempt]struct{}),
	}
}

// Stop cancels only live work. A shutdown is not an administrator cancellation.
func (s *CandyEvaluationService) Stop() {
	s.mu.Lock()
	s.stopped = true
	for a := range s.active {
		a.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *CandyEvaluationService) begin(ctx context.Context, key candy.Key) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || len(s.active) >= candyMaxInFlight {
		return nil, nil, candy.ErrUnavailable
	}
	// Claim and preflight are bounded separately, before the call budget.
	ctx, cancel := context.WithTimeout(ctx, s.callTimeout+10*time.Second)
	a := &candyAttempt{key: key, cancel: cancel}
	s.active[a] = struct{}{}
	s.wg.Add(1)
	return ctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.active, a)
		s.mu.Unlock()
		s.wg.Done()
	}, nil
}

// A continuous check needs current admin eligibility and current bindings,
// not the administrator's group list or every bound group's full settings.
// The source/destination policies are read separately at each gate. Do not
// cache, reuse a prepared account, or fall back after a failed read.
type candyMonitorAdminReader interface {
	IsCandyMonitorAdmin(context.Context, int64) (bool, error)
}

type candyMonitorAccountReader interface {
	GetCandyMonitorAccount(context.Context, int64) (*Account, error)
}

func (s *CandyEvaluationService) account(ctx context.Context, accountID, adminID int64, continuous bool) (*Account, error) {
	if accountID <= 0 || adminID <= 0 {
		return nil, candy.ErrNotFound
	}
	var active bool
	var err error
	if reader, ok := s.users.(candyMonitorAdminReader); ok && continuous {
		active, err = reader.IsCandyMonitorAdmin(ctx, adminID)
	} else {
		var u *User
		u, err = s.users.GetByID(ctx, adminID)
		active = err == nil && u != nil && u.ID == adminID && u.IsActive() && u.IsAdmin()
	}
	if errors.Is(err, ErrUserNotFound) || (err == nil && !active) {
		return nil, candy.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var account *Account
	if reader, ok := s.accounts.(candyMonitorAccountReader); ok && continuous {
		account, err = reader.GetCandyMonitorAccount(ctx, accountID)
	} else {
		account, err = s.accounts.GetByID(ctx, accountID)
	}
	if errors.Is(err, ErrAccountNotFound) || (err == nil && (account == nil || account.ID != accountID)) {
		return nil, candy.ErrNotFound
	}
	return account, err
}

func (s *CandyEvaluationService) Options(ctx context.Context, accountID, adminID int64) (candy.Options, error) {
	account, err := s.account(ctx, accountID, adminID, false)
	if err != nil {
		return candy.Options{}, err
	}
	return s.caller.CandyOptions(ctx, account), nil
}

func (s *CandyEvaluationService) Create(ctx context.Context, plan candy.Report) (*candy.Report, error) {
	if plan.Planned < 1 || plan.Planned > candy.MaxRounds || (plan.Mode != "fixed" && plan.Mode != "random" && plan.Mode != "mixed") {
		return nil, candy.ErrInvalid
	}
	// Check for replays before live capabilities: loss of quota or a model
	// change must never turn a saved result into another paid attempt.
	existing, err := s.store.Get(ctx, plan.Key())
	if err == nil {
		if existing.Model != plan.Model || existing.Effort != plan.Effort || existing.Mode != plan.Mode || existing.Planned != plan.Planned {
			return nil, candy.ErrConflict
		}
		return existing, nil
	}
	if !errors.Is(err, candy.ErrNotFound) {
		return nil, err
	}
	options, err := s.Options(ctx, plan.AccountID, plan.AdminID)
	if err != nil {
		return nil, err
	}
	if options.UnavailableReason != "" {
		return nil, candy.ErrUnavailable
	}
	if options.Check(plan.Model, plan.Effort) != "" {
		return nil, candy.ErrInvalid
	}
	for _, m := range options.Models {
		if m.ID == plan.Model && m.UpstreamModel != "" {
			plan.UpstreamModel = m.UpstreamModel
			return s.store.Create(ctx, plan)
		}
	}
	return nil, candy.ErrUnavailable
}

// Get and List use the store's live owner checks but never load credentials.
func (s *CandyEvaluationService) Get(ctx context.Context, key candy.Key) (*candy.Report, error) {
	return s.store.Get(ctx, key)
}

func (s *CandyEvaluationService) List(ctx context.Context, accountID, adminID int64, page, pageSize int) ([]candy.Report, int64, error) {
	return s.store.List(ctx, accountID, adminID, page, pageSize)
}

func (s *CandyEvaluationService) Cancel(ctx context.Context, key candy.Key) (*candy.Report, error) {
	// A validated cancellation must outlive the modal that requested it.
	writeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), candyWriteTimeout)
	defer done()
	report, err := s.store.Cancel(writeCtx, key)
	if err == nil && report.Status == "cancelling" {
		s.mu.Lock()
		for a := range s.active {
			if a.key == key {
				a.cancel()
			}
		}
		s.mu.Unlock()
	}
	return report, err
}

func (s *CandyEvaluationService) question(report *candy.Report, number int, continuous bool) (candy.Round, error) {
	round := candy.Round{Number: number, Status: "running", Version: candy.Version, Kind: "fixed", Numbers: candy.Fixed()}
	if report.Mode == "random" || (report.Mode == "mixed" && number > 1) {
		used := make(map[candy.Numbers]bool, len(report.Rounds))
		if continuous {
			// Random evidence cannot use the known fixed table. Reject that
			// draw locally before spending a model call.
			used[candy.Fixed()] = true
		}
		for _, r := range report.Rounds {
			used[r.Numbers] = true
		}
		table, err := candy.Random(s.random, used)
		if err != nil {
			return candy.Round{}, candy.ErrRandomSource
		}
		round.Numbers, round.Kind = table, "random"
	}
	round.Prompt = candy.Prompt(round.Numbers)
	round.Expected, round.Circles, round.Stars = candy.Solve(round.Numbers)
	return round, nil
}

func candySavedRound(report *candy.Report, number int) bool {
	return number > 0 && number <= len(report.Rounds) && report.Rounds[number-1].Number == number &&
		report.Rounds[number-1].Status != "running"
}

func (s *CandyEvaluationService) RunRound(ctx context.Context, key candy.Key, number int) (*candy.Report, error) {
	if number < 1 || number > candy.MaxRounds {
		return nil, candy.ErrInvalid
	}
	report, err := s.store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	permit, _ := ctx.Value(monitorPermitKey{}).(monitorPermit)
	if !permit.matchesReport(report) {
		return nil, candy.ErrConflict
	}
	if candySavedRound(report, number) {
		return report, nil
	}
	if report.Status != "running" || number > report.Planned || number != len(report.Rounds)+1 ||
		(number > 1 && !candySavedRound(report, number-1)) {
		return nil, candy.ErrConflict
	}
	round, err := s.question(report, number, permit.continuousMode != "")
	if err != nil {
		return nil, err
	}
	work, end, err := s.begin(ctx, key)
	if err != nil {
		return nil, err
	}
	defer end()
	preflight, stopPreflight := context.WithTimeout(work, 8*time.Second)
	defer stopPreflight()
	if err = s.store.Claim(preflight, key, round); err != nil {
		if !errors.Is(err, candy.ErrConflict) {
			return nil, err
		}
		// A competing handler may have completed between Get and Claim.
		fresh, readErr := s.store.Get(ctx, key)
		if readErr != nil {
			return nil, readErr
		}
		if permit.matchesReport(fresh) && candySavedRound(fresh, number) {
			return fresh, nil
		}
		return nil, candy.ErrConflict
	}

	s.evaluate(work, preflight, report, &round)
	// Only a committed cancelling state converts a round to cancelled.
	// A browser may close the round connection just before its independent
	// cancellation POST arrives. Allow that write a short, bounded head start.
	if ctx.Err() != nil && round.ErrorCode == "interrupted" {
		s.awaitCancelIntent(ctx, key)
	}
	writeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), candyWriteTimeout)
	defer done()
	return s.store.Finish(writeCtx, key, round)
}

func (s *CandyEvaluationService) awaitCancelIntent(parent context.Context, key candy.Key) {
	ctx, done := context.WithTimeout(context.WithoutCancel(parent), 750*time.Millisecond)
	defer done()
	ticker := time.NewTicker(75 * time.Millisecond)
	defer ticker.Stop()
	for {
		running, err := s.store.IsRunning(ctx, key)
		if err != nil || !running {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// watch is active only while this request is running. A failed check fails
// closed. The caller always cancels and joins it before releasing the slot.
func (s *CandyEvaluationService) watch(ctx context.Context, cancel context.CancelFunc, key candy.Key, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(candyPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, stop := context.WithTimeout(ctx, 2*time.Second)
			ok, err := s.store.IsRunning(check, key)
			ok = ok && monitorReady(check)
			stop()
			if err != nil || !ok {
				cancel()
				return
			}
		}
	}
}

func (s *CandyEvaluationService) evaluate(ctx, preflight context.Context, report *candy.Report, round *candy.Round) {
	round.Status, round.ErrorCode = "failed", "interrupted"
	key, number := report.Key(), round.Number
	account, err := s.evaluationAccount(preflight, key)
	if err != nil || preflight.Err() != nil {
		if ctx.Err() == nil {
			round.ErrorCode = "account_unavailable"
		}
		return
	}
	var slot *AcquireResult
	if candy.MonitorRunID(ctx) != 0 {
		guarded, ok := s.slots.(interface {
			AcquireCandyMonitorSlot(context.Context, int64, int) (*AcquireResult, error)
		})
		if !ok || !monitorReady(preflight) {
			round.ErrorCode = "concurrency_unavailable"
			return
		}
		slot, err = guarded.AcquireCandyMonitorSlot(preflight, key.AccountID, min(account.Concurrency, account.EffectiveLoadFactor()))
	} else {
		slot, err = s.slots.AcquireAccountSlot(preflight, key.AccountID, account.Concurrency)
	}
	if slot != nil && slot.Acquired && slot.ReleaseFunc != nil {
		defer slot.ReleaseFunc()
	}
	if err != nil || slot == nil || !slot.Acquired || slot.ReleaseFunc == nil {
		if ctx.Err() == nil {
			round.ErrorCode = "concurrency_unavailable"
		}
		return
	}
	call, stop := context.WithTimeout(ctx, s.callTimeout)
	defer stop()
	var watcher chan struct{}
	var started time.Time
	var called atomic.Bool
	beforeSend := func() error {
		if err := preflight.Err(); err != nil {
			return err
		}
		if !monitorReady(preflight) {
			return candy.ErrCancelled
		}
		dispatch, capacityErr := withMonitorCapacity(preflight)
		if capacityErr != nil {
			return capacityErr
		}
		if err := s.store.ArmDispatch(dispatch, key, number); err != nil {
			return err
		}
		// Slot acquisition and the dispatch transaction may both have waited.
		// Never submit a request prepared with stale credentials or routing.
		if err := s.recheck(preflight, report, account); err != nil {
			return err
		}
		ok, err := s.store.IsRunning(preflight, key)
		if err != nil {
			return err
		}
		// Keep the group versions verified by ArmDispatch until the last
		// readiness check. A rule can change while the account is re-read.
		if !ok || !monitorReady(dispatch) {
			return candy.ErrCancelled
		}
		if err := call.Err(); err != nil {
			return err
		}
		watcher = make(chan struct{})
		go s.watch(call, stop, key, watcher)
		started = time.Now()
		return nil
	}
	onCalled := func() {
		called.Store(true)
		save, done := context.WithTimeout(context.WithoutCancel(ctx), candyWriteTimeout)
		defer done()
		// Finish also persists the observed bit atomically. If both writes
		// fail the lease keeps the dispatch uncertain, never replayable.
		_ = s.store.MarkCalled(save, key, number)
	}
	obs, callErr := s.caller.CallCandy(call, account, report.Model, report.UpstreamModel, report.Effort, round.Prompt, beforeSend, onCalled)
	callState := call.Err()
	stop()
	if watcher != nil {
		<-watcher
	}
	round.Called = called.Load()
	if round.Called {
		elapsed := time.Since(started).Milliseconds()
		round.ElapsedMS = &elapsed
	}
	switch {
	case errors.Is(callState, context.DeadlineExceeded):
		round.ErrorCode = "timeout"
	case callState != nil || ctx.Err() != nil || errors.Is(callErr, candy.ErrCancelled) || obs.ErrorCode == "cancelled":
		round.ErrorCode = "interrupted"
	case errors.Is(callErr, candy.ErrUnavailable):
		round.ErrorCode = "account_unavailable"
	case callErr != nil:
		round.ErrorCode = "dispatch_unavailable"
	default:
		applyCandyObservation(round, obs)
	}
}

// Updating last_used_at in the ordinary gateway also advances updated_at.
// A continuous patrol has a live generation check after this comparison,
// so it can tolerate that bookkeeping alone. The slow path compares the
// entire freshly read account, failing closed for any other difference.
// Manual checks and legacy jobs still require the exact timestamp.
func sameCandyAccountVersion(ctx context.Context, prepared, fresh *Account) bool {
	if fresh.UpdatedAt.Equal(prepared.UpdatedAt) {
		return true
	}
	p, ok := ctx.Value(monitorPermitKey{}).(monitorPermit)
	if !ok || candy.MonitorRunID(ctx) <= 0 || p.token == "" || p.ready == nil || p.held == nil ||
		(p.continuousMode != "random" && p.continuousMode != "fixed") ||
		!fresh.UpdatedAt.After(prepared.UpdatedAt) || fresh.LastUsedAt == nil || fresh.LastUsedAt.IsZero() ||
		(prepared.LastUsedAt != nil && !fresh.LastUsedAt.After(*prepared.LastUsedAt)) {
		return false
	}
	expected := *prepared
	expected.UpdatedAt, expected.LastUsedAt = fresh.UpdatedAt, fresh.LastUsedAt
	return reflect.DeepEqual(&expected, fresh)
}

func (s *CandyEvaluationService) recheck(ctx context.Context, report *candy.Report, prepared *Account) error {
	permit, _ := ctx.Value(monitorPermitKey{}).(monitorPermit)
	if !permit.matchesReport(report) {
		return candy.ErrUnavailable
	}
	fresh, err := s.evaluationAccount(ctx, report.Key())
	if err != nil {
		return err
	}
	if fresh.Platform != prepared.Platform || fresh.Type != prepared.Type || fresh.Concurrency != prepared.Concurrency ||
		!sameCandyAccountVersion(ctx, prepared, fresh) || !reflect.DeepEqual(fresh.Proxy, prepared.Proxy) ||
		!reflect.DeepEqual(fresh.ProxyID, prepared.ProxyID) || !reflect.DeepEqual(fresh.Credentials, prepared.Credentials) {
		return candy.ErrUnavailable
	}
	options := candyOptionsForModel(ctx, s.caller, fresh, report.Model)
	if options.Check(report.Model, report.Effort) == "" {
		for _, model := range options.Models {
			if model.ID == report.Model && model.UpstreamModel == report.UpstreamModel {
				return nil
			}
		}
	}
	return candy.ErrUnavailable
}

func applyCandyObservation(round *candy.Round, obs candy.Observation) {
	round.Model, round.Effort = obs.Model, obs.Effort
	round.InputTokens, round.OutputTokens, round.ReasoningTokens = obs.InputTokens, obs.OutputTokens, obs.ReasoningTokens
	if obs.ErrorCode != "" {
		round.ErrorCode = obs.ErrorCode
		round.SetRateLimit(obs.RateLimit)
		return
	}
	if !round.Called || strings.TrimSpace(obs.Output) == "" {
		round.ErrorCode = "empty_response"
		return
	}
	round.ErrorCode, round.Output = "", obs.Output
	status, answer := candy.Grade(obs.Output, round.Expected)
	round.Status = status
	if answer != nil {
		value := strconv.FormatInt(*answer, 10)
		round.Answer = &value
	}
}
