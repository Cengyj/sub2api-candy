//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type capacityTestAccounts struct {
	AccountRepository
	all map[int64]*Account
}

func (v capacityTestAccounts) GetByID(_ context.Context, id int64) (*Account, error) {
	return v.all[id], nil
}

func (v capacityTestAccounts) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		out = append(out, v.all[id])
	}
	slices.Reverse(out)
	return out, nil
}

type capacityTestGroups struct {
	GroupRepository
	group *Group
	ids   []int64
}

func (v *capacityTestGroups) GetByIDLite(context.Context, int64) (*Group, error) { return v.group, nil }
func (v *capacityTestGroups) GetAccountIDsByGroupIDs(context.Context, []int64) ([]int64, error) {
	return v.ids, nil
}

type capacityTestFixture struct {
	ConcurrencyCache
	CandyMonitorSlotCache
	guard         *CandyMonitorCapacityGuard
	groups        *capacityTestGroups
	accounts      map[int64]*Account
	snapshot      CandyMonitorCapacitySnapshot
	scope         int64
	busy          map[int64]int
	err           error
	afterSnapshot func()
}

func (f *capacityTestFixture) CandyMonitorCapacity(_ context.Context, id int64, limit int) (int, bool, error) {
	return limit - f.busy[id], f.busy[id] >= 0, nil
}
func (f *capacityTestFixture) CandyMonitorCapacitySnapshot(_ context.Context, gid int64, ids []int64) (CandyMonitorCapacitySnapshot, error) {
	f.scope = gid
	s := f.snapshot
	if s.AccountGenerations == nil {
		s.AccountGenerations = make(map[int64]int64)
		for _, id := range ids {
			s.AccountGenerations[id] = id + 1
		}
	}
	if s.OAuthRowVersions == nil {
		s.OAuthRowVersions = make(map[int64]string)
		for _, id := range ids {
			if f.accounts[id].IsOpenAIOAuth() {
				s.OAuthRowVersions[id] = fmt.Sprintf("unit-row-%d", id)
			}
		}
	}
	if s.GroupGenerations == nil {
		s.GroupGenerations = make(map[int64]int64)
		if gid > 0 {
			s.GroupGenerations[gid] = gid + 1
		}
		for _, id := range ids {
			for _, group := range f.accounts[id].GroupIDs {
				s.GroupGenerations[group] = group + 1
			}
		}
	}
	if f.afterSnapshot != nil {
		f.afterSnapshot()
	}
	return s, f.err
}
func (f *capacityTestFixture) check(t *testing.T, purpose string) CandyMonitorCapacityResult {
	t.Helper()
	return f.guard.Check(t.Context(), 10, 1, "gpt-5.4", "medium", purpose)
}
func newCapacityTestFixture() *capacityTestFixture {
	makeGroup := func(id int64) *Group {
		return &Group{ID: id, Hydrated: true, Status: StatusActive, Platform: PlatformOpenAI, SubscriptionType: SubscriptionTypeStandard}
	}
	source, other := makeGroup(10), makeGroup(12)
	f := &capacityTestFixture{
		groups:   &capacityTestGroups{group: source, ids: []int64{3, 1, 2}},
		accounts: map[int64]*Account{},
		snapshot: CandyMonitorCapacitySnapshot{AsOf: time.Now(), Dedicated: true, RecentHealthy: true, DependenciesClear: true},
		busy:     map[int64]int{},
	}
	for id := int64(1); id <= 3; id++ {
		a := candyProbeAccount()
		a.ID = id
		a.Credentials["api_key"] = fmt.Sprintf("unit-placeholder-%d", id)
		a.Credentials["base_url"] = fmt.Sprintf("https://relay-%d.test/v1", id)
		a.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.4", "gpt-5.5": "gpt-5.5"}
		a.Extra["openai_compact_mode"] = OpenAICompactModeForceOn
		a.GroupIDs = []int64{source.ID}
		a.AccountGroups = []AccountGroup{{GroupID: source.ID, AccountID: id, Group: source, Priority: 19}}
		if id == 1 {
			a.GroupIDs = append(a.GroupIDs, other.ID)
			a.AccountGroups = append(a.AccountGroups, AccountGroup{GroupID: other.ID, AccountID: id, Group: other, Priority: 81})
		}
		f.accounts[id] = a
	}
	f.guard = NewCandyMonitorCapacityGuard(capacityTestAccounts{all: f.accounts}, f.groups, candyProbeService(),
		NewConcurrencyService(f), &config.Config{RunMode: config.RunModeStandard, Ops: config.OpsConfig{Enabled: true}}, f)
	return f
}

