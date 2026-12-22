//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type continuousPreviewFixture struct {
	CandyMonitorStore
	snapshot CandyMonitorSnapshot
	count    int
}

func (f *continuousPreviewFixture) ContinuousScope(_ context.Context, _ int64, _ candy.MonitorCommand) (CandyMonitorSnapshot, error) {
	f.count++
	return f.snapshot, nil
}

type previewQuotaRepo struct {
	candyPolicyRepo
	reads int
}

func (r *previewQuotaRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	r.reads++
	return r.candyPolicyRepo.GetMultiple(ctx, keys)
}

func TestCandyContinuousPreviewQuotaPerRequest(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	tester := f.s.caller.(*AccountTestService)
	repo := &previewQuotaRepo{}
	tester.settingService.settingRepo = repo
	p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Site: candy.MonitorSettings{AsOf: time.Now(), Version: 9}, Members: 100,
	}}
	f.service.store = p
	accounts := make(map[int64]*Account)
	for id := int64(1); id <= 100; id++ {
		a := candyProbeAccount()
		a.ID, a.GroupIDs = id, []int64{f.group.ID}
		accounts[id] = a
		p.snapshot.Checks = append(p.snapshot.Checks, CandyMonitorCheck{AccountID: id})
	}
	f.s.accounts = capacityTestAccounts{all: accounts}
	accounts[1].Extra["codex_5h_used_percent"] = 60.0
	accounts[1].Extra["codex_5h_reset_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
	accounts[2].Extra["codex_7d_used_percent"] = 80.0
	accounts[3].Extra["codex_7d_used_percent"] = 80.0
	accounts[3].Extra["auto_pause_7d_threshold"] = 0.9
	ctx := t.Context()
	cmd := candy.MonitorCommand{Op: "preview", Start: true, Config: f.job.Config}
	preview := func(wantEligible int) {
		t.Helper()
		before := repo.reads
		plan, err := f.service.plan(ctx, f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, before+1, repo.reads)
		require.Len(t, plan.Preview.Targets, 100)
		require.Equal(t, wantEligible, plan.Preview.Eligible)
		for i, row := range plan.Preview.Targets {
			eligible := i >= 100-wantEligible
			require.Equal(t, eligible, row.Eligible, "account %d", row.AccountID)
			require.Equal(t, eligible, row.NextDue != nil)
			if !eligible {
				require.Equal(t, "account_unavailable", row.Reason)
			}
		}
	}
	repo.values = map[string]string{
		SettingKeyAccountSchedulingThresholds: `{"openai":60}`,
		SettingKeyOpsAdvancedSettings:         `{"openai_account_quota_auto_pause":{"default_threshold_7d":0.75}}`,
	}
	preview(98)
	repo.values = nil
	preview(100)
	repo.err = errors.New("unavailable")
	preview(0)
	repo.err = nil
	for _, key := range []string{SettingKeyAccountSchedulingThresholds, SettingKeyOpsAdvancedSettings} {
		repo.values = map[string]string{key: "invalid"}
		preview(0)
	}
	repo.values = nil
	preview(100)

	// A successful preview cannot authorize the next scheduled run.
	f.service.store = f.store
	before := repo.reads
	repo.err = errors.New("unavailable")
	_, why := f.service.precheck(ctx, f.job)
	require.Equal(t, "account_unavailable", why)
	require.Equal(t, before+1, repo.reads)
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
}

func TestCandyContinuousPreviewQuotaChecksLiveState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := candyProbeService()
		repo := &previewQuotaRepo{}
		s.settingService.settingRepo = repo
		options := candyPreviewOptions(ctx, s, "gpt-5.4")
		a := candyProbeAccount()
		require.Zero(t, repo.reads)
		a.Extra["codex_5h_used_percent"] = 100.0
		a.Extra["codex_5h_reset_at"] = time.Now().Add(time.Minute).Format(time.RFC3339)
		require.Equal(t, "account_unavailable", options(a).UnavailableReason)
		time.Sleep(2 * time.Minute)
		require.Empty(t, options(a).Check("gpt-5.4", "medium"))
		s.openaiGatewayService.BlockAccountScheduling(a, time.Now().Add(time.Minute), "test")
		require.Equal(t, "account_unavailable", options(a).UnavailableReason)
		s.openaiGatewayService.ClearAccountSchedulingBlock(a.ID)
		require.Equal(t, 1, repo.reads)

		// Neither the manual options nor the dispatch check may inherit the preview.
		repo.err = errors.New("unavailable")
		require.Equal(t, "account_unavailable", s.CandyOptions(ctx, a).UnavailableReason)
		got, err := s.CallCandy(ctx, a, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()),
			func() error {
				t.Fatal("unexpected dispatch")
				return nil
			}, func() { t.Fatal("unexpected receipt") })
		require.NoError(t, err)
		require.Equal(t, "account_unavailable", got.ErrorCode)
		require.Equal(t, 3, repo.reads)
	})
}

