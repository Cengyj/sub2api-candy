//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type continuousRunnerStore struct {
	CandyMonitorStore
	mutate    func(*CandyMonitorCheck)
	err       error
	checks    int
	completed bool
	decision  *CandyMonitorCheck
	reason    string
}

func (s *continuousRunnerStore) ContinuousCheck(_ context.Context, j CandyMonitorJob) (CandyMonitorCheck, error) {
	s.checks++
	c := CandyMonitorCheck{AccountID: j.AccountID, AccountGeneration: 11, RunMode: j.RunMode,
		Bound: j.GroupID > 0 && !(j.ActionID > 0 && j.Config.FailureAction == "move"),
		Capacity: CandyMonitorCapacityResult{CheckedAt: time.Now(), AccountIDs: []int64{j.AccountID},
			AccountGenerations: map[int64]int64{j.AccountID: 11}, GroupGenerations: map[int64]int64{}}}
	for _, id := range []int64{j.GroupID, j.Config.TargetGroupID} {
		if id != 0 {
			c.Capacity.GroupIDs = append(c.Capacity.GroupIDs, id)
			c.Capacity.GroupGenerations[id] = id + 1
		}
	}
	slices.Sort(c.Capacity.GroupIDs)
	c.GroupGeneration = c.Capacity.GroupGenerations[j.GroupID]
	if s.mutate != nil {
		s.mutate(&c)
	}
	return c, s.err
}

func (s *continuousRunnerStore) Heartbeat(context.Context, CandyMonitorJob, bool) error {
	return nil
}

func (s *continuousRunnerStore) Complete(_ context.Context, _ CandyMonitorJob, why string) (bool, error) {
	s.completed, s.reason = true, why
	return why == "", nil
}

func (s *continuousRunnerStore) Decide(_ context.Context, _ CandyMonitorJob, c CandyMonitorCheck) error {
	s.decision = &c
	return nil
}

type continuousRunnerSlots struct {
	ConcurrencyCache
	busy int
	held atomic.Bool
}

func (s *continuousRunnerSlots) CandyMonitorCapacity(_ context.Context, _ int64, limit int) (int, bool, error) {
	free := limit - s.busy
	if s.held.Load() {
		free--
	}
	return free, true, nil
}

func (s *continuousRunnerSlots) AcquireCandyMonitorSlot(_ context.Context, _ int64, limit int, _ string) (bool, error) {
	return limit-s.busy >= 2 && s.held.CompareAndSwap(false, true), nil
}

func (s *continuousRunnerSlots) ReleaseCandyMonitorSlot(context.Context, int64, string) error {
	s.held.Store(false)
	return nil
}

type continuousProbeStore struct {
	CandyProbeStore
	busy bool
}

func (s *continuousProbeStore) Ready(context.Context, string, int64) bool { return !s.busy }

type continuousRunnerGroups struct {
	GroupRepository
	values map[int64]*Group
	reads  []int64
}

func (g *continuousRunnerGroups) GetByIDLite(_ context.Context, id int64) (*Group, error) {
	g.reads = append(g.reads, id)
	return g.values[id], nil
}

type continuousRunnerFixture struct {
	*evaluationFixture
	service *CandyMonitorService
	store   *continuousRunnerStore
	cache   *continuousRunnerSlots
	probe   *continuousProbeStore
	guard   *candyGuardFakeStore
	job     CandyMonitorJob
	group   *Group
	groups  *continuousRunnerGroups
	sent    int
}

