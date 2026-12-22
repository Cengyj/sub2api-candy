//go:build unit

package admin

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorWorkbenchListNames(t *testing.T) {
	for _, tc := range []struct{ op, status string }{
		{"policies", "enabled"}, {"runs", "abnormal"}, {"actions", "unresolved"}, {"actions", "sync_pending"},
	} {
		s := &monitorHandlerStub{}
		r := monitorHandlerRouter(s, tc.op)
		q := url.Values{
			"account_name": {"9%_\\'中文"}, "group_name": {"Alpha+B"}, "policy_name": {"101"},
			"page": {"2"}, "page_size": {"10"}, "status": {tc.status}, "timezone": {"Asia/Shanghai"},
		}
		w := candyHTTP(r, "GET", "/?"+q.Encode(), "")
		require.Equal(t, 200, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, []candy.MonitorCommand{{
			Op: tc.op, Status: tc.status, Page: 2, PageSize: 10, AccountName: "9%_\\'中文", GroupName: "Alpha+B", PolicyName: "101",
		}}, s.calls)
		q.Set("account_name", strings.Repeat("🟢", 100))
		q.Set("group_name", strings.Repeat("云", 100))
		q.Set("policy_name", strings.Repeat("巡", 64))
		require.Equal(t, 200, candyHTTP(r, "GET", "/?"+q.Encode(), "").Code)
		require.Equal(t, 200, candyHTTP(r, "GET", "/?account_name=A&policy_id=3&group_id=4", "").Code)
	}
}

func TestCandyMonitorWorkbenchRejectsAmbiguousFilters(t *testing.T) {
	s := &monitorHandlerStub{}
	for _, op := range []string{"policies", "runs", "actions"} {
		r := monitorHandlerRouter(s, op)
		for _, q := range []string{
			"account_id=7&account_name=7", "group_name=x&group_id=8", "policy_name=y&policy_id=9",
			"account_name=foo&account_name=bar", "group_name=x&group_name=x", "policy_name=",
			"group_name=+%20", "account_name=%00", "policy_name=%FF", "account_name=%0Atext",
			"group_name=" + strings.Repeat("g", 101), "account_name=" + strings.Repeat("a", 101),
			"policy_name=" + url.QueryEscape(strings.Repeat("策", 65)), "target_group_name=foo",
			"account_name=x&timezone=" + strings.Repeat("x", 4096),
		} {
			require.Equal(t, 400, candyHTTP(r, "GET", "/?"+q, "").Code, q)
		}
		for _, status := range []string{"abnormal", "unresolved", "sync_pending"} {
			if (op == "runs" && status == "abnormal") || (op == "actions" && status != "abnormal") {
				continue
			}
			require.Equal(t, 400, candyHTTP(r, "GET", "/?status="+status, "").Code)
		}
	}
	for _, op := range []string{"policy", "run", "action", "settings", "capabilities"} {
		require.Equal(t, 400, candyHTTP(monitorHandlerRouter(s, op), "GET", "/?account_name=x", "").Code)
	}
	require.Empty(t, s.calls)
}

func TestCandyMonitorWorkbenchReadNamesExcludedFromOperationDigest(t *testing.T) {
	// Existing writes use the marshalled command as an idempotency key.
	cmd := candy.MonitorCommand{Op: "cancel", ID: 3, OperationID: candyTestID}
	before, err := json.Marshal(cmd)
	require.NoError(t, err)
	require.NotContains(t, string(before), "AccountName")
	cmd.AccountName, cmd.GroupName, cmd.PolicyName = "account", "group", "policy"
	after, err := json.Marshal(cmd)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
