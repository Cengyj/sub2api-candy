//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorInputsLiveOwner(t *testing.T) {
	tx := testEntTx(t)
	ctx := dbent.NewTxContext(t.Context(), tx)
	repo := newUserRepositoryWithSQL(testEntClient(t), integrationDB)
	u := mustCreateUser(t, tx.Client(), &service.User{Role: service.RoleAdmin})
	check := func(c context.Context, want bool) {
		t.Helper()
		ok, err := repo.IsCandyMonitorAdmin(c, u.ID)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	// Only the transaction should see this owner's uncommitted changes.
	check(t.Context(), false)
	check(ctx, true)
	require.NoError(t, tx.User.UpdateOneID(u.ID).SetStatus(service.StatusDisabled).Exec(ctx))
	check(ctx, false)
	require.NoError(t, tx.User.UpdateOneID(u.ID).SetStatus(service.StatusActive).SetRole(service.RoleUser).Exec(ctx))
	check(ctx, false)
	require.NoError(t, tx.User.UpdateOneID(u.ID).SetRole(service.RoleAdmin).Exec(ctx))
	check(ctx, true)
	require.NoError(t, tx.User.UpdateOneID(u.ID).SetDeletedAt(time.Now()).Exec(ctx))
	check(ctx, false)
	check(mixins.SkipSoftDelete(ctx), false)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	ok, err := repo.IsCandyMonitorAdmin(cancelled, u.ID)
	require.Error(t, err)
	require.False(t, ok)
}

func TestCandyMonitorInputsAccountAndBindings(t *testing.T) {
	tx := testEntTx(t)
	ctx := dbent.NewTxContext(t.Context(), tx)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(testEntClient(t), integrationDB, nil)
	origin := mustCreateProxy(t, client, &service.Proxy{Name: "origin", Port: 8100})
	current := mustCreateProxy(t, client, &service.Proxy{Name: "current", Port: 8200})
	a := mustCreateAccount(t, client, &service.Account{
		Name: "patrol", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		ProxyID: &current.ID, Extra: map[string]any{"openai_responses_supported": true},
		Credentials: map[string]any{"model_mapping": map[string]any{"m": "upstream"}},
	})
	require.NoError(t, client.Account.UpdateOneID(a.ID).SetProxyFallbackOriginID(origin.ID).SetLoadFactor(2).Exec(ctx))
	source := mustCreateGroup(t, client, &service.Group{Name: "patrol-source", Platform: service.PlatformOpenAI})
	other := mustCreateGroup(t, client, &service.Group{Name: "patrol-other", Platform: service.PlatformOpenAI})
	bind := func(groupID int64, priority int) {
		t.Helper()
		require.NoError(t, client.AccountGroup.Create().SetAccountID(a.ID).
			SetGroupID(groupID).SetPriority(priority).Exec(ctx))
	}
	bind(source.ID, 9)
	bind(other.ID, 1)

	_, err := repo.GetCandyMonitorAccount(t.Context(), a.ID)
	require.ErrorIs(t, err, service.ErrAccountNotFound)
	read := func() *service.Account {
		t.Helper()
		got, err := repo.GetCandyMonitorAccount(ctx, a.ID)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Nil(t, got.Groups)
		require.Nil(t, got.AccountGroups)
		return got
	}
	got := read()
	full, err := repo.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, full.Groups, 2)
	full.Groups, full.AccountGroups = nil, nil
	require.Equal(t, full, got)
	require.Equal(t, []int64{other.ID, source.ID}, got.GroupIDs)
	require.Equal(t, &origin.Name, got.ProxyFallbackOriginName)
	require.NotNil(t, got.Proxy)
	require.Equal(t, current.Port, got.Proxy.Port)

	// Insert tied priorities in reverse ID order. Revalidation must not
	// mistake a different physical order for a routing change.
	deleted, err := client.AccountGroup.Delete().Where(accountgroup.AccountIDEQ(a.ID), accountgroup.GroupIDEQ(source.ID)).Exec(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, deleted)
	bind(source.ID, 1)
	require.Equal(t, []int64{source.ID, other.ID}, read().GroupIDs)

	// A later gate must see changed routes, membership and scheduling state.
	require.NoError(t, client.Proxy.UpdateOneID(current.ID).SetPort(8300).Exec(ctx))
	require.NoError(t, client.Account.UpdateOneID(a.ID).SetSchedulable(false).Exec(ctx))
	count, err := client.AccountGroup.Delete().Where(accountgroup.AccountIDEQ(a.ID), accountgroup.GroupIDEQ(source.ID)).Exec(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	got = read()
	require.NotNil(t, got.Proxy)
	require.Equal(t, 8300, got.Proxy.Port)
	require.False(t, got.Schedulable)
	require.Equal(t, []int64{other.ID}, got.GroupIDs)

	require.NoError(t, client.Proxy.UpdateOneID(current.ID).SetDeletedAt(time.Now()).Exec(ctx))
	got = read()
	require.Equal(t, &current.ID, got.ProxyID)
	require.Nil(t, got.Proxy)
	require.Equal(t, &origin.Name, got.ProxyFallbackOriginName)
	require.NoError(t, client.Account.UpdateOneID(a.ID).SetDeletedAt(time.Now()).Exec(ctx))
	for _, c := range []context.Context{ctx, mixins.SkipSoftDelete(ctx)} {
		_, err = repo.GetCandyMonitorAccount(c, a.ID)
		require.ErrorIs(t, err, service.ErrAccountNotFound)
	}
}