func newContinuousRunnerFixture(t *testing.T) *continuousRunnerFixture {
	t.Helper()
	f := &continuousRunnerFixture{evaluationFixture: newEvaluationFixture(t),
		store: &continuousRunnerStore{}, cache: &continuousRunnerSlots{}, probe: &continuousProbeStore{},
		guard: &candyGuardFakeStore{ready: true},
		group: &Group{ID: 9, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}}
	f.job = CandyMonitorJob{ID: 1, AdminID: f.key.AdminID, PolicyID: 3, Version: 2, AccountID: f.key.AccountID,
		Sequence: 4, Origin: candy.EvidenceScheduled, UpstreamModel: "gpt-5.4", RunMode: "standard",
		WindowEnd: time.Now().Add(time.Minute), Config: candy.MonitorConfig{
			AccountIDs: []int64{f.key.AccountID}, Name: "patrol", Model: "gpt-5.4", Effort: "medium",
			Mode: "random", Rounds: 1, IntervalSeconds: 120, Timezone: "UTC", AcceptUnknownCost: true,
			FailureAction: "pause", FailureThreshold: 3,
		}}
	f.accounts.account = *candyProbeAccount()
	f.accounts.account.ID = f.job.AccountID
	f.db.plan.Mode, f.db.plan.UpstreamModel = "random", f.job.UpstreamModel
	tester := candyProbeService()
	tester.httpUpstream = candyProbe{send: func(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
		f.sent++
		require.Equal(t, f.job.AccountID, id)
		require.Equal(t, f.job.ID, candy.MonitorRunID(req.Context()))
		require.Equal(t, f.job.Token, CandyMonitorToken(req.Context()))
		require.True(t, f.cache.held.Load())
		require.Equal(t, !continuousPausedRetest(f.job), f.accounts.account.Schedulable)
		return candyProbeResponse("FINAL_ANSWER: 21"), nil
	}}
	slots := NewConcurrencyService(f.cache)
	f.s.slots, f.s.caller = slots, tester
	probes := NewCandyMonitorProbes(f.probe)
	probes.enabled, probes.healthy = true, true
	t.Cleanup(probes.cancel)
	f.groups = &continuousRunnerGroups{values: map[int64]*Group{
		f.group.ID: f.group, 5: {ID: 5, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true},
	}}
	f.service = &CandyMonitorService{store: f.store, mode: f.job.RunMode, eval: f.s, probes: probes, slots: slots,
		guard:    &CandyMonitorGuard{store: f.guard, deployment: CandyGuardInstance{Attested: true, Replicas: 1}},
		capacity: &CandyMonitorCapacityGuard{groups: f.groups}}
	f.service.enabled.Store(true)
	return f
}

func (f *continuousRunnerFixture) claim() {
	f.job.Token, f.job.ReportID = "worker", f.key.ID
}

func (f *continuousRunnerFixture) paused() {
	f.job.ActionID, f.job.Origin = 21, candy.EvidenceRetest
	f.accounts.account.Schedulable = false
}

func (f *continuousRunnerFixture) grouped() {
	f.job.GroupID, f.job.Config.GroupID, f.job.Config.AccountIDs = f.group.ID, f.group.ID, []int64{}
	f.accounts.account.GroupIDs = []int64{f.group.ID, 50}
}

func (f *continuousRunnerFixture) moving() {
	f.grouped()
	f.job.Config.FailureAction, f.job.Config.TargetGroupID = "move", 5
}

func TestCandyContinuousRunnerMoveDestination(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*continuousRunnerFixture)
	}{
		{"oauth", "target_requires_oauth", func(f *continuousRunnerFixture) { f.groups.values[5].RequireOAuthOnly = true }},
		{"privacy", "target_requires_privacy", func(f *continuousRunnerFixture) { f.groups.values[5].RequirePrivacySet = true }},
		{"privacy satisfied", "", func(f *continuousRunnerFixture) {
			f.groups.values[5].RequirePrivacySet = true
			f.accounts.account.Extra["privacy_mode"] = PrivacyModeTrainingOff
		}},
		{"destination serves other models", "", func(f *continuousRunnerFixture) {
			f.groups.values[5].ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"other"}}
		}},
		{"missing", "guard_unavailable", func(f *continuousRunnerFixture) { delete(f.groups.values, 5) }},
		{"wrong id", "guard_unavailable", func(f *continuousRunnerFixture) { f.groups.values[5].ID = 88 }},
		{"not hydrated", "guard_unavailable", func(f *continuousRunnerFixture) { f.groups.values[5].Hydrated = false }},
		{"inactive", "guard_unavailable", func(f *continuousRunnerFixture) { f.groups.values[5].Status = "disabled" }},
		{"other platform", "guard_unavailable", func(f *continuousRunnerFixture) { f.groups.values[5].Platform = PlatformAnthropic }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.moving()
			tc.change(f)
			c, why := f.service.precheck(t.Context(), f.job)
			require.Equal(t, tc.reason, why)
			require.Equal(t, tc.reason == "", c.Capacity.Allowed)
			require.Equal(t, []int64{9, 5}, f.groups.reads)
			require.Zero(t, f.sent)
			require.False(t, f.cache.held.Load())
		})
	}
}

