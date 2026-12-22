//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	monitorTestOp          = `"operation_id":"` + candyTestID + `"`
	monitorTestPreview     = "c13d8d77-9e5a-4dfe-8aa0-9ecf5d395a65"
	monitorTestApproval    = `"preview_id":"` + monitorTestPreview + `"`
	monitorTestConfig      = `"config":{"name":"上海夜班","account_ids":[21,34],"group_id":4,"model":"gpt-5.4","effort":"medium","mode":"random","rounds":2,"interval_minutes":360,"window_minutes":10,"timezone":"Asia/Shanghai","start_hour":0,"end_hour":24,"daily_budget":8,"duration_days":7,"accept_unknown_cost":false}`
	monitorTestPreviewBody = `{` + monitorTestConfig + `}`
	monitorTestSave        = `{` + monitorTestOp + `,` + monitorTestApproval + `,"version":0,` + monitorTestConfig + `}`
	monitorTestSettings    = `{` + monitorTestOp + `,"version":2,"enabled":true,"allow_removal":true,"allow_auto_restore":false,"daily_budget":10000,"account_budget":100,"concurrency":8}`
	monitorTestStop        = `{` + monitorTestOp + `}`
	monitorTestWrite       = `{` + monitorTestOp + `,"version":2}`
	monitorTestConfirmed   = `{` + monitorTestOp + `,"version":2,` + monitorTestApproval + `}`
)

type monitorHandlerStub struct {
	calls       []candy.MonitorCommand
	actor       int64
	result      any
	err, ctxErr error
	deadline    time.Time
	onExecute   func()
	action      string
	extra       any
}

func (s *monitorHandlerStub) Execute(ctx context.Context, actor int64, cmd candy.MonitorCommand) (any, error) {
	if s.onExecute != nil {
		s.onExecute()
	}
	s.actor, s.ctxErr = actor, ctx.Err()
	s.deadline, _ = ctx.Deadline()
	s.calls = append(s.calls, cmd)
	if s.result != nil {
		return s.result, s.err
	}
	return map[string]bool{"enabled": false}, s.err
}

// Bind the command under test directly. Production method/path mapping and
// guard order are tested separately through RegisterAdminRoutes.
func monitorHandlerRouter(s *monitorHandlerStub, op string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(candyAdminSession, RequireCandyMonitorSession, func(c *gin.Context) {
		c.Next()
		s.extra, _ = c.Get("audit_extra")
		s.action = c.GetString("audit_action")
	})
	h := (&CandyMonitorHandler{service: s}).Handle(op)
	for _, path := range []string{"/", "/:id"} {
		r.GET(path, h)
		r.POST(path, h)
		r.PUT(path, h)
	}
	return r
}

func TestCandyMonitorHandlerRejectsMixedActors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &monitorHandlerStub{}
	for _, guard := range []gin.HandlerFunc{
		func(c *gin.Context) {
			c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), &adminaccess.Principal{CreatorID: 73, Policy: adminaccess.Policy{FullAccess: true}}))
		},
		func(c *gin.Context) { c.Request.Header.Add("X-Api-Key", "") },
		func(c *gin.Context) {
			c.Request.Header.Add("Authorization", "Bearer x")
			c.Request.Header.Add("Authorization", "Bearer y")
		},
		func(c *gin.Context) { c.Set("auth_method", "") },
	} {
		r := gin.New()
		r.POST("/", candyAdminSession, guard, (&CandyMonitorHandler{service: s}).Handle("emergency-stop"))
		w := candyHTTP(r, "POST", "/", monitorTestStop)
		require.Equal(t, 403, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}
	require.Empty(t, s.calls)
}