func TestCandyMonitorCapacityJointCoverage(t *testing.T) {
	f := newCapacityTestFixture()
	result := f.check(t, "remove")
	require.True(t, result.Allowed, result.Reason)
	require.Equal(t, []int64{1, 2, 3}, result.AccountIDs)
	require.Equal(t, []int64{10, 12}, result.GroupIDs)
	require.Equal(t, []int64{12}, result.RemainingGroupIDs)
	require.Equal(t, map[int64]int64{1: 2, 2: 3, 3: 4}, result.AccountGenerations)
	require.Equal(t, map[int64]int64{10: 11, 12: 13}, result.GroupGenerations)
	require.Equal(t, 2, result.ModelCount)
	require.Equal(t, 2, result.Alternatives)
	require.Equal(t, 4, result.FreeSlots)
	require.Equal(t, 81, f.accounts[1].AccountGroups[1].Priority)
	require.False(t, f.accounts[1].modelMappingCacheReady)
	require.Equal(t, []int64{3, 1, 2}, f.groups.ids)

	f.snapshot.Dedicated = false
	require.Equal(t, "capacity_unverified", f.check(t, "remove").Reason)
	f.snapshot.HistoryComplete = true
	require.Equal(t, "shared_upstream", f.check(t, "remove").Reason)
	for id, a := range f.accounts {
		a.Credentials["organization_id"] = fmt.Sprintf("quota-owner-%d", id)
	}
	f.snapshot.PeakSlots = 4
	result = f.check(t, "remove")
	require.Equal(t, 5, result.RequiredSlots)
	require.Equal(t, "capacity_unverified", result.Reason)
	f.snapshot.PeakSlots = 3
	require.Equal(t, "capacity_unverified", f.check(t, "observe").Reason)
	f.snapshot.OtherGroupsIdle = true
	require.True(t, f.check(t, "observe").Allowed)
	require.True(t, f.check(t, "remove").Allowed)
	f.busy[3] = 1
	result = f.check(t, "remove")
	require.Equal(t, 3, result.FreeSlots)
	require.Equal(t, "capacity_unverified", result.Reason)
}

