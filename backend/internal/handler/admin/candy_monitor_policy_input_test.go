//go:build unit

package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorHandlerDeletePolicy(t *testing.T) {
	s := &monitorHandlerStub{result: &candy.MonitorDeletion{ID: 35, Version: 3, Deleted: true}}
	r := monitorHandlerRouter(s, "delete")
	for range 2 {
		w := candyHTTP(r, http.MethodPost, "/35", monitorTestWrite)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"code":0,"message":"success","data":{"id":35,"version":3,"deleted":true}}`, w.Body.String())
	}
	cmd := candy.MonitorCommand{Op: "delete", ID: 35, OperationID: candyTestID, Version: 2}
	require.Equal(t, []candy.MonitorCommand{cmd, cmd}, s.calls)
	require.Equal(t, int64(73), s.actor)
	require.Equal(t, "admin.candy_monitor.delete", s.action)
	require.Equal(t, map[string]any{"result": "ok"}, s.extra)

	for _, tc := range []struct {
		err    error
		reason string
	}{
		{candy.ErrPolicyInUse, "CANDY_MONITOR_POLICY_IN_USE"},
		{candy.ErrConflict, "CANDY_MONITOR_CONFLICT"},
	} {
		s.err = fmt.Errorf("private %s: %w", candyTestID, tc.err)
		w := candyHTTP(r, http.MethodPost, "/35", monitorTestWrite)
		require.Equal(t, http.StatusConflict, w.Code)
		require.Contains(t, w.Body.String(), tc.reason)
		require.NotContains(t, w.Body.String(), candyTestID)
		require.NotContains(t, w.Body.String(), "private")
		require.NotContains(t, w.Body.String(), "deleted")
		require.Equal(t, map[string]any{"error_code": tc.reason}, s.extra)
	}
}

func TestCandyMonitorHandlerDeleteRejectsAmbiguousRevision(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "delete")
	reject := func(path, body string) {
		t.Helper()
		w := candyHTTP(r, http.MethodPost, path, body)
		require.Equal(t, http.StatusBadRequest, w.Code, "%s %s", path, body)
		require.Contains(t, w.Body.String(), "CANDY_MONITOR_INVALID")
	}
	for _, path := range []string{"/", "/0", "/035", "/9007199254740992", "/35?version=2"} {
		reject(path, monitorTestWrite)
	}
	for _, body := range []string{
		monitorTestStop, monitorTestConfirmed, `{"version":2}`,
		strings.Replace(monitorTestWrite, candyTestID, "invalid", 1),
		`{` + monitorTestOp + `,` + monitorTestOp + `,"version":2}`,
	} {
		reject("/35", body)
	}
	for _, version := range []string{`"2"`, "null", "0", "-1", "1.5", "9007199254740991", "9007199254740992"} {
		reject("/35", `{`+monitorTestOp+`,"version":`+version+`}`)
	}
	for _, extra := range []string{
		`"version":3`, `"preview_id":""`, `"preview_id":null`, `"policy_id":35`, `"admin_id":73`,
		`"enabled":false`, `"force":true`, `"deleted":true`, monitorTestConfig,
	} {
		reject("/35", strings.TrimSuffix(monitorTestWrite, "}")+","+extra+"}")
	}
	require.Empty(t, s.calls)
	// The deletion receipt increments the version, so reserve the final safe integer.
	body := `{` + monitorTestOp + `,"version":9007199254740990}`
	require.Equal(t, http.StatusOK, candyHTTP(r, http.MethodPost, "/9007199254740991", body).Code)
	require.Equal(t, []candy.MonitorCommand{{Op: "delete", ID: monitorMaxID, Version: monitorMaxID - 1, OperationID: candyTestID}}, s.calls)
}

func TestCandyMonitorContinuousScopePreviewAndSave(t *testing.T) {
	for _, tc := range []struct {
		fields, accountType, recoveryMode string
	}{
		{`"account_type":"oauth","recovery_mode":"manual"`, "oauth", "manual"},
		{`"account_type":"apikey","recovery_mode":"next_pass"`, "apikey", "next_pass"},
		{`"recovery_mode":"three_passes"`, "", "three_passes"},
		{`"account_type":"oauth","recovery_mode":"after_2_passes"`, "oauth", "after_2_passes"},
		{`"account_type":"apikey","recovery_mode":"after_4_passes"`, "apikey", "after_4_passes"},
		{`"recovery_mode":"after_100_passes"`, "", "after_100_passes"},
		{`"account_type":"apikey"`, "apikey", ""},
	} {
		fields := strings.Replace(monitorContinuousFields, `"name":`, tc.fields+`,"name":`, 1)
		stub := &monitorHandlerStub{}
		preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
		require.Equal(t, http.StatusOK, candyHTTP(preview, http.MethodPost, "/", `{`+fields+`,"policy_id":35,"version":2}`).Code)
		body := `{` + fields + `,` + monitorTestOp + `,` + monitorTestApproval + `,"version":2}`
		require.Equal(t, http.StatusOK, candyHTTP(save, http.MethodPut, "/35", body).Code)
		require.Len(t, stub.calls, 2)
		require.Equal(t, stub.calls[0].Config, stub.calls[1].Config)
		for _, cmd := range stub.calls {
			require.Equal(t, tc.accountType, cmd.Config.AccountType)
			require.Equal(t, tc.recoveryMode, cmd.Config.RecoveryMode)
			require.Equal(t, int64(35), cmd.ID)
			require.Equal(t, int64(2), cmd.Version)
			require.True(t, cmd.Start)
		}
	}
}

func TestCandyMonitorCreatePauseWithRecoveryThreshold(t *testing.T) {
	fields := strings.NewReplacer(
		`"enabled":true`, `"enabled":false`,
		`"account_ids":[],"group_id":4`, `"account_ids":[5],"group_id":0`,
		`"move"`, `"pause"`, `"target_group_id":8`, `"recovery_mode":"after_12_passes"`,
	).Replace(monitorContinuousFields)
	stub := &monitorHandlerStub{}
	preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
	require.Equal(t, http.StatusOK, candyHTTP(preview, http.MethodPost, "/", `{`+fields+`}`).Code)
	body := `{` + fields + `,` + monitorTestOp + `,` + monitorTestApproval + `,"version":0}`
	require.Equal(t, http.StatusOK, candyHTTP(save, http.MethodPost, "/", body).Code)
	require.Len(t, stub.calls, 2)
	require.Equal(t, stub.calls[0].Config, stub.calls[1].Config)
	for _, cmd := range stub.calls {
		require.False(t, cmd.Start)
		require.Equal(t, "pause", cmd.Config.FailureAction)
		require.Equal(t, "after_12_passes", cmd.Config.RecoveryMode)
		require.Equal(t, 12, cmd.Config.RecoveryThreshold())
		require.Equal(t, 3, cmd.Config.FailureThreshold)
	}
}

func TestCandyMonitorContinuousSchemaIsExplicitAndEditOnly(t *testing.T) {
	for _, op := range []string{"preview", "save-policy"} {
		s := &monitorHandlerStub{}
		r := monitorHandlerRouter(s, op)
		write := func(schema, fields string, edit bool) int {
			path, method := "/", http.MethodPost
			params := fields + `,"policy_schema":` + schema
			if op == "save-policy" {
				params += "," + monitorTestOp + "," + monitorTestApproval
				if edit {
					path, method = "/35", http.MethodPut
					params += `,"version":2`
				} else {
					params += `,"version":0`
				}
			} else if edit {
				params += `,"policy_id":35,"version":2`
			}
			return candyHTTP(r, method, path, "{"+params+"}").Code
		}
		for _, schema := range []string{"null", "0", "1", "2.0", "3", `"2"`, "true"} {
			require.Equal(t, http.StatusBadRequest, write(schema, monitorContinuousFields, true))
		}
		require.Equal(t, http.StatusBadRequest, write("2", monitorContinuousFields, false))
		require.Equal(t, http.StatusBadRequest, write("2", monitorTestConfig, true))
		require.Empty(t, s.calls)
		require.Equal(t, http.StatusOK, write("2", monitorContinuousFields, true))
		require.Len(t, s.calls, 1)
		require.Equal(t, 2, s.calls[0].PolicySchema)
	}
}

func TestCandyMonitorContinuousRejectsAmbiguousScope(t *testing.T) {
	stub := &monitorHandlerStub{}
	preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
	reject := func(base, extra string) {
		t.Helper()
		fields := strings.Replace(base, `"name":`, extra+`,"name":`, 1)
		require.NotEqual(t, base, fields)
		require.Equal(t, http.StatusBadRequest, candyHTTP(preview, http.MethodPost, "/", `{`+fields+`}`).Code, fields)
		body := `{` + monitorTestOp + `,` + monitorTestApproval + `,"version":0,` + fields + `}`
		require.Equal(t, http.StatusBadRequest, candyHTTP(save, http.MethodPost, "/", body).Code, fields)
	}
	for _, extra := range []string{
		`"account_type":null`, `"account_type":""`, `"account_type":["oauth"]`, `"account_type":"all"`,
		`"account_type":"OAuth"`, `"account_type":"oauth","account_type":"apikey"`,
		`"recovery_mode":null`, `"recovery_mode":""`, `"recovery_mode":true`, `"recovery_mode":"automatic"`,
		`"recovery_mode":2`, `"recovery_mode":"2"`, `"recovery_mode":"after_0_passes"`, `"recovery_mode":"after_101_passes"`,
		`"recovery_mode":"after_1_passes"`, `"recovery_mode":"after_3_passes"`, `"recovery_mode":"after_02_passes"`,
		`"recovery_mode":"after_+2_passes"`, `"recovery_mode":"after_2_passes\n"`, `"recovery_threshold":2`,
		`"recovery_mode":"manual","recovery_mode":"next_pass"`, `"allow_auto_restore":true`, `"restore_threshold":1`,
	} {
		reject(monitorContinuousFields, extra)
	}
	for _, extra := range []string{`"account_type":"oauth"`, `"account_type":null`, `"recovery_mode":"manual"`, `"recovery_mode":null`} {
		reject(monitorTestConfig, extra)
	}
	reject(monitorTestConfig, `"recovery_mode":"after_2_passes"`)
	withoutMove := strings.Replace(monitorContinuousFields, `"target_group_id":8,`, "", 1)
	observe := strings.Replace(withoutMove, `"move"`, `"none"`, 1)
	explicit := strings.NewReplacer(`"move"`, `"pause"`, `"account_ids":[],"group_id":4`, `"account_ids":[5],"group_id":0`).Replace(withoutMove)
	reject(observe, `"recovery_mode":"manual"`)
	reject(observe, `"recovery_mode":"after_2_passes"`)
	reject(explicit, `"account_type":"apikey"`)
	require.Empty(t, stub.calls)
}

func TestCandyMonitorHandlerHistoricalPolicyFields(t *testing.T) {
	for _, tc := range []struct {
		op              string
		historical, old any
	}{
		{"run", &candy.MonitorRun{PolicyDeleted: true, RecoveryMode: "manual", Report: &candy.Report{}}, &candy.MonitorRun{}},
		{"action", &candy.MonitorAction{PolicyDeleted: true, RecoveryMode: "manual"}, &candy.MonitorAction{}},
	} {
		stub := &monitorHandlerStub{result: tc.historical}
		r := monitorHandlerRouter(stub, tc.op)
		read := func() map[string]any {
			t.Helper()
			w := candyHTTP(r, http.MethodGet, "/35", "")
			require.Equal(t, http.StatusOK, w.Code)
			var body struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			return body.Data
		}
		current := read()
		require.Equal(t, true, current["policy_deleted"])
		require.Equal(t, "manual", current["recovery_mode"])
		stub.result = tc.old
		old := read()
		require.NotContains(t, old, "policy_deleted")
		require.NotContains(t, old, "recovery_mode")
	}
}