func TestCandyContinuousRunnerMoveDestinationRecheckedBeforeSend(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.moving()
	check, why := f.service.precheck(t.Context(), f.job)
	require.Empty(t, why)
	require.True(t, check.Capacity.Allowed)
	f.claim()
	f.groups.values[5].RequirePrivacySet = true
	f.service.executeJob(t.Context(), f.job)
	require.Equal(t, []int64{9, 5, 9, 5}, f.groups.reads)
	require.NotEmpty(t, f.store.reason)
	require.Nil(t, f.store.decision)
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
	require.False(t, f.cache.held.Load())
}

func TestCandyContinuousRunner(t *testing.T) {
	for _, scenario := range []string{"scheduled", "pause", "pause_shared", "pause_isolated", "group", "move", "move_retest", "group_pause", "lost_fleet"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			switch scenario {
			case "group", "move", "move_retest", "group_pause":
				f.grouped()
			}
			switch scenario {
			case "scheduled":
				f.job.Config.FailureAction = "none"
			case "pause", "group_pause", "pause_shared", "pause_isolated", "lost_fleet":
				f.paused()
				if scenario == "pause_shared" {
					f.job.RunMode, f.service.mode = "shared", "shared"
				}
				if scenario == "pause_isolated" {
					f.job.RunMode, f.service.mode = "isolated", "isolated"
				}
			case "move", "move_retest":
				f.job.Config.FailureAction, f.job.Config.TargetGroupID = "move", 5
				if scenario == "move_retest" {
					f.job.ActionID, f.job.Origin = 21, candy.EvidenceRetest
					f.accounts.account.GroupIDs = []int64{5, 50}
				}
			}
			if continuousPausedRetest(f.job) {
				plain, err := f.s.Options(t.Context(), f.job.AccountID, f.job.AdminID)
				require.NoError(t, err)
				require.Equal(t, "account_unavailable", plain.UnavailableReason)
			}
			c, why := f.service.precheck(t.Context(), f.job)
			require.Empty(t, why)
			require.True(t, c.Capacity.Allowed)
			require.Equal(t, f.job.UpstreamModel, c.Capacity.UpstreamModel)
			require.Zero(t, f.sent)
			require.False(t, f.cache.held.Load())
			f.claim()
			if scenario == "lost_fleet" {
				f.guard.ready = false
			}
			f.service.guard.refreshWake = make(chan struct{}, 1)
			require.True(t, f.service.executeJob(t.Context(), f.job))
			require.Equal(t, f.guard.ready && f.job.Config.FailureAction != "none", len(f.service.guard.refreshWake) == 1)
			require.True(t, f.store.completed)
			require.Empty(t, f.store.reason)
			require.Equal(t, 1, f.sent)
			require.False(t, f.cache.held.Load())
			require.NotNil(t, f.store.decision)
			require.Equal(t, f.guard.ready, f.store.decision.GuardReady)
			require.Equal(t, f.guard.ready, f.store.decision.Capacity.Allowed)
			require.Equal(t, !continuousPausedRetest(f.job), f.accounts.account.Schedulable)
			if scenario == "lost_fleet" {
				require.Equal(t, 2, f.store.checks)
			} else {
				require.Equal(t, 3, f.store.checks)
			}
		})
	}
}