func TestCandyMonitorCapacityProtectsDependencies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*capacityTestFixture)
	}{
		{"simple shared", func(f *capacityTestFixture) { f.guard.cfg.RunMode = config.RunModeSimple }},
		{"simple isolated", func(f *capacityTestFixture) {
			f.guard.cfg.RunMode = config.RunModeSimple
			f.guard.cfg.SimpleMode.GroupIsolation = true
		}},
		{"membership mismatch", func(f *capacityTestFixture) { f.groups.ids = []int64{2, 3} }},
		{"duplicate roster", func(f *capacityTestFixture) { f.groups.ids = []int64{1, 2, 3, 3} }},
		{"missing account generation", func(f *capacityTestFixture) { f.snapshot.AccountGenerations = map[int64]int64{1: 1, 3: 3} }},
		{"missing retained generation", func(f *capacityTestFixture) { f.snapshot.GroupGenerations = map[int64]int64{10: 1} }},
		{"changed group generation set", func(f *capacityTestFixture) { f.snapshot.GroupGenerations = map[int64]int64{10: 1, 13: 2} }},
		{"changed roster", func(f *capacityTestFixture) { f.afterSnapshot = func() { f.groups.ids = []int64{1, 2, 4} } }},
		{"inactive retained", func(f *capacityTestFixture) { f.accounts[1].AccountGroups[1].Group.Status = "disabled" }},
		{"missing retained", func(f *capacityTestFixture) { f.accounts[1].AccountGroups[1].Group = nil }},
		{"composite", func(f *capacityTestFixture) { f.groups.group.Platform = PlatformComposite }},
		{"fallback", func(f *capacityTestFixture) { f.groups.group.FallbackGroupID = &f.accounts[3].ID }},
		{"pinned", func(f *capacityTestFixture) { f.groups.group.CodexModelsManifestConfig.AccountIDs = []int64{1} }},
		{"forced route", func(f *capacityTestFixture) { f.groups.group.ModelRoutingEnabled = true }},
		{"live", func(f *capacityTestFixture) { f.groups.group.AllowLive = true }},
		{"other origin depends on G", func(f *capacityTestFixture) { f.snapshot.DependenciesClear = false }},
		{"missing stats", func(f *capacityTestFixture) { f.err = errors.New("do not copy private message") }},
		{"stale", func(f *capacityTestFixture) { f.snapshot.AsOf = time.Now().Add(-time.Minute) }},
		{"upstream errors", func(f *capacityTestFixture) { f.snapshot.RecentHealthy = false }},
		{"target single slot", func(f *capacityTestFixture) { f.accounts[1].Concurrency = 1 }},
		{"target unlimited", func(f *capacityTestFixture) { f.accounts[1].Concurrency = 0 }},
		{"target effective limit", func(f *capacityTestFixture) { limit := 1; f.accounts[1].LoadFactor = &limit }},
		{"target queued", func(f *capacityTestFixture) { f.busy[1] = -1 }},
		{"candidate busy", func(f *capacityTestFixture) { f.busy[2] = 2 }},
		{"candidate queued", func(f *capacityTestFixture) { f.busy[2] = -1 }},
		{"privacy", func(f *capacityTestFixture) {
			f.groups.group.RequirePrivacySet = true
			f.accounts[1].Extra["privacy_mode"] = PrivacyModeTrainingOff
		}},
		{"quota", func(f *capacityTestFixture) {
			f.accounts[3].Extra["quota_limit"] = 1
			f.accounts[3].Extra["quota_used"] = 1
		}},
		{"overload", func(f *capacityTestFixture) {
			future := time.Now().Add(time.Hour)
			f.accounts[2].OverloadUntil = &future
		}},
		{"model cooldown", func(f *capacityTestFixture) {
			f.accounts[2].Extra[modelRateLimitsKey] = map[string]any{"gpt-5.5": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}
		}},
		{"proxy", func(f *capacityTestFixture) { f.accounts[1].ProxyID = &f.accounts[3].ID }},
		{"non-global quota", func(f *capacityTestFixture) { f.accounts[2].QuotaDimension = QuotaDimensionSpark }},
		{"shadow", func(f *capacityTestFixture) { f.accounts[2].ParentAccountID = &f.accounts[1].ID }},
		{"same quota owner", func(f *capacityTestFixture) {
			f.accounts[1].Credentials["organization_id"] = "owner-a"
			f.accounts[2].Extra["workspace_id"] = "Owner-A"
		}},
		{"shared credentials", func(f *capacityTestFixture) {
			f.accounts[3].Credentials["api_key"] = f.accounts[1].Credentials["api_key"]
		}},
		{"shared domain", func(f *capacityTestFixture) {
			f.accounts[2].Credentials["base_url"] = "https://sub.relay-3.test:8040/other"
		}},
		{"compact loss", func(f *capacityTestFixture) { f.accounts[3].Extra["openai_compact_mode"] = OpenAICompactModeForceOff }},
		{"no responses proof", func(f *capacityTestFixture) { delete(f.accounts[2].Extra, "openai_responses_supported") }},
		{"model loss", func(f *capacityTestFixture) {
			f.accounts[3].Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.4"}
		}},
		{"embedding loss", func(f *capacityTestFixture) {
			f.accounts[3].Credentials["openai_capabilities"] = []any{"chat_completions"}
		}},
		{"wildcard", func(f *capacityTestFixture) {
			f.accounts[1].Credentials["model_mapping"] = map[string]any{"*": "gpt-5.4"}
		}},
		{"cost difference", func(f *capacityTestFixture) { rate := 1.2; f.accounts[2].RateMultiplier = &rate }},
		{"privacy downgrade", func(f *capacityTestFixture) { f.accounts[1].Extra["privacy_mode"] = PrivacyModeTrainingOff }},
		{"pool retries", func(f *capacityTestFixture) { f.accounts[2].Credentials["pool_mode"] = true }},
		{"custom error policy", func(f *capacityTestFixture) { f.accounts[1].Credentials["custom_error_codes_enabled"] = true }},
		{"force HTTP", func(f *capacityTestFixture) { f.accounts[2].Extra["openai_ws_force_http"] = true }},
		{"store recovery", func(f *capacityTestFixture) { f.accounts[2].Extra["openai_ws_allow_store_recovery"] = true }},
		{"web search", func(f *capacityTestFixture) { f.accounts[2].Extra[featureKeyWebSearchEmulation] = WebSearchModeEnabled }},
		{"tool stripping", func(f *capacityTestFixture) {
			f.accounts[2].Extra[featureKeyCodexImageGenerationExplicitToolPolicy] = "strip"
		}},
		{"tool injection", func(f *capacityTestFixture) { f.accounts[2].Extra[featureKeyCodexImageGenerationBridge] = true }},
		{"ws loss", func(f *capacityTestFixture) {
			f.guard.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			f.guard.cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
			f.accounts[2].Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeOff
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCapacityTestFixture()
			tc.change(f)
			got := f.check(t, "remove")
			require.False(t, got.Allowed)
			require.NotEmpty(t, got.Reason)
			require.NotContains(t, got.Reason, "private")
		})
	}
}

