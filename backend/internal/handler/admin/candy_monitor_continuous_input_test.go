//go:build unit

package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const monitorContinuousFields = `"enabled":true,"config":{"name":"全组巡检","account_ids":[],"group_id":4,"model":"gpt-6.1-sol",` +
	`"interval_seconds":120,"failure_action":"move","failure_threshold":3,"target_group_id":8,` +
	`"mode":"random","effort":"medium","rounds":1,"timezone":"UTC","accept_unknown_cost":true,` +
	`"interval_minutes":0,"window_minutes":0,"start_hour":0,"end_hour":0,"daily_budget":0,"duration_days":0}`

func TestCandyMonitorContinuousPreviewAndSave(t *testing.T) {
	for _, tc := range []struct {
		action             string
		enabled            bool
		group, target      int64
		accounts           []int64
		seconds, threshold int
		model, mode        string
	}{
		{"move", true, 4, 8, []int64{}, 120, 3, "gpt-6.1-sol", "random"},
		{"none", false, 0, 0, []int64{5, 6}, 1, 1, "gpt-6-astra", "random"},
		{"pause", true, 0, 0, []int64{monitorMaxID}, 604800, 100, "gpt-6.3-astra", "random"},
		{"pause", false, 4, 0, []int64{}, 120, 3, "gpt-6.2-sol", "random"},
		{"move", true, 4, 8, []int64{}, 120, 1, "gpt-6.1-sol", "fixed"},
		{"pause", false, 0, 0, []int64{5, 6}, 120, 1, "gpt-6.1-sol", "fixed"},
	} {
		cfg := candy.MonitorConfig{
			Name: "全组巡检", AccountIDs: tc.accounts, GroupID: tc.group, TargetGroupID: tc.target,
			Model: tc.model, Mode: tc.mode, Effort: "medium", Rounds: 1, Timezone: "UTC", AcceptUnknownCost: true,
			IntervalSeconds: tc.seconds, FailureAction: tc.action, FailureThreshold: tc.threshold,
		}
		data, err := json.Marshal(cfg)
		require.NoError(t, err)
		fields := fmt.Sprintf(`"enabled":%t,"config":%s`, tc.enabled, data)
		stub := &monitorHandlerStub{}
		preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
		for _, edit := range []bool{false, true} {
			want := candy.MonitorCommand{Op: "preview", Start: tc.enabled, Config: cfg}
			method, path, revision := "POST", "/", ""
			if edit {
				want.ID, want.Version = 10, 12
				method, path, revision = "PUT", "/10", `,"policy_id":10,"version":12`
			}
			require.Equal(t, 200, candyHTTP(preview, "POST", "/", `{`+fields+revision+`}`).Code)
			require.Equal(t, want, stub.calls[len(stub.calls)-1])
			want.Op, want.OperationID, want.PreviewID = "save-policy", candyTestID, monitorTestPreview
			body := fmt.Sprintf(`{%s,%s,%s,"version":%d}`, fields, monitorTestOp, monitorTestApproval, want.Version)
			require.Equal(t, 200, candyHTTP(save, method, path, body).Code)
			require.Equal(t, want, stub.calls[len(stub.calls)-1])
			require.Equal(t, int64(73), stub.actor)
			require.Equal(t, "admin.candy_monitor.save_policy", stub.action)
		}
		require.Len(t, stub.calls, 4)
	}
	// The panel also sends a literal zero destination when editing a policy.
	fields := strings.NewReplacer(`"move"`, `"none"`, `"target_group_id":8`, `"target_group_id":0`).Replace(monitorContinuousFields)
	cmd := candy.MonitorCommand{Op: "preview"}
	require.True(t, parseMonitorBody([]byte(`{`+fields+`}`), &cmd))
	require.True(t, cmd.Start)
	require.Equal(t, int64(0), cmd.Config.TargetGroupID)
}

func TestCandyMonitorContinuousEffortRoundTrip(t *testing.T) {
	for _, mode := range []string{"fixed", "random"} {
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
			fields := strings.NewReplacer(`"random"`, `"`+mode+`"`, `"medium"`, `"`+effort+`"`).Replace(monitorContinuousFields)
			stub := &monitorHandlerStub{}
			preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
			require.Equal(t, http.StatusOK, candyHTTP(preview, "POST", "/", `{`+fields+`}`).Code)
			body := `{` + monitorTestOp + `,` + monitorTestApproval + `,"version":0,` + fields + `}`
			require.Equal(t, http.StatusOK, candyHTTP(save, "POST", "/", body).Code)
			require.Len(t, stub.calls, 2)
			require.Equal(t, mode, stub.calls[0].Config.Mode)
			require.Equal(t, effort, stub.calls[0].Config.Effort)
			require.Equal(t, stub.calls[0].Config, stub.calls[1].Config)
		}
	}
}