func TestCandyContinuousRunnerQuestionModes(t *testing.T) {
	for _, mode := range []string{"fixed", "random"} {
		for _, scenario := range []string{"scheduled", "pause_retest", "move_retest"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				f := newContinuousRunnerFixture(t)
				f.job.Config.Mode, f.db.plan.Mode = mode, mode
				switch scenario {
				case "pause_retest":
					f.paused()
				case "move_retest":
					f.moving()
					f.job.ActionID, f.job.Origin = 21, candy.EvidenceRetest
					f.accounts.account.GroupIDs = []int64{5, 50}
				}
				// The first six bytes produce the reserved fixed table. A
				// random patrol must draw again without making a second call.
				source := bytes.NewReader([]byte{4, 6, 5, 4, 3, 1, 0, 1, 2, 3, 4, 5})
				f.s.random = source
				_, why := f.service.precheck(t.Context(), f.job)
				require.Empty(t, why)
				f.claim()
				f.service.executeJob(t.Context(), f.job)
				require.Empty(t, f.store.reason)
				require.Equal(t, 1, f.sent)
				require.Len(t, f.db.plan.Rounds, 1)
				q := f.db.plan.Rounds[0]
				require.Equal(t, mode, q.Kind)
				want := candy.Fixed()
				if mode == "random" {
					want = candy.Numbers{3, 4, 5, 6, 7, 8}
				} else {
					require.Equal(t, 12, source.Len())
					require.Equal(t, "correct", q.Status)
				}
				require.Equal(t, want, q.Numbers)
				require.Equal(t, candy.Prompt(want), q.Prompt)
				require.NotEmpty(t, candy.VerifiedContinuousTable(q, f.job.UpstreamModel, f.job.Config.Effort))
			})
		}
	}
}

func TestCandyContinuousRunnerDispatchEffort(t *testing.T) {
	const model = "gpt-6.3-astra"
	for _, tc := range []struct {
		effort, echo, mode string
		retest             bool
	}{
		{"low", "low", "random", false},
		{"medium", "medium", "fixed", false},
		{"high", "high", "fixed", true},
		{"xhigh", "xhigh", "random", true},
		{"max", "max", "fixed", true},
		{"high", "medium", "fixed", true},
	} {
		t.Run(tc.effort+"/"+tc.echo, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.job.Config.Model, f.job.UpstreamModel = model, model
			f.db.plan.Model, f.db.plan.UpstreamModel = model, model
			f.job.Config.Effort, f.db.plan.Effort = tc.effort, tc.effort
			f.job.Config.Mode, f.db.plan.Mode = tc.mode, tc.mode
			if tc.retest {
				f.paused()
			}
			tester := candyProbeService()
			tester.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				f.sent++
				var wire struct {
					Model     string
					Reasoning struct{ Effort string }
				}
				require.NoError(t, json.NewDecoder(req.Body).Decode(&wire))
				require.Equal(t, model, wire.Model)
				require.Equal(t, tc.effort, wire.Reasoning.Effort)
				return newJSONResponse(http.StatusOK, fmt.Sprintf(
					`{"model":%q,"reasoning":{"effort":%q},"status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":"FINAL_ANSWER: 21"}]}]}`,
					model, tc.echo)), nil
			}}
			f.s.caller = tester
			_, why := f.service.precheck(t.Context(), f.job)
			require.Empty(t, why)
			f.claim()
			require.True(t, f.service.executeJob(t.Context(), f.job))
			require.Equal(t, 1, f.sent)
			require.EqualValues(t, 1, f.db.arms.Load())
			require.EqualValues(t, 1, f.db.marks.Load())
			require.False(t, f.cache.held.Load())
			require.Len(t, f.db.plan.Rounds, 1)
			q := f.db.plan.Rounds[0]
			if tc.echo != tc.effort {
				require.Equal(t, "failed", q.Status)
				require.Equal(t, "effort_mismatch", q.ErrorCode)
				require.Empty(t, q.Output)
				require.Nil(t, q.Answer)
				require.Nil(t, f.store.decision)
				return
			}
			require.Empty(t, f.store.reason)
			require.Equal(t, tc.effort, q.Effort)
			require.NotEmpty(t, candy.VerifiedContinuousTable(q, model, tc.effort))
		})
	}
}

