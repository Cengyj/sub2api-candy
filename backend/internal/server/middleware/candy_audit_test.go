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

func TestCandyAuditKeepsOnlyValidatedSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &auditCaptureRepository{}
	audit := service.NewAuditLogService(repo, nil)
	audit.Start()
	for _, route := range []struct{ method, suffix string }{
		{"POST", ""}, {"POST", "/:report_id/rounds/:round"}, {"POST", "/:report_id/cancel"},
		{"GET", ""}, {"GET", "/:report_id"}, {"GET", "/:report_id/export"},
	} {
		router := gin.New()
		router.Use(RequestLogger(), gin.HandlerFunc(NewAuditLogMiddleware(audit)))
		template := candyEvaluationRoute + route.suffix
		router.Handle(route.method, template, func(c *gin.Context) {
			require.Equal(t, template, requestLogPath(c))
			SetAuditExtra(c, map[string]any{"result": "failed", "output": "never-save"})
			recordAdminKeyRequest(c, audit, nil)
			c.Status(400)
		})
		path := strings.NewReplacer(":id", "never-save", ":report_id", "never-save", ":round", "never-save").Replace(template)
		r := httptest.NewRequest(route.method, path+"?other=never-save", strings.NewReader(`{"model":"never-save"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer never-save-secret-value")
		r.Header.Set("User-Agent", "never-save")
		r.Header.Set("X-Request-ID", "never-save")
		router.ServeHTTP(httptest.NewRecorder(), r)
	}
	audit.Stop()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	require.Len(t, repo.logs, 12)
	for _, entry := range repo.logs {
		require.Contains(t, entry.Path, candyEvaluationRoute)
		data, err := json.Marshal(entry)
		require.NoError(t, err)
		require.NotContains(t, string(data), "never-save")
		require.Empty(t, entry.CredentialMasked)
		if entry.Action != "admin.api_key.request" {
			require.Equal(t, map[string]any{"result": "failed"}, entry.Extra)
		}
	}
}

func TestCandyUnmatchedPathsDoNotLogArguments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const prefix = "/api/v1/admin/accounts/never-save/"
	for _, tc := range []struct {
		path  string
		candy bool
	}{
		{prefix + "candy-evaluations", true},
		{prefix + "candy-evaluations/never-save/unknown", true},
		{prefix + "candy-evaluations-other", false},
		{"/api/v1/admin/other/42/candy-evaluations", false},
		{prefix + "test", false},
	} {
		router := gin.New()
		router.Use(RequestLogger())
		router.NoRoute(func(c *gin.Context) {
			require.Equal(t, tc.candy, isCandyEvaluation(c))
			if tc.candy {
				require.Equal(t, candyEvaluationRoute, requestLogPath(c))
			} else {
				require.Equal(t, tc.path, requestLogPath(c))
			}
		})
		r := httptest.NewRequest("OPTIONS", tc.path, nil)
		r.Header.Set("X-Request-ID", "never-save")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if tc.candy {
			require.NotEqual(t, "never-save", w.Header().Get("X-Request-ID"))
		} else {
			require.Equal(t, "never-save", w.Header().Get("X-Request-ID"))
		}
	}
}