func TestCandyMonitorHandlerReadFilters(t *testing.T) {
	for _, tc := range []struct{ op, path, status string }{
		{"policies", "/", "draft"}, {"policies", "/", "paused"}, {"policies", "/", "inactive"},
		{"runs", "/", "cancelling"}, {"actions", "/", "taken_over"},
		{"settings", "/", ""}, {"capabilities", "/", ""}, {"run", "/8", ""}, {"policy", "/8", ""}, {"action", "/8", ""},
	} {
		s := &monitorHandlerStub{}
		r := monitorHandlerRouter(s, tc.op)
		path := tc.path + "?timezone=Asia%2FShanghai"
		want := candy.MonitorCommand{Op: tc.op}
		if tc.status != "" {
			path += "&account_id=37&group_id=42&policy_id=5&page=4&page_size=100&status=" + tc.status
			want.AccountID, want.GroupID, want.PolicyID, want.Page, want.PageSize, want.Status = 37, 42, 5, 4, 100, tc.status
		} else if tc.path == "/8" {
			want.ID = 8
		}
		w := candyHTTP(r, "GET", path, "")
		require.Equal(t, 200, w.Code, tc.op)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.JSONEq(t, `{"code":0,"message":"success","data":{"enabled":false}}`, w.Body.String())
		require.Equal(t, []candy.MonitorCommand{want}, s.calls)
		require.Equal(t, int64(73), s.actor)
		if tc.status != "" {
			require.Equal(t, 200, candyHTTP(r, "GET", "/", "").Code)
			require.Equal(t, candy.MonitorCommand{Op: tc.op, Page: 1, PageSize: 20}, s.calls[1])
		} else {
			require.Equal(t, 400, candyHTTP(r, "GET", path+"&page=1", "").Code)
		}
	}
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "runs")
	for _, raw := range []string{"page=-1", "page_size=0", "page_size=101", "page=9223372036854775807", "page=01", "page=1&page=2", "admin_id=1", "owner=1", "origin=once", "status=queued", "status=removed", "timezone=x&timezone=y", "timezone=%zz", "timezone=" + strings.Repeat("x", 512)} {
		require.Equal(t, 400, candyHTTP(r, "GET", "/?"+raw, "").Code, raw)
	}
	for _, id := range []string{"0", "-1", "01", "+1", "1.0", "9007199254740992", "9223372036854775808"} {
		require.Equal(t, 400, candyHTTP(r, "GET", "/?account_id="+id, "").Code)
		require.Equal(t, 400, candyHTTP(monitorHandlerRouter(s, "action"), "GET", "/"+id, "").Code)
	}
	require.Equal(t, 400, candyHTTP(r, "GET", "/", "{}", func(req *http.Request) { req.ContentLength = -1 }).Code)
	require.Empty(t, s.calls)
}

func TestCandyMonitorHandlerInactiveOnlyFiltersPolicyLists(t *testing.T) {
	s := &monitorHandlerStub{}
	for _, op := range []string{"actions", "runs", "policy", "settings"} {
		require.Equal(t, 400, candyHTTP(monitorHandlerRouter(s, op), "GET", "/?status=inactive", "").Code, op)
	}
	r := monitorHandlerRouter(s, "policies")
	for _, query := range []string{"status=inactive&status=paused", "status=draft,paused", "status=Inactive"} {
		require.Equal(t, 400, candyHTTP(r, "GET", "/?"+query, "").Code, query)
	}
	require.Empty(t, s.calls)
}