func TestCandyContinuousPreviewLocalOnly(t *testing.T) {
	for _, test := range []string{"live", "fixed", "empty", "explicit", "unsupported-model", "single-slot", "low-limit", "group-model", "privacy", "oauth", "offline", "off"} {
		t.Run(test, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.grouped()
			a := &f.accounts.account
			p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{Site: candy.MonitorSettings{AsOf: time.Now(), Version: 9}, Members: 127,
				Checks: []CandyMonitorCheck{{AccountID: a.ID}}}}
			f.service.store = p
			f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a}}
			c := candy.MonitorCommand{Op: "preview", Start: true, Config: f.job.Config}
			want := ""
			switch test {
			case "fixed":
				c.Config.Mode = "fixed"
			case "empty":
				p.snapshot.Members = 0
				p.snapshot.Checks = nil
			case "explicit":
				p.snapshot.Members = 1
				c.Config.AccountIDs = []int64{a.ID}
				c.Config.GroupID = 0
			case "unsupported-model":
				c.Config.Model = "other-model"
				want = "unsupported_model"
			case "single-slot":
				a.Concurrency = 1
				want = "insufficient_concurrency"
			case "low-limit":
				one := 1
				a.LoadFactor = &one
				want = "insufficient_concurrency"
			case "group-model":
				f.group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"other-model"}}
				want = "unsupported_model"
			case "privacy":
				f.group.RequirePrivacySet = true
				want = "unsupported_account"
			case "oauth":
				f.group.RequireOAuthOnly = true
				want = "unsupported_account"
			case "offline":
				f.guard.ready = false
			case "off":
				c.Start = false
			}
			plan, err := f.service.plan(t.Context(), f.job.AdminID, c)
			require.NoError(t, err)
			require.Equal(t, c.Start, plan.Start)
			require.Equal(t, c.Config, plan.Config)
			require.Equal(t, int64(9), plan.SiteVersion)
			out := plan.Preview
			require.NotNil(t, out)
			require.Equal(t, c.Config, out.Config)
			require.Equal(t, plan.SiteVersion, out.SiteVersion)
			require.Equal(t, p.snapshot.Members, out.Members)
			require.Equal(t, 720*out.Members, out.Planned24h)
			require.Equal(t, 5040*out.Members, out.Estimated7d)
			require.Contains(t, out.Warnings, "unknown_cost")
			if test == "offline" {
				require.Contains(t, out.Warnings, "fleet_unconfirmed")
			} else {
				require.NotContains(t, out.Warnings, "fleet_unconfirmed")
			}
			require.NotNil(t, out.Targets)
			require.Len(t, out.Targets, len(p.snapshot.Checks))
			if test != "empty" {
				row := out.Targets[0]
				require.Equal(t, want, row.Reason)
				require.Equal(t, want == "", row.Eligible)
				require.Equal(t, want == "" && c.Start, row.NextDue != nil)
			}
			require.Zero(t, f.sent)
			require.Equal(t, 1, p.count)
		})
	}
}

func TestCandyContinuousPreviewManualOverride(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	a, b := &f.accounts.account, candyProbeAccount()
	a.Name = "manual"
	b.ID, b.GroupIDs = a.ID+1, []int64{f.group.ID}
	f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a, b.ID: b}}
	p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Site: candy.MonitorSettings{AsOf: time.Now(), Version: 9}, Members: 2,
		Checks:            []CandyMonitorCheck{{AccountID: a.ID}, {AccountID: b.ID}},
		ManualOverrideIDs: []int64{a.ID},
	}}
	f.service.store = p
	for _, start := range []bool{false, true} {
		cmd := candy.MonitorCommand{Op: "preview", ID: f.job.PolicyID, Version: f.job.Version, Config: f.job.Config, Start: start}
		plan, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, p.snapshot.Checks, plan.Checks)
		out := plan.Preview
		require.Equal(t, 2, out.Members)
		require.Equal(t, 2*720, out.Planned24h)
		require.Equal(t, 2*5040, out.Estimated7d)
		require.Equal(t, 1, out.Eligible)
		require.Equal(t, 720, out.Available24h)
		require.Len(t, out.Targets, 2)
		require.Equal(t, a.Name, out.Targets[0].Name)
		require.Equal(t, "manual_override", out.Targets[0].Reason)
		require.False(t, out.Targets[0].Eligible)
		require.Nil(t, out.Targets[0].NextDue)
		require.True(t, out.Targets[1].Eligible)
		require.Equal(t, start, out.Targets[1].NextDue != nil)
	}
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
}

