//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	candyTestID   = "54e41e7c-e21a-45fd-81e4-a62496ffe59b"
	candyTestBase = "/api/v1/admin/accounts/42/candy-evaluations"
	candyTestPath = candyTestBase + "/" + candyTestID
	candyTestBody = `{"report_id":"` + candyTestID + `","model":"gpt-5.4","effort":"medium","mode":"mixed","rounds":5}`
)

type candyHandlerStub struct {
	calls             []string
	key               candy.Key
	plan              candy.Report
	round, page, size int
	opts              candy.Options
	report            *candy.Report
	items             []candy.Report
	total             int64
	err               error
}

func (s *candyHandlerStub) record(action string, key candy.Key) {
	s.calls = append(s.calls, action)
	s.key = key
}

func (s *candyHandlerStub) Options(_ context.Context, account, admin int64) (candy.Options, error) {
	s.record("options", candy.Key{AccountID: account, AdminID: admin})
	return s.opts, s.err
}

func (s *candyHandlerStub) Create(_ context.Context, plan candy.Report) (*candy.Report, error) {
	s.record("create", plan.Key())
	s.plan = plan
	return s.report, s.err
}

func (s *candyHandlerStub) RunRound(_ context.Context, key candy.Key, n int) (*candy.Report, error) {
	s.record("run", key)
	s.round = n
	return s.report, s.err
}

func (s *candyHandlerStub) Cancel(_ context.Context, key candy.Key) (*candy.Report, error) {
	s.record("cancel", key)
	return s.report, s.err
}

func (s *candyHandlerStub) Get(_ context.Context, key candy.Key) (*candy.Report, error) {
	s.record("get", key)
	return s.report, s.err
}

func (s *candyHandlerStub) List(_ context.Context, account, admin int64, page, size int) ([]candy.Report, int64, error) {
	s.record("list", candy.Key{AccountID: account, AdminID: admin})
	s.page, s.size = page, size
	return s.items, s.total, s.err
}

func candyAdminSession(c *gin.Context) {
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 73})
	c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
	c.Set("auth_method", service.AuditAuthMethodJWT)
}

func candyTestRouter(svc *candyHandlerStub, guards ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(guards...)
	h := &CandyEvaluationHandler{service: svc}
	g := r.Group("/api/v1/admin/accounts/:id/candy-evaluations")
	g.GET("/options", h.Options)
	g.POST("", h.Create)
	g.POST("/:report_id/rounds/:round", h.RunRound)
	g.POST("/:report_id/cancel", h.Cancel)
	g.GET("", h.List)
	g.GET("/:report_id", h.Get)
	g.GET("/:report_id/export", h.Export)
	return r
}

func candyHTTP(r *gin.Engine, method, path, body string, setup ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for _, f := range setup {
		f(req)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestCandyHandlerRequiresAdminSessionForEveryOperation(t *testing.T) {
	scoped := func(full, asJWT bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			candyAdminSession(c)
			if !asJWT {
				c.Set("auth_method", service.AuditAuthMethodAdminAPIKey)
			}
			p := &adminaccess.Principal{CreatorID: 73, Policy: adminaccess.Policy{FullAccess: full,
				Rules: []adminaccess.Rule{{Permissions: []string{"accounts.read"}, AllGroups: true}}}}
			c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), p))
		}
	}
	for _, tc := range []struct {
		name  string
		code  int
		guard gin.HandlerFunc
	}{
		{"anonymous", 401, func(*gin.Context) {}},
		{"missing_subject", 401, func(c *gin.Context) { c.Set("auth_method", "jwt") }},
		{"user", 403, func(c *gin.Context) { candyAdminSession(c); c.Set(string(middleware.ContextKeyUserRole), "user") }},
		{"legacy_admin_key", 403, func(c *gin.Context) { candyAdminSession(c); c.Set("auth_method", service.AuditAuthMethodAdminAPIKey) }},
		{"accounts_read", 403, scoped(false, false)},
		{"full_access", 403, scoped(true, false)},
		{"mixed_principal", 403, scoped(true, true)},
		{"mixed_header", 403, func(c *gin.Context) { candyAdminSession(c); c.Request.Header.Set("X-Api-Key", "fixture") }},
		{"unacknowledged", 423, func(c *gin.Context) {
			candyAdminSession(c)
			middleware.AdminComplianceGuard(&service.SettingService{})(c)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &candyHandlerStub{}
			r := candyTestRouter(s, tc.guard)
			for _, route := range []struct{ method, path, body string }{
				{"GET", candyTestBase + "/options", ""},
				{"POST", candyTestBase, candyTestBody},
				{"POST", candyTestPath + "/rounds/1", ""},
				{"POST", candyTestPath + "/cancel", ""},
				{"GET", candyTestBase, ""},
				{"GET", candyTestPath, ""},
				{"GET", candyTestPath + "/export", ""},
			} {
				w := candyHTTP(r, route.method, route.path, route.body)
				require.Equal(t, tc.code, w.Code, "%s %s", route.method, route.path)
				if tc.code == 423 {
					require.Contains(t, w.Body.String(), "ADMIN_COMPLIANCE_ACK_REQUIRED")
				}
			}
			require.Empty(t, s.calls)
		})
	}
}