func TestCandyContinuousQuestionExclusionDoesNotChangeOtherDraws(t *testing.T) {
	for _, planned := range []int{1, 2} {
		f := newEvaluationFixture(t)
		f.db.plan.Mode, f.db.plan.Planned = "random", planned
		f.s.random = bytes.NewReader([]byte{4, 6, 5, 4, 3, 1})
		q, err := f.s.question(&f.db.plan, 1, false)
		require.NoError(t, err)
		require.Equal(t, "random", q.Kind)
		require.Equal(t, candy.Fixed(), q.Numbers)
	}
}

func TestCandyContinuousRunnerRejectsChangedReportBeforeDispatch(t *testing.T) {
	for _, change := range []func(*candy.Report){
		func(r *candy.Report) { r.Mode = "random" },
		func(r *candy.Report) { r.Mode = "mixed" },
		func(r *candy.Report) { r.Planned = 2 },
		func(r *candy.Report) { r.Effort = "high" },
		func(r *candy.Report) { r.Effort = "" },
		func(r *candy.Report) { r.Effort = "ultra" },
	} {
		f := newContinuousRunnerFixture(t)
		f.job.Config.Mode, f.db.plan.Mode = "fixed", "fixed"
		f.claim()
		change(&f.db.plan)
		f.service.executeJob(t.Context(), f.job)
		require.NotEmpty(t, f.store.reason)
		require.Nil(t, f.store.decision)
		require.Zero(t, f.db.claims.Load())
		require.Zero(t, f.sent)
	}
}