func TestCandyMonitorCapacityObserveAndRetest(t *testing.T) {
	f := newCapacityTestFixture()
	a := f.accounts[1]
	f.groups.ids = []int64{1}
	a.GroupIDs = a.GroupIDs[:1]
	a.AccountGroups = a.AccountGroups[:1]
	require.Equal(t, "last_group", f.check(t, "remove").Reason)
	require.True(t, f.check(t, "observe").Allowed)
	f.guard.cfg.RunMode = config.RunModeSimple
	require.True(t, f.check(t, "observe").Allowed)
	require.Zero(t, f.scope)
	f.snapshot.Dedicated = false
	require.False(t, f.check(t, "observe").Allowed)
	f = newCapacityTestFixture()
	require.Equal(t, "membership_changed", f.check(t, "retest").Reason)
	f.groups.ids = []int64{2, 3}
	f.accounts[1].GroupIDs = f.accounts[1].GroupIDs[1:]
	f.accounts[1].AccountGroups = f.accounts[1].AccountGroups[1:]
	retest := f.check(t, "retest")
	require.True(t, retest.Allowed)
	require.True(t, retest.RequireOtherGroupsIdle)
	restore := f.check(t, "restore")
	require.True(t, restore.Allowed)
	require.False(t, restore.RequireOtherGroupsIdle)
	require.Equal(t, map[int64]int64{1: 2, 2: 3, 3: 4}, restore.AccountGenerations)
	require.Equal(t, map[int64]int64{10: 11, 12: 13}, restore.GroupGenerations)
	f.afterSnapshot = func() { f.groups.ids = []int64{1, 2, 3} }
	require.Equal(t, "membership_changed", f.check(t, "restore").Reason)
	require.False(t, f.check(t, "unknown").Allowed)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.False(t, f.guard.Check(ctx, 10, 1, "gpt-5.4", "medium", "remove").Allowed)
}