func TestCandyHandlerRejectsUntrustedPlanFields(t *testing.T) {
	s := &candyHandlerStub{}
	r := candyTestRouter(s, candyAdminSession)
	replace := func(a, b string) string { return strings.Replace(candyTestBody, a, b, 1) }
	invalid := []string{
		"", "{}", "[]", "null", candyTestBody + candyTestBody, candyTestBody + "null", candyTestBody + "x",
		replace(`"model":`, `"Model":`), replace(`"model":`, `"model":"gpt-5.4","mo\u0064el":`),
		replace(`"rounds":5`, `"rounds":5,"rounds":5`),
		replace(`"model":"gpt-5.4",`, ""), replace(`"effort":"medium",`, ""), replace(`,"rounds":5`, ""),
		replace(`"mixed"`, `null`), replace("mixed", "repeat"), replace("mixed", "MIXED"),
		replace("medium", "ultra"), replace("medium", "unknown"), replace("medium", " high"),
		replace("gpt-5.4", ""), replace("gpt-5.4", "gpt-5.4 "), replace("gpt-5.4", "https://invalid.example"),
		replace("gpt-5.4", strings.Repeat("x", 129)), replace("gpt-5.4", "\xff"), replace("gpt-5.4", `gpt\u0000`),
		replace(candyTestID, strings.ToUpper(candyTestID)), replace(candyTestID, strings.ReplaceAll(candyTestID, "-", "")),
		replace("-45fd-", "-15fd-"), replace("-81e4-", "-01e4-"), replace(candyTestID, ""),
	}
	for _, n := range []string{"0", "-1", "21", "1.2", "1.0", "1e0", `"1"`, "true", "null", "18446744073709551616"} {
		invalid = append(invalid, replace(`"rounds":5`, `"rounds":`+n))
	}
	for _, key := range []string{"prompt", "numbers", "expected", "answer", "circles", "stars", "status", "url", "account_id", "admin_id", "upstream_model", "stream", "dispatch_uncertain"} {
		invalid = append(invalid, replace("}", `,"`+key+`":"unexpected-content"}`))
	}
	for i, body := range invalid {
		w := candyHTTP(r, "POST", candyTestBase, body)
		require.Equal(t, 400, w.Code, "case %d", i)
		require.Contains(t, w.Body.String(), "CANDY_INVALID_REQUEST")
		require.NotContains(t, w.Body.String(), "unexpected-content")
	}
	require.Empty(t, s.calls)
}