func TestCandyMonitorContinuousRejectsAmbiguousAuthorization(t *testing.T) {
	stub := &monitorHandlerStub{}
	preview, save := monitorHandlerRouter(stub, "preview"), monitorHandlerRouter(stub, "save-policy")
	reject := func(fields string) {
		t.Helper()
		require.Equal(t, http.StatusBadRequest, candyHTTP(preview, "POST", "/", `{`+fields+`}`).Code, fields)
		body := `{` + monitorTestOp + `,` + monitorTestApproval + `,"version":0,` + fields + `}`
		require.Equal(t, http.StatusBadRequest, candyHTTP(save, "POST", "/", body).Code, fields)
	}
	for _, pair := range [][2]string{
		{`"enabled":true,`, ""}, {`"enabled":true`, `"enabled":null`}, {`"enabled":true`, `"enabled":"true"`},
		{`"enabled":true`, `"enabled":1`}, {`"enabled":true`, `"enabled":true,"enabl\u0065d":false`},
		{`"name":`, `"enabled":true,"name":`}, {`"config":`, `"admin_id":1,"config":`},
		{`"interval_seconds":120,`, ""}, {`"interval_seconds":120`, `"interval_seconds":120,"interval_seconds":1`},
		{`"mode":"random",`, ""}, {`"mode":"random"`, `"mode":"fixed","mode":"random"`},
		{`"mode":"random","effort":"medium","rounds":1`, `"mode":"fixed","effort":"medium","rounds":2`},
		{`"mode":"random","effort":"medium"`, `"mode":"fixed","effort":"minimal"`},
		{`"effort":"medium",`, ""}, {`"effort":"medium"`, `"effort":"high","effort":"low"`},
		{`"failure_action":"move",`, ""}, {`"failure_threshold":3,`, ""}, {`"target_group_id":8,`, ""},
		{`"group_id":4,`, ""}, {`"account_ids":[],`, ""}, {`"account_ids":[]`, `"account_ids":[5]`},
		{`"account_ids":[],"group_id":4`, `"account_ids":[5],"group_id":0`},
		{`"failure_action":"move"`, `"failure_action":"pause"`},
		{`"failure_action":"move"`, `"failure_action":"none"`},
		{`"failure_action":"move","failure_threshold":3,"target_group_id":8`, `"failure_action":"none","failure_threshold":3,"target_group_id":null`},
	} {
		fields := strings.Replace(monitorContinuousFields, pair[0], pair[1], 1)
		require.NotEqual(t, monitorContinuousFields, fields)
		reject(fields)
	}
	for field, bad := range map[string][]string{
		`"interval_seconds":120`:     {"0", "-1", "604801", "120.0", "12e1", `"120"`, "null"},
		`"failure_threshold":3`:      {"0", "-1", "101", "3.5", `"3"`, "null"},
		`"failure_action":"move"`:    {`"stop"`, `"MOVE"`, "true", "null"},
		`"target_group_id":8`:        {"0", "-1", "4", "9007199254740992", `"8"`, "null"},
		`"group_id":4`:               {"0", "-1", "9007199254740992", "null"},
		`"account_ids":[]`:           {"null", "[5,5]"},
		`"model":"gpt-6.1-sol"`:      {`"gpt-6.1:sol"`, `""`, "null"},
		`"rounds":1`:                 {"2", "null"},
		`"mode":"random"`:            {`"mixed"`, `"FIXED"`, `"fixed "`, `""`, "null"},
		`"effort":"medium"`:          {`""`, `"none"`, `"ultra"`, `"HIGH"`, `"high "`, `" high"`, "null", "true", "1"},
		`"timezone":"UTC"`:           {`"Asia/Shanghai"`},
		`"accept_unknown_cost":true`: {"false", "null"},
	} {
		key, _, _ := strings.Cut(field, ":")
		require.Contains(t, monitorContinuousFields, field)
		for _, v := range bad {
			reject(strings.Replace(monitorContinuousFields, field, key+":"+v, 1))
		}
	}
	for _, name := range []string{"interval_minutes", "window_minutes", "start_hour", "end_hour", "daily_budget", "duration_days"} {
		field := `"` + name + `":0`
		reject(strings.Replace(monitorContinuousFields, ","+field, "", 1))
		reject(strings.Replace(monitorContinuousFields, field, `"`+name+`":null`, 1))
		reject(strings.Replace(monitorContinuousFields, field, `"`+name+`":1`, 1))
	}
	for _, v := range []string{"true", "false", "null"} {
		reject(`"enabled":` + v + `,` + monitorTestConfig)
	}
	for _, field := range []string{`"interval_seconds":0`, `"failure_threshold":null`, `"failure_action":""`, `"target_group_id":0`} {
		reject(strings.Replace(monitorTestConfig, `"name":`, field+`,"name":`, 1))
	}
	require.Empty(t, stub.calls)
}

func TestCandyMonitorContinuousRejectsMixedCredentials(t *testing.T) {
	stub := &monitorHandlerStub{}
	handler := &CandyMonitorHandler{service: stub}
	body := `{` + monitorTestOp + `,` + monitorTestApproval + `,"version":0,` + monitorContinuousFields + `}`
	router := gin.New()
	router.POST("/", candyAdminSession, RequireCandyMonitorSession, handler.Handle("save-policy"))
	w := candyHTTP(router, "POST", "/", body, func(req *http.Request) { req.Header.Add("X-Api-Key", "mixed") })
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, stub.calls)
}
