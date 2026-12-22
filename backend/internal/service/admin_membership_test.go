//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type membershipTestAccountRepo struct {
	accountRepoStubForBulkUpdate
	client *dbent.Client
}

func (r *membershipTestAccountRepo) MembershipClient() *dbent.Client { return r.client }

type membershipTestGroupRepo struct {
	groupRepoStubForAdmin
	client *dbent.Client
}

func (r *membershipTestGroupRepo) MembershipClient() *dbent.Client { return r.client }

func newMembershipTestClient(t *testing.T) (*dbent.Client, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() {
		require.NoError(t, mock.ExpectationsWereMet())
		_ = client.Close()
	})
	return client, mock
}

func expectMembershipEdit(mock sqlmock.Sqlmock) {
	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
}

func TestAdminMembershipReadUsesOneSnapshotAndMissingMeansZero(t *testing.T) {
	client, mock := newMembershipTestClient(t)
	repo := &membershipTestAccountRepo{client: client}
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT object_id, generation FROM candy_monitor_membership_versions").
		WithArgs("account", sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"object_id", "generation"}).AddRow(7, 11))
	mock.ExpectCommit()
	got, err := readMemberships(t.Context(), repo, func(ctx context.Context) ([]Account, error) {
		require.NotNil(t, dbent.TxFromContext(ctx))
		require.Same(t, dbent.TxFromContext(ctx).Client(), membershipClient(ctx))
		return []Account{{ID: 7, GroupIDs: []int64{2}}, {ID: 8}}, nil
	})
	require.NoError(t, err)
	require.EqualValues(t, 11, got[0].MembershipVersion)
	require.Zero(t, got[1].MembershipVersion)
}

func TestAdminMembershipEditRejectsBeforeOrdinaryFields(t *testing.T) {
	for _, tc := range []struct {
		state  pq.ErrorCode
		reason string
	}{
		{"CM001", "MEMBERSHIP_MANAGED"},
		{"CM002", "MEMBERSHIP_VERSION_CONFLICT"},
		{"55P03", "MEMBERSHIP_VERSION_CONFLICT"},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			client, mock := newMembershipTestClient(t)
			repo := &membershipTestAccountRepo{client: client}
			repo.getByIDAccounts = map[int64]*Account{7: {ID: 7, Name: "旧", Platform: PlatformOpenAI, Type: AccountTypeOAuth}}
			s := &adminServiceImpl{accountRepo: repo}
			expectMembershipEdit(mock)
			mock.ExpectExec("SELECT candy_monitor_prepare_membership_edit").WithArgs("account", int64(7), int64(0)).
				WillReturnError(fmt.Errorf("wrapped: %w", &pq.Error{Code: tc.state}))
			mock.ExpectRollback()
			version := int64(0)
			_, err := s.UpdateAccount(t.Context(), 7, &UpdateAccountInput{Name: "新", MembershipVersion: &version, GroupIDs: &[]int64{}, SkipMixedChannelCheck: true})
			require.Equal(t, 409, infraerrors.Code(err))
			require.Equal(t, tc.reason, infraerrors.Reason(err))
			require.Empty(t, repo.updatedAccounts)
			require.Empty(t, repo.bindGroupsCalls)
		})
	}
}

func TestAdminMembershipBulkChecksEveryIDBeforeAnyWrite(t *testing.T) {
	client, mock := newMembershipTestClient(t)
	repo := &membershipTestAccountRepo{client: client}
	s := &adminServiceImpl{accountRepo: repo}
	expectMembershipEdit(mock)
	mock.ExpectExec("SELECT candy_monitor_prepare_membership_edit").WithArgs("account", int64(1), int64(5)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("SELECT candy_monitor_prepare_membership_edit").WithArgs("account", int64(3), nil).
		WillReturnError(&pq.Error{Code: "CM002"})
	mock.ExpectRollback()
	result, err := s.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{
		AccountIDs: []int64{3, 1, 1}, MembershipVersions: map[int64]int64{1: 5}, Name: "新",
		GroupIDs: &[]int64{}, SkipMixedChannelCheck: true,
	})
	require.Nil(t, result)
	require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", infraerrors.Reason(err))
	require.Zero(t, repo.bulkUpdateCalls)
	require.Empty(t, repo.bindGroupsCalls)
}

func TestAdminMembershipBulkRollsBackIfOtherEndpointIsProtected(t *testing.T) {
	client, mock := newMembershipTestClient(t)
	repo := &membershipTestAccountRepo{client: client}
	repo.bindGroupErrByID = map[int64]error{3: &pq.Error{Code: "CM001"}}
	s := &adminServiceImpl{accountRepo: repo}
	expectMembershipEdit(mock)
	mock.ExpectExec("SELECT candy_monitor_prepare_membership_edit").WithArgs("account", int64(3), nil).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	result, err := s.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{
		AccountIDs: []int64{3}, Name: "新", GroupIDs: &[]int64{}, SkipMixedChannelCheck: true,
	})
	require.Nil(t, result)
	require.Equal(t, "MEMBERSHIP_MANAGED", infraerrors.Reason(err))
	require.Equal(t, 1, repo.bulkUpdateCalls)
	require.Equal(t, []int64{3}, repo.bindGroupsCalls)
}

func TestAdminMembershipGroupReplaceAndDeleteCheckTargetVersion(t *testing.T) {
	client, mock := newMembershipTestClient(t)
	repo := &membershipTestGroupRepo{client: client}
	repo.getByID = &Group{ID: 5, Platform: PlatformOpenAI, SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 1}
	s := &adminServiceImpl{groupRepo: repo}
	for i := 0; i < 2; i++ {
		expectMembershipEdit(mock)
		mock.ExpectExec("SELECT candy_monitor_prepare_membership_edit").WithArgs("group", int64(5), int64(2)).
			WillReturnError(&pq.Error{Code: "CM002"})
		mock.ExpectRollback()
	}
	version := int64(2)
	_, err := s.UpdateGroup(t.Context(), 5, &UpdateGroupInput{Name: "新", MembershipVersion: &version, CopyAccountsFromGroupIDs: []int64{3}})
	require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", infraerrors.Reason(err))
	require.Nil(t, repo.updated)
	err = s.DeleteGroup(WithMembershipVersions(t.Context(), map[int64]int64{5: version}), 5)
	require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", infraerrors.Reason(err))
}

func TestAdminMembershipScopedVersionRequiresGroupsPermission(t *testing.T) {
	fields := map[string]json.RawMessage{"membership_version": json.RawMessage("0")}
	_, err := scopedAccountFieldPermissions(fields, false)
	require.Equal(t, 400, infraerrors.Code(err))
	fields["group_ids"] = json.RawMessage("[]")
	perms, err := scopedAccountFieldPermissions(fields, false)
	require.NoError(t, err)
	require.Equal(t, []string{"accounts.groups"}, perms)
	_, err = scopedAccountFieldPermissions(fields, true)
	require.Equal(t, 400, infraerrors.Code(err))
}