func TestCandyHandlerRejectsInvalidPathQueryAndBodies(t *testing.T) {
	s := &candyHandlerStub{}
	r := candyTestRouter(s, candyAdminSession)
	for _, id := range []string{"0", "-1", "+1", "01", "1.0", "9223372036854775808"} {
		w := candyHTTP(r, "GET", strings.Replace(candyTestBase, "/42/", "/"+id+"/", 1), "")
		require.Equal(t, 400, w.Code)
	}
	for _, id := range []string{"invalid", strings.ToUpper(candyTestID), strings.Replace(candyTestID, "45fd", "15fd", 1), strings.Replace(candyTestID, "81e4", "c1e4", 1)} {
		path := candyTestBase + "/" + id
		require.Equal(t, 400, candyHTTP(r, "GET", path, "").Code)
		require.Equal(t, 400, candyHTTP(r, "GET", path+"/export", "").Code)
		require.Equal(t, 400, candyHTTP(r, "POST", path+"/rounds/1", "").Code)
		require.Equal(t, 400, candyHTTP(r, "POST", path+"/cancel", "").Code)
	}
	for _, round := range []string{"0", "-1", "+1", "01", "1.0", "21", "99999999999999999999"} {
		require.Equal(t, 400, candyHTTP(r, "POST", candyTestPath+"/rounds/"+round, "").Code)
	}
	for _, q := range []string{"page=0", "page=-1", "page=1.5", "page=1&page=2", "page_size=", "page_size=101", "page=9223372036854775807", "limit=1", "timezone=UTC&timezone=X", "admin_id=1", "timezone=%zz", "x=" + strings.Repeat("a", 512)} {
		require.Equal(t, 400, candyHTTP(r, "GET", candyTestBase+"?"+q, "").Code)
	}
	require.Equal(t, 400, candyHTTP(r, "GET", candyTestPath+"?page=2", "").Code)
	require.Equal(t, 400, candyHTTP(r, "GET", candyTestBase+"/options?account_id=1", "").Code)
	require.Equal(t, 400, candyHTTP(r, "POST", candyTestBase+"?rounds=1", candyTestBody).Code)
	for _, suffix := range []string{"/rounds/1", "/cancel"} {
		require.Equal(t, 400, candyHTTP(r, "POST", candyTestPath+suffix+"?prompt=altered", "").Code)
		for _, body := range []string{`{"answer":1}`, "{}", " ", "null"} {
			require.Equal(t, 400, candyHTTP(r, "POST", candyTestPath+suffix, body).Code)
			require.Equal(t, 400, candyHTTP(r, "POST", candyTestPath+suffix, body, func(req *http.Request) { req.ContentLength = -1 }).Code)
		}
	}
	require.Equal(t, 400, candyHTTP(r, "GET", candyTestPath, "{}").Code)
	require.Empty(t, s.calls)
}

func candyTestReport() *candy.Report {
	return &candy.Report{ID: candyTestID, AccountID: 42, AdminID: 73, Model: "gpt-5.4", UpstreamModel: "gpt-5.5", Effort: "medium", Mode: "mixed", Planned: 5, Status: "running"}
}

func TestCandyRateLimitReportNegotiation(t *testing.T) {
	report := candyTestReport()
	detail := &candy.RateLimit{Source: "http_429", Kind: "credit"}
	report.Rounds = []candy.Round{{Number: 1, Status: "failed", Called: true, ErrorCode: "rate_limited", RateLimit: detail}}
	manual := candyTestRouter(&candyHandlerStub{report: report}, candyAdminSession)
	monitor := &monitorHandlerStub{result: &candy.MonitorRun{ID: 8, Report: report}}
	for _, route := range []struct {
		r                  *gin.Engine
		method, path, body string
	}{
		{manual, "GET", candyTestPath, ""},
		{manual, "GET", candyTestPath + "/export", ""},
		{manual, "POST", candyTestPath + "/rounds/1", ""},
		{manual, "POST", candyTestPath + "/cancel", ""},
		{monitorHandlerRouter(monitor, "run"), "GET", "/8", ""},
		{monitorHandlerRouter(monitor, "cancel"), "POST", "/8", monitorTestStop},
	} {
		for _, accept := range []string{"", "application/json, text/plain, */*", "application/json; candy-rate-limit=2", "application/json; candy-rate-limit=1"} {
			w := candyHTTP(route.r, route.method, route.path, route.body, func(req *http.Request) {
				req.Header.Set("Accept", accept)
			})
			require.Equal(t, 200, w.Code, route.path)
			require.Contains(t, w.Body.String(), `"error_code":"rate_limited"`)
			require.Equal(t, accept == "application/json; candy-rate-limit=1", strings.Contains(w.Body.String(), `"rate_limit":`))
			require.Equal(t, accept == "application/json; candy-rate-limit=1", strings.Contains(w.Body.String(), `"rate_limit_schema":1`))
			require.Equal(t, 1, strings.Count(w.Body.String(), `"rounds":`))
			require.Same(t, detail, report.Rounds[0].RateLimit)
		}
	}
}