func TestCandyMonitorCapacityObservationStillNeedsFullHeadroom(t *testing.T) {
	f := newCapacityTestFixture()
	f.snapshot.Dedicated = false
	f.snapshot.OtherGroupsIdle = true
	f.snapshot.HistoryComplete = true
	f.snapshot.PeakSlots = 1
	for id, a := range f.accounts {
		a.Credentials["organization_id"] = fmt.Sprintf("pool-%d", id)
	}
	f.groups.ids = []int64{1, 2}
	require.Equal(t, "insufficient_alternatives", f.check(t, "remove").Reason)
	require.True(t, f.check(t, "observe").Allowed)
	f.busy[2] = 1
	require.Equal(t, "capacity_unverified", f.check(t, "observe").Reason)
	f.busy[2] = 0
	f.accounts[1].GroupIDs = []int64{10}
	f.accounts[1].AccountGroups = f.accounts[1].AccountGroups[:1]
	require.True(t, f.guard.Check(t.Context(), 0, 1, "gpt-5.4", "medium", "observe").Allowed)
	require.Equal(t, int64(10), f.scope)
	require.Equal(t, "group_required", f.guard.Check(t.Context(), 0, 1, "gpt-5.4", "medium", "remove").Reason)
	require.Equal(t, "last_group", f.check(t, "remove").Reason)
}

func TestCandyMonitorCapacityHeldOnlyCreditsTargetSlot(t *testing.T) {
	f := newCapacityTestFixture()
	held := func(purpose string) CandyMonitorCapacityResult {
		return f.guard.CheckHeld(t.Context(), 10, 1, "gpt-5.4", "medium", purpose)
	}
	a := f.accounts[1]
	a.Concurrency = 2
	require.True(t, f.check(t, "observe").Allowed)
	require.Equal(t, "account_busy", held("observe").Reason) // no visible reservation
	f.busy[1] = 1
	require.Equal(t, "account_busy", f.check(t, "observe").Reason)
	require.True(t, held("observe").Allowed)
	require.Equal(t, 1, f.busy[1])
	for _, busy := range []int{-1, 2, 3} {
		f.busy[1] = busy
		require.Equal(t, "account_busy", held("observe").Reason)
	}
	a.Concurrency = 3
	f.busy[1] = 2
	require.True(t, held("observe").Allowed)
	limit := 2
	a.LoadFactor = &limit
	require.Equal(t, "account_busy", held("observe").Reason)
	f.busy[1] = 1
	f.groups.ids = []int64{2, 3}
	a.GroupIDs = a.GroupIDs[1:]
	a.AccountGroups = a.AccountGroups[1:]
	require.True(t, held("retest").Allowed)
	f.snapshot.RecentHealthy = false
	require.Equal(t, "capacity_unverified", held("retest").Reason)
}

func TestCandyMonitorCapacityHeldRechecksMutualAlternatives(t *testing.T) {
	f := newCapacityTestFixture()
	f.snapshot.Dedicated = false
	f.snapshot.OtherGroupsIdle = true
	f.snapshot.HistoryComplete = true
	f.snapshot.PeakSlots = 1
	f.groups.ids = []int64{1, 2}
	f.accounts[1].GroupIDs = []int64{10}
	f.accounts[1].AccountGroups = f.accounts[1].AccountGroups[:1]
	for _, id := range f.groups.ids {
		f.accounts[id].Credentials["organization_id"] = fmt.Sprintf("pool-%d", id)
	}
	for _, id := range f.groups.ids {
		start := f.guard.Check(t.Context(), 10, id, "gpt-5.4", "medium", "observe")
		require.True(t, start.Allowed, start.Reason)
		require.Equal(t, 2, start.FreeSlots)
	}
	held := func(id int64) CandyMonitorCapacityResult {
		return f.guard.CheckHeld(t.Context(), 10, id, "gpt-5.4", "medium", "observe")
	}
	f.busy[1] = 1
	require.True(t, held(1).Allowed)
	f.busy[2] = 1
	for _, id := range f.groups.ids {
		result := held(id)
		require.False(t, result.Allowed)
		require.Equal(t, "capacity_unverified", result.Reason)
		require.Equal(t, 2, result.RequiredSlots)
		require.Equal(t, 1, result.FreeSlots)
	}
}

