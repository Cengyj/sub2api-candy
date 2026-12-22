//go:build integration

package repository

import (
	"context"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 真实管理服务与自动移出使用不同事务。旧表单不因接管或重读而自动获得新版本。
func TestCandyMonitorAdminMembershipWrites(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	groups := NewAdminGroupRepository(client, integrationDB)
	accounts := NewAdminAccountRepository(client, integrationDB, nil)
	admin := service.NewAdminService(nil, nil, groups, accounts, nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	tx, initial, keep, other := candyMembershipFixture(t)
	a, g := initial.AccountID, initial.GroupID
	before, err := admin.GetAccount(ctx, a)
	require.NoError(t, err)
	require.Equal(t, initial.AccountGeneration, before.MembershipVersion)
	require.ElementsMatch(t, []int64{g, keep}, before.GroupIDs)
	otherBefore, err := admin.GetAccount(ctx, other)
	require.NoError(t, err)
	armed, err := guardCandyMembership(ctx, tx, initial, 99)
	require.NoError(t, err)
	removed, err := changeCandyMembership(ctx, tx, armed, 99, false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	t.Cleanup(func() {
		// 仅清理本用例创建的处置及代次，再由 fixture 的清理函数删除测试对象。
		cleanup := context.Background()
		_, err := integrationDB.ExecContext(cleanup, "DELETE FROM candy_monitor_membership_guards WHERE account_id=$1 AND owner_id=99", a)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanup, `DELETE FROM candy_monitor_membership_versions
            WHERE (kind='account' AND object_id IN ($1,$2)) OR (kind='group' AND object_id IN ($3,$4))`, a, other, g, keep)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanup, "DELETE FROM scheduler_outbox WHERE account_id IN ($1,$2) OR group_id IN ($3,$4)", a, other, g, keep)
		require.NoError(t, err)
	})
	oldForm := &service.UpdateAccountInput{GroupIDs: &before.GroupIDs, MembershipVersion: &before.MembershipVersion, Name: "旧表单不应生效", SkipMixedChannelCheck: true}
	_, err = admin.UpdateAccount(ctx, a, oldForm)
	require.Equal(t, "MEMBERSHIP_MANAGED", infraerrors.Reason(err))
	// 主体未托管但对端组受管。即使普通字段已执行，绑定失败也必须回滚。
	_, err = admin.BulkUpdateAccounts(ctx, &service.BulkUpdateAccountsInput{AccountIDs: []int64{other}, GroupIDs: &[]int64{}, Name: "必须回滚", SkipMixedChannelCheck: true})
	require.Equal(t, "MEMBERSHIP_MANAGED", infraerrors.Reason(err))
	otherAfter, err := admin.GetAccount(ctx, other)
	require.NoError(t, err)
	require.Equal(t, otherBefore.Name, otherAfter.Name)
	require.Equal(t, otherBefore.MembershipVersion, otherAfter.MembershipVersion)
	require.Equal(t, []int64{g}, otherAfter.GroupIDs)
	release := testTx(t)
	_, err = releaseCandyMembership(ctx, release, removed, 99)
	require.NoError(t, err)
	require.NoError(t, release.Commit())

	for _, version := range []*int64{nil, &before.MembershipVersion} {
		oldForm.MembershipVersion = version
		_, err = admin.UpdateAccount(ctx, a, oldForm)
		require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", infraerrors.Reason(err))
	}
	_, err = admin.UpdateGroup(ctx, g, &service.UpdateGroupInput{CopyAccountsFromGroupIDs: []int64{keep}, MembershipVersion: &initial.GroupGeneration})
	require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", infraerrors.Reason(err))
	after, err := admin.GetAccount(ctx, a)
	require.NoError(t, err)
	require.Equal(t, before.Name, after.Name)
	require.Equal(t, []int64{keep}, after.GroupIDs)
	require.Greater(t, after.MembershipVersion, before.MembershipVersion)
	updated, err := admin.UpdateAccount(ctx, a, &service.UpdateAccountInput{GroupIDs: &before.GroupIDs, MembershipVersion: &after.MembershipVersion, Name: "接管后重新确认", SkipMixedChannelCheck: true})
	require.NoError(t, err)
	require.Equal(t, "接管后重新确认", updated.Name)
	require.ElementsMatch(t, before.GroupIDs, updated.GroupIDs)
	require.Greater(t, updated.MembershipVersion, after.MembershipVersion)
}
