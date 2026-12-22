//go:build unit

package middleware

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorAuditSummaryOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &auditCaptureRepository{}
	audit := service.NewAuditLogService(repo, nil)
	audit.Start()
	endpoints := []struct{ method, suffix string }{
		{"GET", "/capabilities"}, {"GET", "/settings"}, {"GET", "/policies"}, {"GET", "/policies/:id"},
		{"GET", "/runs"}, {"GET", "/runs/:id"}, {"GET", "/actions"}, {"GET", "/actions/:id"},
		{"POST", "/summaries/query"}, {"POST", "/policies/preview"}, {"POST", "/actions/:id/preview"},
		{"PUT", "/settings"}, {"PUT", "/policies/:id"}, {"POST", "/runs/:id/cancel"},
		{"POST", "/emergency-stop"}, {"POST", "/actions/:id/restore"},
	}
	key := &service.ScopedAdminKey{ID: "key-7", CreatedBy: 7}
	key.Name = "never-save-key-name"
	for _, endpoint := range endpoints {
		router := gin.New()
		router.Use(RequestLogger(), gin.HandlerFunc(NewAuditLogMiddleware(audit)))
		template := candyMonitorRoute + endpoint.suffix
		router.Handle(endpoint.method, template, func(c *gin.Context) {
			require.Equal(t, template, requestLogPath(c))
			SetAuditExtra(c, map[string]any{"error_code": "CANDY_MONITOR_INVALID", "operation_id": "never-save", "preview_id": "never-save", "prompt": "never-save", "output": "never-save"})
			c.Status(400)
			recordAdminKeyRequest(c, audit, key)
		})
		path := strings.Replace(template, ":id", "never-save-param", 1)
		req := httptest.NewRequest(endpoint.method, path+"?status=never-save", strings.NewReader(`{"operation_id":"never-save","config":{"name":"never-save"}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer never-save-secret-token")
		req.Header.Set("User-Agent", "never-save-user-agent")
		req.Header.Set("X-Api-Key", "never-save-key")
		req.Header.Set("X-Request-ID", "never-save-request-id")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 400, w.Code)
		require.NotContains(t, w.Header().Get("X-Request-ID"), "never-save")
	}
	audit.Stop()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.logs, 2*len(endpoints))
	for _, entry := range repo.logs {
		raw, err := json.Marshal(entry)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "never-save")
		require.Contains(t, entry.Path, candyMonitorRoute+"/")
		require.Empty(t, entry.CredentialMasked)
		require.Empty(t, entry.UserAgent)
		if entry.Action == "admin.api_key.request" {
			require.Equal(t, map[string]any{"admin_key_id": "key-7", "full_access": false}, entry.Extra)
		} else {
			require.True(t, strings.HasPrefix(entry.Action, "admin.candy_monitor."), entry.Action)
			require.Equal(t, "<credential-bearing body omitted>", entry.RequestBody)
			require.Equal(t, map[string]any{"error_code": "CANDY_MONITOR_INVALID"}, entry.Extra)
		}
	}
}

func TestCandyMonitorUnmatchedAndAdjacentPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		method, path string
		omit         bool
	}{
		{"OPTIONS", candyMonitorRoute, true},
		{"DELETE", candyMonitorRoute + "/runs/never-save", true},
		{"POST", candyMonitorRoute + "/policies/never-save/invalid", true},
		{"GET", candyMonitorRoute + "-other/5", false},
		{"GET", "/api/v1/admin/channel-monitor/5", false},
		{"GET", "/api/v1/user/candy-monitor/5", false},
	} {
		router := gin.New()
		router.Use(RequestLogger())
		router.GET(candyMonitorRoute+"/runs/:id", func(*gin.Context) { t.Fatal("wrong method dispatched") })
		router.NoRoute(func(c *gin.Context) {
			require.Equal(t, tc.omit, isCandyEvaluation(c))
			if tc.omit {
				require.Equal(t, candyMonitorRoute, requestLogPath(c))
			} else {
				require.Equal(t, tc.path, requestLogPath(c))
			}
		})
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-Request-ID", "never-save-id")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 404, w.Code)
		require.Equal(t, !tc.omit, w.Header().Get("X-Request-ID") == "never-save-id")
	}
}