func TestCandyContinuousRunnerScopeAndAvailability(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*continuousRunnerFixture)
	}{
		{"no live store", "guard_unavailable", func(f *continuousRunnerFixture) { f.service.store = &monitorResponseFixture{} }},
		{"manual stop", "account_unavailable", func(f *continuousRunnerFixture) { f.accounts.account.Schedulable = false }},
		{"manual restore", "account_unavailable", func(f *continuousRunnerFixture) { f.paused(); f.accounts.account.Schedulable = true }},
		{"cooldown during retest", "account_unavailable", func(f *continuousRunnerFixture) {
			f.paused()
			future := time.Now().Add(time.Hour)
			f.accounts.account.RateLimitResetAt = &future
		}},
		{"quota during retest", "account_unavailable", func(f *continuousRunnerFixture) {
			f.paused()
			f.accounts.account.Extra["quota_limit"] = 1
			f.accounts.account.Extra["quota_used"] = 1
		}},
		{"revoked admin", "account_unavailable", func(f *continuousRunnerFixture) { f.users.role = RoleUser }},
		{"wrong scope", "invalid_scope", func(f *continuousRunnerFixture) { f.job.Config.AccountIDs = []int64{1234} }},
		{"mixed questions", "invalid_scope", func(f *continuousRunnerFixture) { f.job.Config.Mode = "mixed" }},
		{"unknown effort", "invalid_scope", func(f *continuousRunnerFixture) { f.job.Config.Effort = "ultra" }},
		{"unsupported effort", "unsupported_effort", func(f *continuousRunnerFixture) { f.job.Config.Effort = "max" }},
		{"wrong origin", "invalid_scope", func(f *continuousRunnerFixture) { f.paused(); f.job.Origin = candy.EvidenceScheduled }},
		{"unknown model", "unsupported_model", func(f *continuousRunnerFixture) { f.job.Config.Model = "other-model" }},
		{"blocked source model", "unsupported_model", func(f *continuousRunnerFixture) {
			f.grouped()
			f.group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"gpt-6-*"}}
		}},
		{"wrong source group", "membership_changed", func(f *continuousRunnerFixture) { f.grouped(); f.accounts.account.GroupIDs = []int64{50} }},
		{"move from shared mode", "unsupported_mode", func(f *continuousRunnerFixture) {
			f.grouped()
			f.job.Config.FailureAction = "move"
			f.job.Config.TargetGroupID = 6
			f.service.mode, f.job.RunMode = "shared", "shared"
		}},
		{"too few slots", "insufficient_concurrency", func(f *continuousRunnerFixture) { f.accounts.account.Concurrency = 1 }},
		{"load factor", "account_busy", func(f *continuousRunnerFixture) { one := 1; f.accounts.account.LoadFactor = &one }},
		{"spare slot", "account_busy", func(f *continuousRunnerFixture) { f.cache.busy = 2 }},
		{"probe overlap", "account_busy", func(f *continuousRunnerFixture) { f.probe.busy = true }},
		{"membership changed", "membership_changed", func(f *continuousRunnerFixture) { f.store.err = candy.ErrConflict }},
		{"stale snapshot", "guard_unavailable", func(f *continuousRunnerFixture) {
			f.store.mutate = func(c *CandyMonitorCheck) { c.Capacity.CheckedAt = time.Now().Add(-time.Minute) }
		}},
		{"wrong account generation", "membership_changed", func(f *continuousRunnerFixture) {
			f.store.mutate = func(c *CandyMonitorCheck) { c.AccountGeneration++ }
		}},
		{"unrelated group", "membership_changed", func(f *continuousRunnerFixture) {
			f.store.mutate = func(c *CandyMonitorCheck) { c.Capacity.GroupIDs = []int64{400} }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			tc.change(f)
			c, why := f.service.precheck(t.Context(), f.job)
			require.Equal(t, tc.reason, why)
			require.False(t, c.Capacity.Allowed)
			require.Zero(t, f.db.arms.Load())
			require.Zero(t, f.sent)
			require.False(t, f.cache.held.Load())
		})
	}
}

func TestCandyContinuousRunnerRevokedBeforeSend(t *testing.T) {
	for _, scenario := range []string{"manual_restore", "limit", "held_generation", "model_changed", "probe_started"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.paused()
			check, why := f.service.precheck(t.Context(), f.job)
			require.Empty(t, why)
			require.True(t, check.Capacity.Allowed)
			f.claim()
			switch scenario {
			case "manual_restore":
				f.db.afterArm = func() { f.accounts.account.Schedulable = true }
			case "limit":
				f.db.afterArm = func() { future := time.Now().Add(time.Hour); f.accounts.account.RateLimitResetAt = &future }
			case "held_generation":
				f.store.mutate = func(c *CandyMonitorCheck) { c.AccountGeneration++ }
			case "model_changed":
				f.job.UpstreamModel = "gpt-5.5"
			case "probe_started":
				f.probe.busy = true
			}
			f.service.executeJob(t.Context(), f.job)
			require.True(t, f.store.completed)
			require.NotEmpty(t, f.store.reason)
			require.Nil(t, f.store.decision)
			require.Zero(t, f.sent)
			require.False(t, f.cache.held.Load())
			if scenario == "manual_restore" || scenario == "limit" {
				require.EqualValues(t, 1, f.db.arms.Load())
			} else {
				require.Zero(t, f.db.arms.Load())
			}
		})
	}
}

