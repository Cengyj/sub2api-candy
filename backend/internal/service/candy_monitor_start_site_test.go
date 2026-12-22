//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type legacySiteStartStore struct {
	CandyMonitorStore
	policy   candy.MonitorPolicy
	snapshot CandyMonitorSnapshot
	preview  *CandyMonitorPlan
	applied  *CandyMonitorPlan
}

func (s *legacySiteStartStore) Read(_ context.Context, _ int64, cmd candy.MonitorCommand) (any, error) {
	if cmd.Op != "policy" || cmd.ID != s.policy.ID {
		return nil, candy.ErrNotFound
	}
	return &s.policy, nil
}

func (s *legacySiteStartStore) Snapshot(context.Context, int64, []int64, int64) (CandyMonitorSnapshot, error) {
	return s.snapshot, nil
}

func (s *legacySiteStartStore) Preview(_ context.Context, _ int64, plan CandyMonitorPlan) (string, time.Time, error) {
	s.preview = &plan
	return "preview", s.snapshot.Site.AsOf.Add(5 * time.Minute), nil
}

func (s *legacySiteStartStore) Replay(context.Context, int64, candy.MonitorCommand) (int64, bool, error) {
	return 0, false, nil
}

func (s *legacySiteStartStore) Apply(_ context.Context, _ int64, cmd candy.MonitorCommand, plan CandyMonitorPlan) (int64, error) {
	s.applied = &plan
	return cmd.ID, nil
}

func newLegacySiteStartFixture() (*CandyMonitorService, *legacySiteStartStore) {
	store := &legacySiteStartStore{
		policy: candy.MonitorPolicy{ID: 35, Version: 2, State: "draft", Config: candy.MonitorConfig{
			Name: "legacy", AccountIDs: []int64{1}, GroupID: 10, Model: "gpt-5.4", Effort: "medium",
			Mode: "random", Rounds: 2, IntervalMinutes: 360, WindowMinutes: 10, Timezone: "UTC",
			EndHour: 24, DailyBudget: 8, DurationDays: 7, AcceptUnknownCost: true,
		}},
		snapshot: CandyMonitorSnapshot{
			Site:   candy.MonitorSettings{Version: 7, AsOf: time.Now().UTC()},
			Checks: []CandyMonitorCheck{{AccountID: 1, Bound: true}},
			Limits: candy.ScheduleLimits{SiteBudget: 100, AccountBudget: 10, Concurrency: 1},
		},
	}
	f := newCapacityTestFixture()
	return &CandyMonitorService{
		store: store, mode: "standard", capacity: f.guard,
		guard: &CandyMonitorGuard{store: &candyGuardFakeStore{ready: true}, deployment: CandyGuardInstance{Attested: true, Replicas: 1}},
		eval:  &CandyEvaluationService{accounts: capacityTestAccounts{all: f.accounts}, caller: candyProbeService()},
	}, store
}

func TestCandyMonitorLegacyStartSitePreviewAndEnable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		version int64
	}{
		{"closed without consent", false, 0},
		{"open without consent", true, 0},
		{"closed with consent", false, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := newLegacySiteStartFixture()
			s.controlWake = make(chan struct{}, 1)
			store.snapshot.Site.Enabled = tc.enabled
			cmd := candy.MonitorCommand{Op: "preview", ID: 35, Version: 2, Config: store.policy.Config, StartSiteVersion: tc.version}
			got, err := s.Execute(t.Context(), 12, cmd)
			require.NoError(t, err)
			out := got.(*candy.MonitorPreview)
			require.Equal(t, int64(7), out.SiteVersion)
			require.Equal(t, cmd.Config, out.Config)
			require.Equal(t, 1, out.Eligible)
			require.Positive(t, out.Estimated7d)
			require.Contains(t, out.Warnings, "unknown_cost")
			if tc.enabled {
				require.NotContains(t, out.Warnings, "disabled")
			} else {
				require.Contains(t, out.Warnings, "disabled")
			}
			require.Nil(t, store.applied)
			require.Empty(t, s.controlWake, "a preview must not wake the scheduler")
			cmd.Op, cmd.Config, cmd.OperationID, cmd.PreviewID = "enable", candy.MonitorConfig{}, "op", out.PreviewID
			if !tc.enabled && tc.version == 0 {
				// The transaction rejects a disabled site without consent.
				// Neither plan can authorize that transition.
				plan, err := s.plan(t.Context(), 12, cmd)
				require.NoError(t, err)
				require.False(t, store.preview.Start)
				require.False(t, plan.Start)
				return
			}
			_, err = s.Execute(t.Context(), 12, cmd)
			require.NoError(t, err)
			require.Equal(t, tc.version > 0, len(s.controlWake) == 1, "only a committed start needs an immediate refresh")
			for _, p := range []*CandyMonitorPlan{store.preview, store.applied} {
				require.NotNil(t, p)
				require.Equal(t, tc.version > 0, p.Start)
				require.Equal(t, out.SiteVersion, p.SiteVersion)
				require.Equal(t, cmd.ID, p.PolicyID)
				require.Equal(t, cmd.Version, p.Version)
				require.Equal(t, store.policy.Config, p.Config)
			}
		})
	}
}

