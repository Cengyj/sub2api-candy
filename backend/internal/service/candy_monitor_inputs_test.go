//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type candyAdminReadSpy struct {
	*evaluationUsers
	id      int64
	reads   int
	revoked bool
	err     error
}

func (s *candyAdminReadSpy) IsCandyMonitorAdmin(_ context.Context, id int64) (bool, error) {
	s.reads++
	return !s.revoked && id == s.id, s.err
}

type candyAccountReadSpy struct {
	*evaluationAccounts
	reads    int
	err      error
	mismatch bool
}

func (s *candyAccountReadSpy) GetCandyMonitorAccount(ctx context.Context, id int64) (*Account, error) {
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	a, err := s.evaluationAccounts.GetByID(ctx, id)
	if err == nil && s.mismatch {
		a.ID++
	}
	return a, err
}

func TestCandyMonitorGatesUseFreshInputs(t *testing.T) {
	for _, scenario := range []string{"allowed", "revoked", "admin unavailable", "account unavailable", "different account", "proxy changed", "group left"} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.grouped()
			users := &candyAdminReadSpy{evaluationUsers: f.users, id: f.job.AdminID}
			accounts := &candyAccountReadSpy{evaluationAccounts: f.accounts}
			f.s.users, f.s.accounts = users, accounts
			_, err := f.s.Options(t.Context(), f.job.AccountID, f.job.AdminID)
			require.NoError(t, err)
			require.Zero(t, users.reads, "manual account lookup changed")
			require.Zero(t, accounts.reads)
			c, reason := f.service.precheck(t.Context(), f.job)
			require.Empty(t, reason)
			require.True(t, c.Capacity.Allowed)
			f.claim()
			if scenario == "group left" {
				// Before the held-slot group recheck.
				f.accounts.account.GroupIDs = nil
				f.accounts.account.AccountGroups = nil
			}
			f.db.afterArm = func() {
				switch scenario {
				case "revoked":
					users.revoked = true
				case "admin unavailable":
					users.err = errors.New("admin check failed")
				case "account unavailable":
					accounts.err = errors.New("account read failed")
				case "different account":
					accounts.mismatch = true
				case "proxy changed":
					id := int64(92)
					f.accounts.account.ProxyID = &id
				}
			}
			f.service.executeJob(t.Context(), f.job)
			require.True(t, f.store.completed)
			require.False(t, f.cache.held.Load())
			if scenario == "allowed" {
				require.Equal(t, 1, f.sent)
				// The fixture requests the decision gate too, after settlement.
				require.NotNil(t, f.store.decision)
				require.Equal(t, 6, users.reads)
				require.Equal(t, 6, accounts.reads)
				return
			}
			require.Zero(t, f.sent)
			require.NotEmpty(t, f.store.reason)
			if scenario == "group left" {
				require.Zero(t, f.db.arms.Load())
			} else {
				require.EqualValues(t, 1, f.db.arms.Load())
				require.Equal(t, 5, users.reads)
			}
		})
	}
}

func TestCandyMonitorLastUseBetweenArmAndSend(t *testing.T) {
	for _, scenario := range []string{
		"first use", "next use", "timestamp only", "backwards timestamp", "backwards usage",
		"renamed", "new credentials", "quota change", "new group", "proxy", "lost readiness",
	} {
		t.Run(scenario, func(t *testing.T) {
			f := newContinuousRunnerFixture(t)
			f.grouped()
			a := &f.accounts.account
			prior := time.Now().Add(-time.Minute)
			a.UpdatedAt = prior
			if scenario != "first use" {
				a.LastUsedAt = &prior
			}
			f.claim()
			after := prior.Add(time.Second)
			f.db.afterArm = func() {
				a.UpdatedAt, a.LastUsedAt = after, &after
				switch scenario {
				case "timestamp only":
					a.LastUsedAt = &prior
				case "backwards timestamp":
					a.UpdatedAt = prior.Add(-time.Second)
				case "backwards usage":
					older := prior.Add(-time.Second)
					a.LastUsedAt = &older
				case "renamed":
					a.Name += "-changed"
				case "new credentials":
					a.Credentials = map[string]any{"api_key": "test-rotated"}
				case "quota change":
					a.Extra = map[string]any{"quota_limit": 123}
				case "new group":
					a.GroupIDs = []int64{70}
				case "proxy":
					id := int64(37)
					a.ProxyID = &id
				case "lost readiness":
					f.probe.busy = true
				}
			}
			f.service.executeJob(t.Context(), f.job)
			require.True(t, f.store.completed)
			require.False(t, f.cache.held.Load())
			require.EqualValues(t, 1, f.db.arms.Load(), "no second authorization attempt")
			if scenario == "first use" || scenario == "next use" {
				require.Equal(t, 1, f.sent)
				require.Empty(t, f.store.reason)
				require.Equal(t, &after, a.LastUsedAt)
			} else {
				require.Zero(t, f.sent)
				require.NotEmpty(t, f.store.reason)
			}
		})
	}
}

func TestCandyMonitorLastUseRequiresContinuousPermit(t *testing.T) {
	f := newContinuousRunnerFixture(t)
	earlier := time.Now().Add(-time.Minute)
	prepared := f.accounts.account
	prepared.UpdatedAt = earlier
	f.accounts.account.UpdatedAt = time.Now()
	f.accounts.account.LastUsedAt = &f.accounts.account.UpdatedAt
	report := &candy.Report{ID: f.key.ID, AccountID: f.key.AccountID, AdminID: f.key.AdminID,
		Model: f.job.Config.Model, Effort: f.job.Config.Effort, UpstreamModel: f.job.UpstreamModel,
		Mode: f.job.Config.Mode, Planned: 1}
	permit := monitorPermit{token: "test", held: func(context.Context) CandyMonitorCapacityResult {
		return CandyMonitorCapacityResult{Allowed: true}
	}, ready: func(context.Context) bool { return true }}
	run := candy.WithMonitorRun(t.Context(), 1)
	legacy := context.WithValue(run, monitorPermitKey{}, permit)
	permit.continuousMode = f.job.Config.Mode
	missingEffort := context.WithValue(run, monitorPermitKey{}, permit)
	permit.continuousEffort = "high"
	changedEffort := context.WithValue(run, monitorPermitKey{}, permit)
	permit.continuousEffort = f.job.Config.Effort
	continuous := context.WithValue(run, monitorPermitKey{}, permit)
	withoutRun := context.WithValue(t.Context(), monitorPermitKey{}, permit)
	permit.held = nil
	incomplete := context.WithValue(run, monitorPermitKey{}, permit)
	for _, ctx := range []context.Context{t.Context(), run, legacy, withoutRun, incomplete, missingEffort, changedEffort} {
		require.ErrorIs(t, f.s.recheck(ctx, report, &prepared), candy.ErrUnavailable)
	}
	require.NoError(t, f.s.recheck(continuous, report, &prepared))
	require.Nil(t, prepared.LastUsedAt)
	require.Equal(t, earlier, prepared.UpdatedAt)
}