func TestCandyContinuousRunnerDispatchRechecksBusinessLoad(t *testing.T) {
	for _, tc := range []struct {
		name        string
		concurrency int
		afterArm    int
		wantCalls   int
	}{
		{"half occupied", 6, 3, 1},
		{"above half", 6, 4, 0},
		{"half effective load", 8, 3, 1},
		{"above half effective load", 8, 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.accounts.account.Concurrency = tc.concurrency
			if tc.concurrency > 6 {
				limit := 6
				f.accounts.account.LoadFactor = &limit
			}
			f.cache.busy = 3
			f.claim()
			// The dispatch transaction may have waited for a writer.
			// A fourth business request leaves one effective slot free,
			// but exceeds the admission threshold even after crediting
			// the slot that this patrol already holds.
			f.db.afterArm = func() { f.cache.busy = tc.afterArm }
			require.True(t, f.service.executeJob(t.Context(), f.job))
			require.True(t, f.store.completed)
			require.EqualValues(t, 1, f.db.arms.Load())
			require.Equal(t, tc.wantCalls, f.sent)
			require.EqualValues(t, tc.wantCalls, f.db.marks.Load())
			require.False(t, f.cache.held.Load())
			if tc.wantCalls == 0 {
				require.NotEmpty(t, f.store.reason)
				require.Nil(t, f.store.decision)
			} else {
				require.Empty(t, f.store.reason)
				require.NotNil(t, f.store.decision)
			}
		})
	}
}

func TestCandyContinuousRunnerPausePermit(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.paused()
	f.claim()
	ctx := candy.WithMonitorRun(t.Context(), f.job.ID)
	ctx = context.WithValue(ctx, monitorPermitKey{}, monitorPermit{token: f.job.Token})
	plain, err := f.s.evaluationAccount(ctx, f.key)
	require.NoError(t, err)
	require.False(t, plain.Schedulable)
	scoped := withCandyPauseRetest(ctx, f.job)
	target, err := f.s.evaluationAccount(scoped, f.key)
	require.NoError(t, err)
	require.True(t, target.Schedulable)
	require.False(t, f.accounts.account.Schedulable)
	same, err := f.s.Options(scoped, f.job.AccountID, f.job.AdminID)
	require.NoError(t, err)
	require.Equal(t, "account_unavailable", same.UnavailableReason)
	for _, other := range []context.Context{
		candy.WithMonitorRun(scoped, 4),
		context.WithValue(scoped, monitorPermitKey{}, monitorPermit{token: "new"}),
	} {
		_, err = f.s.evaluationAccount(other, f.key)
		require.ErrorIs(t, err, candy.ErrUnavailable)
	}
	otherKey := f.key
	otherKey.ID = "different-report"
	_, err = f.s.evaluationAccount(scoped, otherKey)
	require.ErrorIs(t, err, candy.ErrUnavailable)
	otherKey = f.key
	otherKey.AdminID++
	_, err = f.s.evaluationAccount(scoped, otherKey)
	require.ErrorIs(t, err, candy.ErrUnavailable)
	for _, change := range []func(*CandyMonitorJob){
		func(j *CandyMonitorJob) { j.ActionID = 0 },
		func(j *CandyMonitorJob) { j.Origin = candy.EvidenceScheduled },
		func(j *CandyMonitorJob) { j.Config.FailureAction = "move" },
		func(j *CandyMonitorJob) { j.Config.IntervalSeconds = 0 },
		func(j *CandyMonitorJob) { j.Token = "" },
	} {
		job := f.job
		change(&job)
		plain, err = f.s.evaluationAccount(withCandyPauseRetest(ctx, job), f.key)
		require.NoError(t, err)
		require.False(t, plain.Schedulable)
	}
	require.False(t, f.accounts.account.Schedulable)
}