func TestCandyMonitorCapacityOAuthClientRestrictions(t *testing.T) {
	f := newCapacityTestFixture()
	now := time.Now()
	for id, a := range f.accounts {
		a.Type = AccountTypeOAuth
		a.Credentials = map[string]any{
			"access_token":       fmt.Sprintf("unit-oauth-%d", id),
			"chatgpt_account_id": fmt.Sprintf("unit-tenant-%d", id),
			"expires_at":         now.Add(time.Hour).Format(time.RFC3339),
			"model_mapping":      map[string]any{"gpt-5.4": "gpt-5.4"},
			"plan_type":          "plus",
		}
		a.Extra[CodexVideoReadBridgeExtraKey] = false
		a.Extra["codex_usage_updated_at"] = now.Format(time.RFC3339)
		for _, window := range []string{"5h", "7d"} {
			a.Extra["codex_"+window+"_used_percent"] = 10.0
			a.Extra["codex_"+window+"_reset_at"] = now.Add(time.Hour).Format(time.RFC3339)
		}
	}
	control := f.check(t, "remove")
	require.True(t, control.Allowed, control.Reason)
	require.Len(t, control.OAuthRowVersions, 3)
	f.snapshot.OAuthRowVersions = map[int64]string{1: "row-a"}
	require.Equal(t, "membership_changed", f.check(t, "remove").Reason)
	f.snapshot.OAuthRowVersions = nil
	for _, id := range []int64{1, 2} {
		a := f.accounts[id]
		a.Extra["codex_cli_only"] = true
		a.Extra["codex_cli_only_allow_app_server"] = true
		require.Equal(t, "unsupported_dependency", f.check(t, "remove").Reason)
		if id == 1 {
			require.Equal(t, "unsupported_dependency", f.check(t, "observe").Reason)
		}
		delete(a.Extra, "codex_cli_only")
	}
	other := f.accounts[2]
	for _, key := range []string{"openai_responses_flatten_namespaces", "codex_request_compression"} {
		other.Extra[key] = true
		require.Equal(t, "unsupported_dependency", f.check(t, "remove").Reason)
		delete(other.Extra, key)
	}
	other.Credentials["chatgpt_account_is_fedramp"] = true
	require.Equal(t, "unsupported_dependency", f.check(t, "remove").Reason)
	delete(other.Credentials, "chatgpt_account_is_fedramp")
	other.Credentials["plan_type"] = "free"
	require.Equal(t, "unsupported_dependency", f.check(t, "remove").Reason)
}

func TestCandyMonitorCapacityNeedsBusinessTelemetry(t *testing.T) {
	f := newCapacityTestFixture()
	f.guard.cfg.Ops.Enabled = false
	// A dedicated pool has no production samples to collect.
	require.True(t, f.check(t, "observe").Allowed)
	require.True(t, f.check(t, "remove").Allowed)
	f.snapshot.Dedicated = false
	f.snapshot.HistoryComplete = true
	f.snapshot.OtherGroupsIdle = true
	f.snapshot.PeakSlots = 1
	for id, a := range f.accounts {
		a.Credentials["organization_id"] = fmt.Sprintf("owner-%d", id)
	}
	for _, purpose := range []string{"observe", "remove"} {
		check := f.check(t, purpose)
		require.False(t, check.OpsEnabled)
		require.Equal(t, "capacity_unverified", check.Reason)
	}
	f.guard.cfg.Ops.Enabled = true
	require.True(t, f.check(t, "remove").Allowed)
	f.snapshot.RecentHealthy = false
	require.Equal(t, "capacity_unverified", f.check(t, "observe").Reason)
	require.Equal(t, "capacity_unverified", f.check(t, "remove").Reason)
	f.snapshot.RecentHealthy = true
	f.groups.ids = []int64{2, 3}
	f.accounts[1].GroupIDs = f.accounts[1].GroupIDs[1:]
	f.accounts[1].AccountGroups = f.accounts[1].AccountGroups[1:]
	require.True(t, f.check(t, "restore").Allowed)
	f.guard.cfg.Ops.Enabled = false
	require.Equal(t, "capacity_unverified", f.check(t, "retest").Reason)
	require.Equal(t, "capacity_unverified", f.check(t, "restore").Reason)
}