func TestCandyMonitorHandlerRunReportRounds(t *testing.T) {
	for _, tc := range []struct {
		op, method, body, status string
		rounds                   []candy.Round
	}{
		{"run", "GET", "", "running", nil},
		{"cancel", "POST", monitorTestStop, "cancelled", []candy.Round{}},
		{"run", "GET", "", "running", []candy.Round{{Number: 1, Kind: "fixed", Status: "running"}}},
	} {
		report := candyTestReport()
		report.Status, report.Rounds = tc.status, tc.rounds
		run := &candy.MonitorRun{ID: 8, PolicyID: 9, AccountID: report.AccountID, Origin: "scheduled", Status: tc.status,
			Result: &candy.MonitorResult{ReportID: report.ID}, Report: report}
		s := &monitorHandlerStub{result: run}
		w := candyHTTP(monitorHandlerRouter(s, tc.op), tc.method, "/8", tc.body)
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "admin_id")
		require.Equal(t, 1, strings.Count(w.Body.String(), `"report":`))
		require.Equal(t, 1, strings.Count(w.Body.String(), `"rounds":`))
		var out struct {
			Data candy.MonitorRun `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotNil(t, out.Data.Report)
		require.NotNil(t, out.Data.Report.Rounds, tc.op)
		require.Equal(t, append([]candy.Round{}, tc.rounds...), out.Data.Report.Rounds)
		require.Equal(t, run.ID, out.Data.ID)
		require.Equal(t, run.PolicyID, out.Data.PolicyID)
		require.Equal(t, run.Origin, out.Data.Origin)
		require.Equal(t, run.Status, out.Data.Status)
		require.Equal(t, run.Result, out.Data.Result)
		require.Equal(t, report.ID, out.Data.Report.ID)
		require.Equal(t, report.Status, out.Data.Report.Status)
		require.Equal(t, report.Planned, out.Data.Report.Planned)
		require.Equal(t, tc.rounds, report.Rounds, "serialization mutated service data")
	}
	// A pending run or expired report has no detail to synthesize.
	s := &monitorHandlerStub{result: &candy.MonitorRun{ID: 8, Status: "pending"}}
	w := candyHTTP(monitorHandlerRouter(s, "run"), "GET", "/8", "")
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), `"report":`)
	require.NotContains(t, w.Body.String(), `"rounds":`)
}

func TestCandyMonitorHandlerSummaryScopeAndStrictJSON(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "summaries")
	const body = `{"account_ids":[1,2]}`
	for _, raw := range []string{
		"", "[]", "null", "{}", body + "{}", body + "null", "\u00a0" + body, body + "\u00a0",
		`{"account_ids":[]}`, `{"account_ids":null}`, `{"account_ids":[1,1]}`,
		`{"account_ids":[0]}`, `{"account_ids":[9007199254740992]}`, `{"account_ids":["1"]}`,
		`{"Account_ids":[1]}`, `{"account_ids":[1],"account\u005fids":[1]}`,
		`{"account_ids":[1],"admin_id":1}`, `{"account_ids":[1],"operation_id":"bad"}`,
		`{"account_ids":[1],"view":null}`, `{"account_ids":[1],"view":""}`,
		`{"account_ids":[1],"view":"Trend"}`, `{"account_ids":[1],"view":true}`,
		`{"account_ids":[1],"view":"trend","view":"trend"}`, `{"account_ids":[1],"view":["trend"]}`,
		`{"account_ids":[1],"view":"trend","admin_id":1}`, `{"account_ids":[1,1],"view":"trend"}`,
	} {
		require.Equal(t, 400, candyHTTP(r, "POST", "/", raw).Code, raw)
	}
	require.Equal(t, 400, candyHTTP(r, "POST", "/?owner=1", body).Code)
	var ids []string
	for i := 1; i <= 101; i++ {
		ids = append(ids, strconv.Itoa(i))
	}
	summary := func(n int) string { return `{"account_ids":[` + strings.Join(ids[:n], ",") + `]}` }
	require.Equal(t, 400, candyHTTP(r, "POST", "/", summary(101)).Code)
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", summary(100)).Code)
	require.Len(t, s.calls[0].AccountIDs, 100)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", body).Code)
	require.Equal(t, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{1, 2}}, s.calls[1])
	require.Equal(t, 200, candyHTTP(r, "POST", "/", `{"account_ids":[2,1],"view":"trend"}`).Code)
	require.Equal(t, candy.MonitorCommand{Op: "summaries", AccountIDs: []int64{2, 1}, SummaryView: "trend"}, s.calls[2])
}

func TestCandyMonitorHandlerPreviewAndFrozenScope(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "preview")
	for _, change := range [][2]string{
		{`"group_id":4,`, ""}, {`"group_id":4`, `"group_id":null`}, {`"account_ids":[21,34],`, ""},
		{"[21,34]", "[21,21]"}, {"[21,34]", "null"},
		{`"start_hour":0,`, ""}, {`"start_hour":0`, `"start_hour":null`}, {`"end_hour":24`, `"end_hour":25`},
		{`,"accept_unknown_cost":false`, ""}, {`"accept_unknown_cost":false`, `"accept_unknown_cost":null`},
		{"上海夜班", "  "}, {"上海夜班", strings.Repeat("糖", 65)}, {"上海夜班", `A\u0000B`}, {"上海夜班", "\xff"},
		{"Asia/Shanghai", "Local"}, {"Asia/Shanghai", "Not/AZone"}, {"gpt-5.4", "https://invalid.test"},
		{"medium", "ultra"}, {"random", "custom"}, {`"rounds":2`, `"rounds":21`}, {"360", "59"},
		{`"window_minutes":10`, `"window_minutes":4`}, {`"duration_days":7`, `"duration_days":31`},
		{`"daily_budget":8`, `"daily_budget":0`}, {`"name":`, `"admin_id":1,"name":`},
		{`"config":`, `"operation_id":"x","config":`},
	} {
		body := strings.Replace(monitorTestPreviewBody, change[0], change[1], 1)
		require.Equal(t, 400, candyHTTP(r, "POST", "/", body).Code, change[0])
	}
	wholeGroup := strings.Replace(monitorTestPreviewBody, "[21,34]", "[]", 1)
	require.Equal(t, 400, candyHTTP(r, "POST", "/", strings.Replace(wholeGroup, `"group_id":4`, `"group_id":0`, 1)).Code)
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", wholeGroup).Code)
	require.Equal(t, []int64{}, s.calls[0].Config.AccountIDs)
	require.Equal(t, int64(4), s.calls[0].Config.GroupID)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", monitorTestPreviewBody).Code)
	config := s.calls[1].Config
	require.Equal(t, candy.MonitorConfig{Name: "上海夜班", AccountIDs: []int64{21, 34}, GroupID: 4, Model: "gpt-5.4", Effort: "medium", Mode: "random", Rounds: 2, IntervalMinutes: 360, WindowMinutes: 10, Timezone: "Asia/Shanghai", EndHour: 24, DailyBudget: 8, DurationDays: 7}, config)

	s.calls = nil
	r = monitorHandlerRouter(s, "save-policy")
	edit := strings.Replace(monitorTestSave, `"version":0`, `"version":12`, 1)
	for _, body := range []string{edit, strings.Replace(monitorTestSave, "[21,34]", "[]", 1), strings.Replace(monitorTestSave, `"version":0,`, "", 1), strings.Replace(monitorTestSave, monitorTestPreview, "", 1)} {
		require.Equal(t, 400, candyHTTP(r, "POST", "/", body).Code)
	}
	require.Equal(t, 400, candyHTTP(r, "PUT", "/8", monitorTestSave).Code)
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", monitorTestSave).Code)
	require.Equal(t, 200, candyHTTP(r, "PUT", "/8", edit).Code)
	want := candy.MonitorCommand{Op: "save-policy", OperationID: candyTestID, PreviewID: monitorTestPreview, Config: config}
	require.Equal(t, want, s.calls[0])
	want.ID, want.Version = 8, 12
	require.Equal(t, want, s.calls[1])
}

func TestCandyMonitorHandlerPreviewBindsExistingPolicyVersion(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "preview")
	with := func(fields string) string { return `{` + monitorTestConfig + `,` + fields + `}` }
	for _, fields := range []string{
		`"policy_id":8`, `"version":12`, `"policy_id":null,"version":12`, `"policy_id":8,"version":null`,
		`"policy_id":null`, `"version":null`, `"policy_id":null,"version":null`,
		`"policy_id":0,"version":12`, `"policy_id":8,"version":0`, `"policy_id":-8,"version":12`, `"policy_id":8,"version":-12`,
		`"policy_id":9007199254740992,"version":12`, `"policy_id":8,"version":9007199254740992`,
		`"policy_id":"8","version":12`, `"policy_id":8,"version":1.2`, `"policy_id":8,"version":12,"version":13`,
		`"id":8,"version":12`, `"policy_id":8,"version":12,"admin_id":73`,
	} {
		w := candyHTTP(r, "POST", "/", with(fields))
		require.Equal(t, 400, w.Code, fields)
		require.Contains(t, w.Body.String(), "CANDY_MONITOR_INVALID")
	}
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", monitorTestPreviewBody).Code)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", with(`"policy_id":8,"version":12`)).Code)
	require.Len(t, s.calls, 2)
	want := candy.MonitorCommand{Op: "preview", Config: s.calls[0].Config}
	require.Equal(t, want, s.calls[0])
	want.ID, want.Version = 8, 12
	require.Equal(t, want, s.calls[1])
}

func TestCandyMonitorHandlerSettingsAllowlist(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "update-settings")
	for _, change := range [][2]string{
		{"10000", "10001"}, {"10000", "0"}, {"100,", "101,"}, {"100,", "0,"}, {"8}", "9}"}, {"8}", "0}"},
		{`"enabled":true,`, ""}, {`"enabled":true`, `"enabled":false`},
		{`"allow_removal":true,`, ""}, {`"allow_removal":true,"allow_auto_restore":false`, `"allow_removal":false,"allow_auto_restore":true`},
		{`"allow_auto_restore":false,`, ""}, {`"version":2`, `"version":0`},
		{`"version":2`, `"version":2,"guard_ready":true`},
	} {
		body := strings.Replace(monitorTestSettings, change[0], change[1], 1)
		require.Equal(t, 400, candyHTTP(r, "PUT", "/", body).Code, body)
	}
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "PUT", "/", monitorTestSettings).Code)
	require.Equal(t, candy.MonitorCommand{Op: "update-settings", OperationID: candyTestID, Version: 2, Settings: candy.MonitorSettings{Version: 2, Enabled: true, AllowRemoval: true, DailyBudget: 10000, AccountBudget: 100, Concurrency: 8}}, s.calls[0])
}

func TestCandyMonitorHandlerActionAuthorizationAndReplay(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "preview-action")
	for _, body := range []string{"null", "[]", "", monitorTestStop, `{"admin_id":1}`} {
		require.Equal(t, 400, candyHTTP(r, "POST", "/9", body).Code)
	}
	require.Equal(t, 200, candyHTTP(r, "POST", "/9", "{}").Code)
	require.Equal(t, []candy.MonitorCommand{{Op: "preview-action", ID: 9}}, s.calls)
	for _, op := range []string{"enable", "arm-removal", "authorize-retest", "authorize-restore", "restore", "take-over", "pause", "observe-once", "disarm-removal", "revoke-retest", "revoke-restore", "retry-sync"} {
		s.calls = nil
		r = monitorHandlerRouter(s, op)
		body, approval := monitorTestConfirmed, monitorTestPreview
		switch op {
		case "pause", "observe-once", "disarm-removal", "revoke-retest", "revoke-restore", "retry-sync":
			body, approval = monitorTestWrite, ""
		default:
			require.Equal(t, 400, candyHTTP(r, "POST", "/9", monitorTestWrite).Code)
		}
		for _, bad := range []string{
			strings.Replace(body, candyTestID, strings.ToUpper(candyTestID), 1),
			strings.Replace(body, "-45fd-", "-15fd-", 1), strings.Replace(body, `"version":2`, `"version":0`, 1),
			strings.Replace(monitorTestConfirmed, monitorTestPreview, "bad-id", 1),
			strings.Replace(monitorTestConfirmed, `"`+monitorTestPreview+`"`, "null", 1),
		} {
			require.Equal(t, 400, candyHTTP(r, "POST", "/9", bad).Code, op)
		}
		for _, key := range []string{"admin_id", "owner", "id", "account_id", "origin", "model", "group_id", "status", "prompt", "expected"} {
			bad := strings.Replace(body, `}`, `,"`+key+`":"untrusted"}`, 1)
			require.Equal(t, 400, candyHTTP(r, "POST", "/9", bad).Code, op)
		}
		require.Empty(t, s.calls)
		want := candy.MonitorCommand{Op: op, ID: 9, OperationID: candyTestID, Version: 2, PreviewID: approval}
		for range 2 {
			require.Equal(t, 200, candyHTTP(r, "POST", "/9", body).Code, op)
		}
		require.Equal(t, []candy.MonitorCommand{want, want}, s.calls)
		require.Equal(t, "admin.candy_monitor."+strings.ReplaceAll(op, "-", "_"), s.action)
		require.Equal(t, map[string]any{"result": "ok"}, s.extra)
		if approval == "" {
			require.Equal(t, 200, candyHTTP(r, "POST", "/9", strings.Replace(body, `}`, `,"preview_id":""}`, 1)).Code)
		}
	}
}

func TestCandyMonitorHandlerBoundedUpload(t *testing.T) {
	s := &monitorHandlerStub{}
	r := monitorHandlerRouter(s, "emergency-stop")
	limit := monitorTestStop + strings.Repeat(" ", monitorBodyLimit-len(monitorTestStop))
	chunked := func(req *http.Request) { req.ContentLength = -1 }
	for _, setup := range []func(*http.Request){func(*http.Request) {}, chunked} {
		require.Equal(t, 413, candyHTTP(r, "POST", "/", limit+" ", setup).Code)
	}
	for _, setup := range []func(*http.Request){
		func(req *http.Request) { req.Header.Set("Content-Encoding", "gzip") },
		func(req *http.Request) { req.Header.Set("Content-Type", "text/plain") },
		func(req *http.Request) { req.Header.Set("Content-Type", "application/json;charset=latin1") },
		func(req *http.Request) { req.Header.Add("Content-Type", "application/json") },
		func(req *http.Request) {
			req.Header.Add("Content-Encoding", "identity")
			req.Header.Add("Content-Encoding", "gzip")
		},
	} {
		require.Equal(t, 400, candyHTTP(r, "POST", "/", monitorTestStop, setup).Code)
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{io.ErrUnexpectedEOF, 400}, {os.ErrDeadlineExceeded, 408}, {context.Canceled, httputil.StatusClientClosedRequest}} {
		w := candyHTTP(r, "POST", "/", monitorTestStop, chunked, func(req *http.Request) { req.Body = io.NopCloser(io.MultiReader(req.Body, failingCandyReader{tc.err})) })
		require.Equal(t, tc.status, w.Code)
	}
	ctx, release := httputil.WithRequestBodyMemoryBudget(t.Context(), httputil.NewBodyMemoryBudget(1))
	defer release()
	w := candyHTTP(r, "POST", "/", monitorTestStop, chunked, func(req *http.Request) { *req = *req.WithContext(ctx) })
	require.Equal(t, 503, w.Code)
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", "/", limit, chunked).Code)
}

func TestCandyMonitorHandlerOnlyValidatedStopSurvivesDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	disconnected := func(req *http.Request) { *req = *req.WithContext(ctx) }
	s := &monitorHandlerStub{}
	require.Equal(t, httputil.StatusClientClosedRequest, candyHTTP(monitorHandlerRouter(s, "restore"), "POST", "/8", monitorTestConfirmed, disconnected).Code)
	require.Empty(t, s.calls)
	for _, tc := range []struct {
		op, path string
		id       int64
	}{{"cancel", "/8", 8}, {"emergency-stop", "/", 0}} {
		s.calls = nil
		r := monitorHandlerRouter(s, tc.op)
		require.Equal(t, 400, candyHTTP(r, "POST", tc.path, monitorTestWrite).Code)
		require.Equal(t, httputil.StatusClientClosedRequest, candyHTTP(r, "POST", tc.path, monitorTestStop, disconnected).Code)
		require.Empty(t, s.calls)
		// Disconnect after authentication and complete body validation, as
		// soon as the service starts writing the stop intent.
		connected, closePanel := context.WithCancel(t.Context())
		s.onExecute = closePanel
		require.Equal(t, 200, candyHTTP(r, "POST", tc.path, monitorTestStop, func(req *http.Request) { *req = *req.WithContext(connected) }).Code)
		closePanel()
		require.Equal(t, []candy.MonitorCommand{{Op: tc.op, ID: tc.id, OperationID: candyTestID}}, s.calls)
		require.NoError(t, s.ctxErr)
		require.False(t, s.deadline.IsZero())
		require.LessOrEqual(t, time.Until(s.deadline), 5*time.Second)
	}
}

func TestCandyMonitorHandlerSanitizesErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		reason string
	}{
		{candy.ErrInvalid, 400, "CANDY_MONITOR_INVALID"}, {candy.ErrNotFound, 404, "CANDY_MONITOR_NOT_FOUND"},
		{candy.ErrConflict, 409, "CANDY_MONITOR_CONFLICT"}, {candy.ErrUnavailable, 503, "CANDY_MONITOR_UNAVAILABLE"},
		{errors.New("private"), 503, "CANDY_MONITOR_UNAVAILABLE"},
	} {
		s := &monitorHandlerStub{err: fmt.Errorf("secret %s: %w", candyTestID, tc.err)}
		w := candyHTTP(monitorHandlerRouter(s, "restore"), "POST", "/8", monitorTestConfirmed)
		require.Equal(t, tc.status, w.Code)
		require.Contains(t, w.Body.String(), tc.reason)
		require.NotContains(t, w.Body.String(), "secret")
		require.NotContains(t, w.Body.String(), candyTestID)
		require.NotContains(t, w.Body.String(), monitorTestPreview)
		require.NotContains(t, w.Body.String(), "enabled")
		require.Equal(t, map[string]any{"error_code": tc.reason}, s.extra)
	}
}