func TestCandyContinuousRunnerModelBinding(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.job.Config.Model = "gpt-6.1-sol"
	f.accounts.account.Credentials["model_mapping"] = map[string]any{"gpt-6.1-sol": "gpt-5.4"}
	f.job.UpstreamModel = f.job.Config.Model
	c, why := f.service.precheck(t.Context(), f.job)
	require.Empty(t, why)
	require.Equal(t, "gpt-5.4", c.Capacity.UpstreamModel)
	f.claim()
	_, why = f.service.continuousCheck(t.Context(), f.job, continuousDecide)
	require.Equal(t, "config_changed", why)
	f.job.UpstreamModel = c.Capacity.UpstreamModel
	bound, why := f.service.continuousCheck(t.Context(), f.job, continuousDecide)
	require.Empty(t, why)
	require.True(t, bound.Capacity.Allowed)
	_, why = f.service.continuousCheck(t.Context(), f.job, continuousHeld)
	require.Equal(t, "invalid_scope", why)
	ctx := context.WithValue(candy.WithMonitorRun(t.Context(), f.job.ID), monitorPermitKey{}, monitorPermit{token: f.job.Token})
	_, why = f.service.continuousCheck(ctx, f.job, continuousHeld)
	require.Equal(t, "account_busy", why, "no visible slot occupancy")
}

func TestCandyContinuousRunnerScanCadence(t *testing.T) {
	start := time.Now()
	var c candyScanCadence
	require.True(t, c.due(start))
	c.observe(start, []CandyMonitorJob{{Config: candy.MonitorConfig{IntervalSeconds: 120}}})
	require.False(t, c.due(start.Add(time.Second/4)))
	require.False(t, c.due(start.Add(3*time.Second/4)))
	require.True(t, c.due(start.Add(time.Second)))
	c.observe(start.Add(time.Second), []CandyMonitorJob{{Config: candy.MonitorConfig{IntervalSeconds: 1}}})
	for i := 5; i <= 12; i++ {
		require.True(t, c.due(start.Add(time.Duration(i)*time.Second/4)))
	}
	require.False(t, c.due(start.Add(13*time.Second/4)))
}

func TestCandyContinuousMovedRetestWaitsForSpareSlot(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	f.job.Config.FailureAction, f.job.Config.TargetGroupID = "move", 5
	f.job.ActionID, f.job.Origin = 21, candy.EvidenceRetest
	f.accounts.account.GroupIDs = []int64{5, 50}
	f.accounts.account.Concurrency = 2
	f.cache.busy = 1
	c, why := f.service.precheck(t.Context(), f.job)
	require.Equal(t, "account_busy", why)
	require.False(t, c.Capacity.Allowed)
	require.Zero(t, f.sent)
	require.False(t, f.cache.held.Load())
	f.cache.busy = 0
	f.job.Reason = "cluster_busy"
	c, why = f.service.precheck(t.Context(), f.job)
	require.Empty(t, why)
	require.True(t, c.Capacity.Allowed)
	require.Zero(t, f.sent)
}

type continuousDispatchVersionStore struct {
	*continuousRunnerStore
	checked bool
}

func (s *continuousDispatchVersionStore) Heartbeat(ctx context.Context, _ CandyMonitorJob, _ bool) error {
	c := CandyMonitorDispatchCapacity(ctx)
	if !c.Allowed {
		return nil
	}
	// The final gate must receive the same versions that were checked
	// under the dispatch lock, even when the destination ID sorts first.
	s.checked = slices.Equal(c.GroupIDs, []int64{5, 9}) && c.GroupGenerations[5] == 6 && c.GroupGenerations[9] == 10
	return candy.ErrCancelled
}

func TestCandyContinuousRunnerDispatchPinsGroupVersions(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.moving()
	f.claim()
	store := &continuousDispatchVersionStore{continuousRunnerStore: f.store}
	f.service.store = store
	f.service.executeJob(t.Context(), f.job)
	require.EqualValues(t, 1, f.db.arms.Load())
	require.True(t, store.checked)
	require.Zero(t, f.sent)
	require.Zero(t, f.db.marks.Load())
	require.NotEmpty(t, f.store.reason)
	require.Nil(t, f.store.decision)
	require.False(t, f.cache.held.Load())
}
