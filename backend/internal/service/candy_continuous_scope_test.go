//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousPreviewAccountTypeChangedAfterSnapshot(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	a := &f.accounts.account
	f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a}}
	source := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Site: candy.MonitorSettings{Version: 9, AsOf: time.Now()}, Members: 1,
		Checks: []CandyMonitorCheck{{AccountID: a.ID}},
	}}
	f.service.store = source
	for _, tc := range []struct {
		accountType, mode string
		manual            bool
		reason            string
	}{
		{"", "", false, ""},
		{AccountTypeAPIKey, "next_pass", false, ""},
		{AccountTypeOAuth, "three_passes", false, "membership_changed"},
		{AccountTypeOAuth, "manual", true, "manual_override"},
	} {
		source.snapshot.ManualOverrideIDs = nil
		if tc.manual {
			source.snapshot.ManualOverrideIDs = []int64{a.ID}
		}
		cmd := candy.MonitorCommand{Op: "preview", Start: true, Config: f.job.Config}
		cmd.Config.AccountType, cmd.Config.RecoveryMode = tc.accountType, tc.mode
		plan, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, cmd.Config, plan.Config)
		require.NotNil(t, plan.Preview)
		require.Equal(t, cmd.Config, plan.Preview.Config)
		require.Len(t, plan.Preview.Targets, 1)
		row := plan.Preview.Targets[0]
		require.Equal(t, tc.reason, row.Reason)
		require.Equal(t, tc.reason == "", row.Eligible)
		require.Equal(t, row.Eligible, row.NextDue != nil)
		if !row.Eligible {
			require.Empty(t, row.UpstreamModel)
			require.Zero(t, plan.Preview.Eligible)
			require.Zero(t, plan.Preview.Available24h)
		}
	}
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
}

func TestCandyContinuousRunnerRechecksAccountType(t *testing.T) {
	for _, scenario := range []string{"scheduled", "paused_retest", "moved_retest"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			switch scenario {
			case "paused_retest":
				f.grouped()
				f.paused()
			case "moved_retest":
				f.moving()
				f.job.ActionID, f.job.Origin = 21, candy.EvidenceRetest
				f.accounts.account.GroupIDs = []int64{f.job.Config.TargetGroupID, 50}
			default:
				f.grouped()
			}
			f.job.Config.AccountType = AccountTypeAPIKey
			f.job.Config.RecoveryMode = "next_pass"
			check, why := f.service.precheck(t.Context(), f.job)
			require.Empty(t, why)
			require.True(t, check.Capacity.Allowed)
			// Simulate a change after membership was looked up. The same group
			// bindings no longer establish that this account is in scope.
			f.accounts.account.Type = AccountTypeOAuth
			check, why = f.service.precheck(t.Context(), f.job)
			require.Equal(t, "membership_changed", why)
			require.False(t, check.Capacity.Allowed)
			f.claim()
			ctx := candy.WithMonitorRun(t.Context(), f.job.ID)
			ctx = context.WithValue(ctx, monitorPermitKey{}, monitorPermit{token: f.job.Token})
			for _, phase := range []continuousPhase{continuousHeld, continuousDecide} {
				check, why = f.service.continuousCheck(ctx, f.job, phase)
				require.Equal(t, "membership_changed", why)
				require.False(t, check.Capacity.Allowed)
			}
			require.Zero(t, f.sent)
			require.Zero(t, f.db.arms.Load())
			require.False(t, f.cache.held.Load())
		})
	}
}