func TestCandyContinuousPreviewRejectsInvalidGrant(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	p := &continuousPreviewFixture{}
	f.service.store = p
	f.grouped()
	for _, mode := range []string{"shared", "isolated"} {
		f.service.mode = mode
		cmd := candy.MonitorCommand{Op: "preview", Config: f.job.Config}
		cmd.Config.FailureAction = "move"
		cmd.Config.TargetGroupID = 72
		_, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
	for _, bad := range []func(*candy.MonitorCommand){
		func(c *candy.MonitorCommand) { c.ID = 1 }, func(c *candy.MonitorCommand) { c.Version = 1 },
		func(c *candy.MonitorCommand) { c.Config.AccountIDs = []int64{1} },
		func(c *candy.MonitorCommand) { c.Config.FailureThreshold = 0 },
		func(c *candy.MonitorCommand) { c.Config.Effort = "ultra" },
		func(c *candy.MonitorCommand) { c.Config.Effort = "HIGH" },
		func(c *candy.MonitorCommand) { c.Config.Effort = "" },
		func(c *candy.MonitorCommand) { c.Config.Mode = "mixed" },
		func(c *candy.MonitorCommand) { c.Config.Mode, c.Config.Rounds = "fixed", 2 },
		func(c *candy.MonitorCommand) { c.Config.IntervalSeconds = -1; c.Start = true },
	} {
		c := candy.MonitorCommand{Op: "save-policy", Config: f.job.Config}
		bad(&c)
		_, err := f.service.plan(t.Context(), f.job.AdminID, c)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
	require.Zero(t, p.count)
	require.Zero(t, f.sent)
}

func TestCandyContinuousPreviewMoveDestination(t *testing.T) {
	for _, scenario := range []string{"different_models", "privacy", "oauth", "missing", "inactive", "other_platform", "empty_missing"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.moving()
			a := &f.accounts.account
			b := candyProbeAccount()
			b.ID = a.ID + 1
			b.GroupIDs = []int64{f.group.ID}
			b.Extra["privacy_mode"] = PrivacyModeTrainingOff
			f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a, b.ID: b}}
			p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
				Site: candy.MonitorSettings{AsOf: time.Now(), Version: 9}, Members: 2,
				Checks: []CandyMonitorCheck{{AccountID: a.ID}, {AccountID: b.ID}},
			}}
			f.service.store = p
			target := f.groups.values[f.job.Config.TargetGroupID]
			target.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"different-model"}}
			want := []string{"", ""}
			switch scenario {
			case "privacy":
				target.RequirePrivacySet = true
				want[0] = "target_requires_privacy"
			case "oauth":
				target.RequireOAuthOnly = true
				want = []string{"target_requires_oauth", "target_requires_oauth"}
			case "missing", "empty_missing":
				delete(f.groups.values, target.ID)
				if scenario == "empty_missing" {
					p.snapshot.Checks = nil
					p.snapshot.Members = 0
				}
				want = nil
			case "inactive":
				target.Status = "disabled"
				want = nil
			case "other_platform":
				target.Platform = PlatformAnthropic
				want = nil
			}
			cmd := candy.MonitorCommand{Op: "preview", Start: true, Config: f.job.Config}
			plan, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
			require.Equal(t, []int64{9, 5}, f.groups.reads, "one lookup per endpoint regardless of member count")
			require.Zero(t, f.sent)
			require.Zero(t, f.db.arms.Load())
			if want == nil {
				require.ErrorIs(t, err, candy.ErrConflict)
				return
			}
			require.NoError(t, err)
			require.Len(t, plan.Preview.Targets, len(want))
			eligible := 0
			for i, why := range want {
				row := plan.Preview.Targets[i]
				require.Equal(t, p.snapshot.Checks[i].AccountID, row.AccountID)
				require.Equal(t, why, row.Reason)
				require.Equal(t, why == "", row.Eligible)
				require.Equal(t, why == "", row.NextDue != nil)
				if row.Eligible {
					eligible++
				}
			}
			require.Equal(t, eligible, plan.Preview.Eligible)
			require.Equal(t, eligible*720, plan.Preview.Available24h)
		})
	}
}

type candyControlStartStore struct {
	*continuousPreviewFixture
	fail bool
}

func (s *candyControlStartStore) Replay(context.Context, int64, candy.MonitorCommand) (int64, bool, error) {
	return 0, false, nil
}

func (s *candyControlStartStore) Apply(context.Context, int64, candy.MonitorCommand, CandyMonitorPlan) (int64, error) {
	if s.fail {
		return 0, candy.ErrConflict
	}
	return 35, nil
}

func (s *candyControlStartStore) Read(context.Context, int64, candy.MonitorCommand) (any, error) {
	return &candy.MonitorPolicy{ID: 35}, nil
}

func TestCandyContinuousControlRefreshAfterSuccessfulActivation(t *testing.T) {
	for _, scenario := range []string{"disabled", "failed", "observe", "enable"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.service.store = &candyControlStartStore{continuousPreviewFixture: &continuousPreviewFixture{}, fail: scenario == "failed"}
			f.service.guard.refreshWake = make(chan struct{}, 1)
			cmd := candy.MonitorCommand{Op: "save-policy", OperationID: "op", Start: scenario != "disabled", Config: f.job.Config}
			if scenario == "observe" {
				cmd.Config.FailureAction = "none"
			}
			_, err := f.service.Execute(t.Context(), f.job.AdminID, cmd)
			if scenario == "failed" {
				require.ErrorIs(t, err, candy.ErrConflict)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, scenario == "enable", len(f.service.guard.refreshWake) == 1)
		})
	}
}
