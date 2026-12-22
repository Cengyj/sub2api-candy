//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type candyOptionsAccounts struct {
	capacityTestAccounts
	batches int
}

func (a *candyOptionsAccounts) GetByIDs(ctx context.Context, ids []int64) ([]*Account, error) {
	a.batches++
	return a.capacityTestAccounts.GetByIDs(ctx, ids)
}

func TestCandyContinuousOptionsBatchMatchesPreview(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.grouped()
	const model = candy.ContinuousDefaultModel
	cmd := candy.MonitorCommand{Op: "options", ID: 7, Version: 2, PolicySchema: 2, Config: f.job.Config}
	cmd.Config.Model, cmd.Config.AccountType = model, AccountTypeAPIKey
	p := &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Members: 127, ManualOverrideIDs: []int64{5}, PausedRetestIDs: []int64{6},
	}}
	f.service.store = p
	repo := &previewQuotaRepo{}
	f.s.caller.(*AccountTestService).settingService.settingRepo = repo
	accounts := make(map[int64]*Account)
	for id := int64(1); id <= 11; id++ {
		p.snapshot.Checks = append(p.snapshot.Checks, CandyMonitorCheck{AccountID: id})
		a := candyProbeAccount()
		a.ID, a.GroupIDs = id, []int64{f.group.ID}
		accounts[id] = a
	}
	batch := &candyOptionsAccounts{capacityTestAccounts: capacityTestAccounts{all: accounts}}
	f.s.accounts = batch
	accounts[2].Credentials["model_mapping"] = map[string]any{model: "gpt-5.4"}
	accounts[3].SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
		Models: map[string]UpstreamModelMetadata{model: {SupportedReasoningLevels: []string{"high", "max"}}},
	})
	accounts[4].Credentials["model_mapping"] = map[string]any{model: "gpt-5.4"}
	accounts[4].Concurrency = 1
	accounts[6].Schedulable = false // this policy's paused retest is available
	accounts[7].Schedulable = false
	accounts[8].Type = AccountTypeOAuth
	accounts[9].Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.4"}
	delete(accounts, 10)
	accounts[11].GroupIDs = []int64{f.group.ID + 1} // left after the scope snapshot
	want := &candyContinuousOptions{
		Model: model, Members: 127, Sampled: 11, Available: 4,
		Efforts: map[string]int{"low": 3, "medium": 3, "high": 4, "xhigh": 3, "max": 3},
	}
	ctx := t.Context()
	for _, effort := range []string{"max", "medium", "high", "low", "xhigh"} {
		cmd.Config.Effort = effort
		before := p.count
		got, err := f.service.Execute(ctx, f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.Equal(t, before+1, p.count)
		require.Equal(t, p.count, batch.batches)
		require.Equal(t, p.count, repo.reads)
		require.Len(t, f.groups.reads, p.count)
		require.False(t, accounts[6].Schedulable)

		preview := cmd
		preview.Op = "preview"
		plan, err := f.service.plan(ctx, f.job.AdminID, preview)
		require.NoError(t, err)
		require.Equal(t, want.Efforts[effort], plan.Preview.Eligible)
		require.Equal(t, "membership_changed", plan.Preview.Targets[10].Reason)
		row := plan.Preview.Targets[3]
		require.Equal(t, "gpt-5.4", row.UpstreamModel)
		if effort == "max" {
			require.Equal(t, "unsupported_effort", row.Reason)
		} else {
			require.Equal(t, "insufficient_concurrency", row.Reason)
		}
	}
	require.Zero(t, f.sent)
	require.Zero(t, f.db.arms.Load())
}