func TestCandyHandlerBoundsBodyAndRejectsOverload(t *testing.T) {
	s := &candyHandlerStub{report: candyTestReport()}
	r := candyTestRouter(s, candyAdminSession)
	limitBody := candyTestBody + strings.Repeat(" ", candyPlanLimit-len(candyTestBody))
	chunked := func(req *http.Request) { req.ContentLength = -1 }
	for _, setup := range []func(*http.Request){func(*http.Request) {}, chunked} {
		w := candyHTTP(r, "POST", candyTestBase, limitBody+" ", setup)
		require.Equal(t, 413, w.Code)
		require.Contains(t, w.Body.String(), "CANDY_BODY_TOO_LARGE")
	}
	for _, setup := range []func(*http.Request){
		func(req *http.Request) { req.Header.Set("Content-Encoding", "gzip") },
		func(req *http.Request) { req.Header.Set("Content-Type", "text/plain") },
	} {
		require.Equal(t, 400, candyHTTP(r, "POST", candyTestBase, candyTestBody, setup).Code)
	}
	exhausted, release := httputil.WithRequestBodyMemoryBudget(t.Context(), httputil.NewBodyMemoryBudget(1))
	defer release()
	w := candyHTTP(r, "POST", candyTestBase, candyTestBody, chunked, func(req *http.Request) { *req = *req.WithContext(exhausted) })
	require.Equal(t, 503, w.Code)
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "CANDY_BUSY")
	require.Empty(t, s.calls)
	require.Equal(t, 200, candyHTTP(r, "POST", candyTestBase, limitBody, chunked).Code)
	require.Equal(t, []string{"create"}, s.calls)
}

