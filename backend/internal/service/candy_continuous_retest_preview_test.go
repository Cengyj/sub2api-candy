//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousPreviewRetestsOutsideScope(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.moving()
	f.service.store = &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{RetestTargets: 2, RetestsOutsideScope: 2}}
	cmd := candy.MonitorCommand{Op: "preview", ID: f.job.PolicyID, Version: f.job.Version, Config: f.job.Config, Start: true}
	plan, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
	require.NoError(t, err)
	out := plan.Preview
	require.Zero(t, out.Members)
	require.Empty(t, out.Targets)
	require.Empty(t, plan.Checks)
	require.Empty(t, plan.Config.AccountIDs)
	require.Equal(t, 2, out.RetestTargets)
	require.Equal(t, 2, out.RetestsOutsideScope)
	require.Equal(t, 2*720, out.Planned24h)
	require.Equal(t, 2*5040, out.Estimated7d)
	require.Zero(t, out.Available24h)
	require.Zero(t, f.sent)
}

func TestCandyContinuousPreviewRetestsOwnPauseOnly(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	f.paused()
	a, b := &f.accounts.account, candyProbeAccount()
	b.ID, b.GroupIDs, b.Schedulable = a.ID+1, []int64{f.group.ID}, false
	f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a, b.ID: b}}
	p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Site: candy.MonitorSettings{AsOf: time.Now()}, Members: 2, RetestTargets: 1,
		Checks: []CandyMonitorCheck{{AccountID: a.ID}, {AccountID: b.ID}}, PausedRetestIDs: []int64{a.ID},
	}}
	f.service.store = p
	cmd := candy.MonitorCommand{Op: "preview", ID: f.job.PolicyID, Version: f.job.Version, Config: f.job.Config, Start: true}
	plan, err := f.service.plan(t.Context(), f.job.AdminID, cmd)
	require.NoError(t, err)
	out := plan.Preview
	require.Equal(t, 2, out.Members)
	require.Equal(t, 1, out.RetestTargets)
	require.Zero(t, out.RetestsOutsideScope)
	require.Equal(t, 2*720, out.Planned24h)
	require.Equal(t, 2*5040, out.Estimated7d)
	require.Equal(t, 1, out.Eligible)
	require.Equal(t, 720, out.Available24h)
	require.Len(t, out.Targets, 2)
	require.NotNil(t, out.Targets[0].NextDue)
	require.False(t, out.Targets[1].Eligible)
	require.Nil(t, out.Targets[1].NextDue)
	require.False(t, a.Schedulable)
	require.False(t, b.Schedulable)
	p.snapshot.ManualOverrideIDs = []int64{a.ID}
	plan, err = f.service.plan(t.Context(), f.job.AdminID, cmd)
	require.NoError(t, err)
	require.Zero(t, plan.Preview.Available24h)
	require.Equal(t, "manual_override", plan.Preview.Targets[0].Reason)
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
}
