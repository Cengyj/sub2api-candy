package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminMembershipProjection(t *testing.T) {
	account := dto.AccountFromServiceShallow(&service.Account{ID: 5, MembershipVersion: 12})
	require.EqualValues(t, 12, account.MembershipVersion)
	require.EqualValues(t, 12, dto.AccountListItemFromAccount(account).MembershipVersion)
	group := &service.Group{ID: 7, MembershipVersion: 18}
	require.EqualValues(t, 18, dto.GroupFromServiceAdmin(group).MembershipVersion)
	require.EqualValues(t, 18, groupForSimpleMode(group).MembershipVersion)
	raw, err := json.Marshal(dto.GroupFromService(group))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "membership_version")
}

func TestAdminMembershipDeleteValidatesQuery(t *testing.T) {
	for _, query := range []string{"", "?membership_version=0", "?membership_version=19", "?membership_version=", "?membership_version=-1", "?membership_version=1&membership_version=2", "?membership_version=1.5"} {
		t.Run(query, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodDelete, "/accounts/17"+query, nil)
			_, ok := membershipDeleteContext(c, 17)
			valid := query == "" || query == "?membership_version=0" || query == "?membership_version=19"
			require.Equal(t, valid, ok)
			if !valid {
				require.Equal(t, http.StatusBadRequest, w.Code)
			}
		})
	}
}

func TestAccountHandlerBatchDeleteReturnsProtectedReasons(t *testing.T) {
	s := &batchDeleteAdminService{stubAdminService: newStubAdminService(), deleteErrorsByID: map[int64]error{
		1: infraerrors.Conflict("MEMBERSHIP_MANAGED", "请先人工接管"),
		2: infraerrors.Conflict("MEMBERSHIP_VERSION_CONFLICT", "请重新加载"),
		3: infraerrors.Conflict("PRIVATE_REASON", "其他失败"),
	}}
	w := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/batch-delete", bytes.NewBufferString(`{"account_ids":[1,2,3],"membership_versions":{"1":0,"2":5}}`))
	request.Header.Set("Content-Type", "application/json")
	setupAccountBatchDeleteRouter(s).ServeHTTP(w, request)
	require.Equal(t, http.StatusOK, w.Code)
	var body struct {
		Data struct {
			Errors []map[string]any `json:"errors"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data.Errors, 3)
	require.Equal(t, "MEMBERSHIP_MANAGED", body.Data.Errors[0]["reason"])
	require.Equal(t, "MEMBERSHIP_VERSION_CONFLICT", body.Data.Errors[1]["reason"])
	require.NotContains(t, body.Data.Errors[2], "reason")
}