func TestCandyMonitorLegacyStartSiteRequiresFreshDisabledSnapshot(t *testing.T) {
	for _, change := range []func(*legacySiteStartStore){
		func(store *legacySiteStartStore) { store.snapshot.Site.Enabled = true },
		func(store *legacySiteStartStore) { store.snapshot.Site.Version++ },
		func(store *legacySiteStartStore) { store.policy.Version++ },
		func(store *legacySiteStartStore) { store.policy.Config.IntervalSeconds = 120 },
		func(store *legacySiteStartStore) { store.snapshot.Checks[0].Bound = false },
	} {
		s, store := newLegacySiteStartFixture()
		cmd := candy.MonitorCommand{Op: "preview", ID: 35, Version: 2, Config: store.policy.Config, StartSiteVersion: 7}
		change(store)
		_, err := s.Execute(t.Context(), 12, cmd)
		require.ErrorIs(t, err, candy.ErrConflict)
		require.Nil(t, store.preview)
		cmd.Op, cmd.Config, cmd.OperationID, cmd.PreviewID = "enable", candy.MonitorConfig{}, "op", "preview"
		_, err = s.Execute(t.Context(), 12, cmd)
		require.ErrorIs(t, err, candy.ErrConflict)
		require.Nil(t, store.applied)
	}
}

func TestCandyMonitorLegacyStartSiteRejectsUnrelatedCommands(t *testing.T) {
	// Reject malformed requests before a read, replay lookup or mutation.
	s := &CandyMonitorService{}
	for _, op := range []string{"settings", "policies", "save-policy", "update-settings", "pause", "arm-removal", "restore", "emergency-stop"} {
		cmd := candy.MonitorCommand{Op: op, ID: 35, Version: 2, StartSiteVersion: 7, OperationID: "op"}
		_, err := s.Execute(t.Context(), 12, cmd)
		require.ErrorIs(t, err, candy.ErrInvalid, op)
	}
	for _, change := range []func(*candy.MonitorCommand){
		func(c *candy.MonitorCommand) { c.StartSiteVersion = -1 },
		func(c *candy.MonitorCommand) { c.StartSiteVersion = 1 << 53 },
		func(c *candy.MonitorCommand) { c.ID = 0 },
		func(c *candy.MonitorCommand) { c.Version = 0 },
		func(c *candy.MonitorCommand) { c.PolicySchema = 2 },
		func(c *candy.MonitorCommand) { c.Start = true },
		func(c *candy.MonitorCommand) { c.Config.IntervalSeconds = 120 },
	} {
		cmd := candy.MonitorCommand{Op: "preview", ID: 35, Version: 2, StartSiteVersion: 7}
		change(&cmd)
		_, err := s.plan(t.Context(), 12, cmd)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
}

type planProbeFixture struct {
	CandyProbeStore
	owners []string
}

func (p planProbeFixture) MonitorPlanOwners(context.Context) []string { return p.owners }

type planSlotFixture struct {
	*capacityTestFixture
	reads int
}

func (f *planSlotFixture) CandyMonitorCapacity(context.Context, int64, int) (int, bool, error) {
	return 0, false, nil // No probe heartbeat when the site is off.
}

func (f *planSlotFixture) CandyMonitorPlanCapacity(_ context.Context, _ int64, limit int, owners []string) (int, bool, error) {
	f.reads++
	return limit, len(owners) == 2, nil
}

func TestCandyMonitorStoppedPlanIsLocalAndReadOnly(t *testing.T) {
	s, store := newLegacySiteStartFixture()
	cache := &planSlotFixture{capacityTestFixture: newCapacityTestFixture()}
	s.capacity.slots = NewConcurrencyService(cache)
	s.probes = NewCandyMonitorProbes(planProbeFixture{owners: []string{"a", "b"}})
	defer s.probes.Stop()
	s.capacity.tests.SetCandyMonitorProbes(s.probes)
	cmd := candy.MonitorCommand{Op: "preview", ID: 35, Version: 2, Config: store.policy.Config, StartSiteVersion: 7}
	preflight := func(eligible int) {
		t.Helper()
		plan, err := s.plan(t.Context(), 12, cmd)
		require.NoError(t, err)
		require.Equal(t, eligible, plan.Preview.Eligible)
		require.False(t, plan.Checks[0].Capacity.Allowed)
		require.Nil(t, s.capacity.planOwners)
		require.False(t, s.enabled.Load())
		require.False(t, s.probes.enabled)
	}
	done := s.probes.begin(1)
	preflight(0)
	require.Zero(t, cache.reads)
	done()
	s.probes.quarantinePending = true
	preflight(1)
	require.True(t, s.probes.quarantinePending)
	require.False(t, s.probes.locallyReady(1))
	require.Equal(t, 1, cache.reads)
	store.snapshot.Site.Enabled = true
	cmd.StartSiteVersion = 0
	preflight(0)
	require.Equal(t, 1, cache.reads)
	store.snapshot.Site.Enabled = false
	s.probes.store = planProbeFixture{}
	_, err := s.plan(t.Context(), 12, cmd)
	require.ErrorIs(t, err, candy.ErrConflict)
}