func TestCandyContinuousOptionsEmptyAndBlocked(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	f.moving()
	cmd := candy.MonitorCommand{Op: "options", Config: f.job.Config}
	a := &f.accounts.account
	p := &continuousPreviewFixture{}
	f.service.store = p
	f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a}}
	checkEmpty := func(n int) {
		t.Helper()
		got, err := f.service.Execute(t.Context(), f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, &candyContinuousOptions{Model: cmd.Config.Model, Members: n, Sampled: n, Efforts: map[string]int{}}, got)
		data, err := json.Marshal(got)
		require.NoError(t, err)
		require.Contains(t, string(data), `"efforts":{}`)
	}
	checkEmpty(0)
	p.snapshot = CandyMonitorSnapshot{Members: 1, Checks: []CandyMonitorCheck{{AccountID: a.ID}}}
	f.group.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"other-model"}}
	checkEmpty(1)
	f.group.ModelAllowlist = GroupModelAllowlist{}
	f.groups.values[5].RequireOAuthOnly = true
	checkEmpty(1)
	delete(f.groups.values, 5)
	_, err := f.service.Execute(t.Context(), f.job.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.Zero(t, f.sent)
}

type candyOptionsCaller struct {
	candyCaller
	options candy.Options
}

func (c candyOptionsCaller) CandyOptions(context.Context, *Account) candy.Options { return c.options }

func TestCandyContinuousOptionsExplicitEfforts(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	cmd := candy.MonitorCommand{Op: "options", Config: f.job.Config}
	a := &f.accounts.account
	f.service.store = &continuousPreviewFixture{snapshot: CandyMonitorSnapshot{
		Members: 1, Checks: []CandyMonitorCheck{{AccountID: a.ID}},
	}}
	f.s.accounts = capacityTestAccounts{all: map[int64]*Account{a.ID: a}}
	m := candy.Model{ID: cmd.Config.Model, UpstreamModel: cmd.Config.Model, Efforts: []string{"ultra", "high", "high", "invalid"}}
	for _, tc := range []struct {
		options candy.Options
		want    map[string]int
	}{
		{candy.Options{Models: []candy.Model{m, m}}, map[string]int{"high": 1}},
		{candy.Options{Models: []candy.Model{m}, UnavailableReason: "account_unavailable"}, map[string]int{}},
		{candy.Options{Models: []candy.Model{{ID: m.ID, UpstreamModel: m.ID, Efforts: []string{"ultra"}}}}, map[string]int{}},
	} {
		f.s.caller = candyOptionsCaller{options: tc.options}
		got, err := f.service.Execute(t.Context(), f.job.AdminID, cmd)
		require.NoError(t, err)
		require.Equal(t, &candyContinuousOptions{Model: m.ID, Members: 1, Sampled: 1, Available: len(tc.want), Efforts: tc.want}, got)
	}
}

func TestCandyContinuousOptionsRejectsWriteOrWrongActor(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	p := &continuousPreviewFixture{}
	f.service.store = p
	cmd := candy.MonitorCommand{Op: "options", Config: f.job.Config}
	_, err := f.service.Execute(t.Context(), 0, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = f.service.Execute(candy.WithMonitorRun(t.Context(), 1), f.job.AdminID, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	for _, invalid := range []func(*candy.MonitorCommand){
		func(c *candy.MonitorCommand) { c.Start = true },
		func(c *candy.MonitorCommand) { c.StartSiteVersion = 5 },
		func(c *candy.MonitorCommand) { c.OperationID = "write" },
		func(c *candy.MonitorCommand) { c.PreviewID = "preview" },
		func(c *candy.MonitorCommand) { c.PolicySchema = 2 },
		func(c *candy.MonitorCommand) { c.ID = 4 },
		func(c *candy.MonitorCommand) { c.Config.IntervalSeconds = 0 },
		func(c *candy.MonitorCommand) { c.Config.Effort = "ultra" },
	} {
		bad := cmd
		invalid(&bad)
		_, err = f.service.Execute(t.Context(), f.job.AdminID, bad)
		require.ErrorIs(t, err, candy.ErrInvalid)
	}
	require.Zero(t, p.count)
}