func TestCandyHandlerReportContracts(t *testing.T) {
	report := candyTestReport()
	s := &candyHandlerStub{report: report}
	r := candyTestRouter(s, candyAdminSession)
	const tz = "?timezone=Asia%2FShanghai"
	w := candyHTTP(r, "GET", candyTestBase+"/options"+tz, "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"models":[]`)
	require.Equal(t, candy.Key{AccountID: 42, AdminID: 73}, s.key)
	s.opts.Models = []candy.Model{{ID: report.Model, UpstreamModel: report.UpstreamModel, Efforts: []string{"medium"}}}
	w = candyHTTP(r, "GET", candyTestBase+"/options", "")
	require.Contains(t, w.Body.String(), `"upstream_model":"gpt-5.5"`)
	w = candyHTTP(r, "GET", candyTestBase+tz, "")
	require.JSONEq(t, `{"code":0,"message":"success","data":{"page":1,"page_size":10,"pages":1,"items":[],"total":0}}`, w.Body.String())
	require.Equal(t, candy.Key{AccountID: 42, AdminID: 73}, s.key)
	w = candyHTTP(r, "POST", candyTestBase, candyTestBody)
	require.Equal(t, 200, w.Code)
	require.Equal(t, candy.Report{ID: candyTestID, AccountID: 42, AdminID: 73, Model: "gpt-5.4", Effort: "medium", Mode: "mixed", Planned: 5}, s.plan)
	require.Contains(t, w.Body.String(), `"rounds":[]`)
	require.NotContains(t, w.Body.String(), "admin_id")
	require.Contains(t, w.Body.String(), `"accuracy":null`)

	answer := "9223372036854775807"
	zero := int64(0)
	report.Rounds = []candy.Round{
		{Number: 1, Kind: "fixed", Status: "incorrect", Called: true, Answer: &answer, Output: "FINAL_ANSWER: " + answer, InputTokens: &zero},
		{Number: 2, Kind: "random", Status: "failed", Called: true, ErrorCode: "unauthorized"},
		{Number: 3, Kind: "random", Status: "failed", DispatchUncertain: true, ErrorCode: "interrupted"},
	}
	report.Summarize()
	s.items, s.total = []candy.Report{*report}, 13
	w = candyHTTP(r, "GET", candyTestBase+tz+"&page=2&page_size=10", "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, 2, s.page)
	require.Equal(t, 10, s.size)
	require.Contains(t, w.Body.String(), `"pages":2`)
	require.NotContains(t, w.Body.String(), `"rounds"`)
	require.NotContains(t, w.Body.String(), "FINAL_ANSWER")
	require.NotContains(t, w.Body.String(), "admin_id")
	require.Len(t, s.items[0].Rounds, 3)
	var detail string
	for _, route := range []struct{ method, suffix string }{
		{"POST", "/rounds/2"}, {"GET", tz}, {"GET", "/export" + tz}, {"POST", "/cancel"},
	} {
		w = candyHTTP(r, route.method, candyTestPath+route.suffix, "")
		require.Equal(t, 200, w.Code)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, report.Key(), s.key)
		require.NotContains(t, w.Body.String(), "admin_id")
		require.Contains(t, w.Body.String(), `"answer":"9223372036854775807"`)
		require.Contains(t, w.Body.String(), `"input_tokens":0`)
		require.Contains(t, w.Body.String(), `"answer":null`)
		require.Contains(t, w.Body.String(), `"dispatch_uncertain":1`)
		require.Contains(t, w.Body.String(), `"error_code":"unauthorized"`)
		if detail == "" {
			detail = w.Body.String()
		} else {
			require.JSONEq(t, detail, w.Body.String())
		}
	}
	require.Equal(t, 2, s.round)
	require.Equal(t, []string{"options", "options", "list", "create", "list", "run", "get", "get", "cancel"}, s.calls)
}

func TestCandyHandlerFailClosedOnMismatchedOwnership(t *testing.T) {
	for _, field := range []string{"admin", "account", "report"} {
		item := *candyTestReport()
		switch field {
		case "admin":
			item.AdminID++
		case "account":
			item.AccountID++
		case "report":
			item.ID = "c13d8d77-9e5a-4dfe-8aa0-9ecf5d395a65"
		}
		s := &candyHandlerStub{report: &item, items: []candy.Report{item}, total: 1}
		r := candyTestRouter(s, candyAdminSession)
		w := candyHTTP(r, "GET", candyTestPath+"/export", "")
		require.Equal(t, 404, w.Code)
		require.NotContains(t, w.Body.String(), item.ID)
		if field != "report" {
			require.Equal(t, 404, candyHTTP(r, "GET", candyTestBase, "").Code)
		}
	}
}

func TestCandyHandlerSafeErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		reason string
	}{
		{candy.ErrInvalid, 400, "CANDY_INVALID_REQUEST"},
		{candy.ErrNotFound, 404, "CANDY_NOT_FOUND"},
		{candy.ErrConflict, 409, "CANDY_CONFLICT"},
		{candy.ErrUnavailable, 409, "CANDY_UNAVAILABLE"},
		{candy.ErrCancelled, 409, "CANDY_CANCELLED"},
		{candy.ErrRandomSource, 503, "CANDY_RANDOM_SOURCE"},
		{errors.New("unconfirmed"), 500, "CANDY_INTERNAL"},
	} {
		s := &candyHandlerStub{err: fmt.Errorf("internal-detail: %w", tc.err), report: candyTestReport()}
		w := candyHTTP(candyTestRouter(s, candyAdminSession), "POST", candyTestPath+"/rounds/1", "")
		require.Equal(t, tc.status, w.Code)
		require.NotContains(t, w.Body.String(), "internal-detail")
		require.NotContains(t, w.Body.String(), candyTestID)
		var errResponse struct {
			Code   int    `json:"code"`
			Reason string `json:"reason"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errResponse))
		require.Equal(t, tc.status, errResponse.Code)
		require.Equal(t, tc.reason, errResponse.Reason)
		require.Equal(t, []string{"run"}, s.calls)
	}
}

func TestCandyHandlerRejectsIncompleteUploadsAndDisconnectedRequests(t *testing.T) {
	s := &candyHandlerStub{}
	r := candyTestRouter(s, candyAdminSession)
	for _, tc := range []struct {
		err    error
		status int
	}{
		{io.ErrUnexpectedEOF, 400},
		{os.ErrDeadlineExceeded, 408},
		{context.Canceled, httputil.StatusClientClosedRequest},
	} {
		w := candyHTTP(r, "POST", candyTestBase, candyTestBody, func(req *http.Request) {
			req.Body = io.NopCloser(io.MultiReader(req.Body, failingCandyReader{tc.err}))
			req.ContentLength = -1
		})
		require.Equal(t, tc.status, w.Code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := candyHTTP(r, "POST", candyTestPath+"/rounds/1", "", func(req *http.Request) {
		*req = *req.WithContext(ctx)
	})
	require.Equal(t, httputil.StatusClientClosedRequest, w.Code)
	require.Empty(t, s.calls)
}

type failingCandyReader struct{ err error }

func (r failingCandyReader) Read([]byte) (int, error) { return 0, r.err }

func TestCandyHandlerCancelCanPersistAfterDisconnect(t *testing.T) {
	s := &candyHandlerStub{report: candyTestReport()}
	s.report.Status = "cancelled"
	r := candyTestRouter(s, candyAdminSession)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	disconnected := func(req *http.Request) { *req = *req.WithContext(ctx) }
	w := candyHTTP(r, "POST", candyTestPath+"/cancel", "{}", disconnected)
	require.Equal(t, 400, w.Code)
	require.Empty(t, s.calls)
	w = candyHTTP(r, "POST", candyTestPath+"/cancel", "", disconnected)
	require.Equal(t, 200, w.Code)
	require.Equal(t, []string{"cancel"}, s.calls)
	require.Equal(t, s.report.Key(), s.key)
}

func TestCandyHandlerBoundaryPlansAndAuditSummary(t *testing.T) {
	s := &candyHandlerStub{report: candyTestReport()}
	var summary any
	var action string
	r := candyTestRouter(s, candyAdminSession, func(c *gin.Context) {
		c.Next()
		summary, _ = c.Get("audit_extra")
		action = c.GetString("audit_action")
	})
	for _, tc := range []struct {
		mode string
		n    int
	}{{"fixed", 1}, {"mixed", 1}, {"random", 20}} {
		s.report.Mode, s.report.Planned = tc.mode, tc.n
		body := strings.NewReplacer("mixed", tc.mode, `"rounds":5`, fmt.Sprintf(`"rounds":%d`, tc.n)).Replace(candyTestBody)
		require.Equal(t, 200, candyHTTP(r, "POST", candyTestBase, body).Code)
		require.Equal(t, s.report.Mode, s.plan.Mode)
		require.Equal(t, s.report.Planned, s.plan.Planned)
		require.Equal(t, "admin.accounts.candy_evaluations.create", action)
		require.Equal(t, map[string]any{"result": "running", "requested_count": tc.n}, summary)
	}
	s.report.Rounds = []candy.Round{{Output: "response text"}}
	require.Equal(t, 200, candyHTTP(r, "GET", candyTestPath+"/export", "").Code)
	require.Equal(t, "admin.accounts.candy_evaluations.export", action)
	require.Equal(t, map[string]any{"result": "running"}, summary)
	require.Equal(t, 400, candyHTTP(r, "POST", candyTestPath+"/rounds/20", "invalid payload").Code)
	require.Equal(t, map[string]any{"error_code": "CANDY_INVALID_REQUEST"}, summary)
	require.Equal(t, 200, candyHTTP(r, "POST", candyTestPath+"/rounds/20", "").Code)
	require.Equal(t, 20, s.round)
}
