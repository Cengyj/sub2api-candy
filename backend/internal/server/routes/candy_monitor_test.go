//go:build unit

package routes

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const monitorBase = "/api/v1/admin/candy-monitor"

var monitorEndpoints = []struct {
	method, path, op string
	stepUp           bool
}{
	{"GET", "/capabilities", "capabilities", false},
	{"GET", "/settings", "settings", false},
	{"PUT", "/settings", "update_settings", true},
	{"POST", "/summaries/query", "summaries", false},
	{"GET", "/policies", "policies", false},
	{"GET", "/policies/1", "policy", false},
	{"POST", "/policies/options", "options", false},
	{"POST", "/policies/preview", "preview", false},
	{"POST", "/policies", "save_policy", true},
	{"PUT", "/policies/1", "save_policy", true},
	{"POST", "/policies/1/delete", "delete", true},
	{"POST", "/policies/1/enable", "enable", true},
	{"POST", "/policies/1/pause", "pause", true},
	{"POST", "/policies/1/observe-once", "observe_once", true},
	{"POST", "/policies/1/arm-removal", "arm_removal", true},
	{"POST", "/policies/1/disarm-removal", "disarm_removal", true},
	{"GET", "/runs", "runs", false},
	{"GET", "/runs/1", "run", false},
	{"POST", "/runs/1/cancel", "cancel", false},
	{"GET", "/actions", "actions", false},
	{"GET", "/actions/1", "action", false},
	{"POST", "/actions/1/preview", "preview_action", false},
	{"POST", "/actions/1/authorize-retest", "authorize_retest", true},
	{"POST", "/actions/1/revoke-retest", "revoke_retest", true},
	{"POST", "/actions/1/authorize-restore", "authorize_restore", true},
	{"POST", "/actions/1/revoke-restore", "revoke_restore", true},
	{"POST", "/actions/1/restore", "restore", true},
	{"POST", "/actions/1/take-over", "take_over", true},
	{"POST", "/actions/1/retry-sync", "retry_sync", true},
	{"POST", "/emergency-stop", "emergency_stop", false},
}

func monitorHandlers() *handler.Handlers {
	return &handler.Handlers{Admin: &handler.AdminHandlers{CandyMonitor: admin.NewCandyMonitorHandler(nil)}}
}

type monitorRouteSettings struct{ *candyRouteSettings }

func (s *monitorRouteSettings) GetValue(ctx context.Context, key string) (string, error) {
	if key == service.SettingKeyStepUpEnabled {
		return "true", nil
	}
	return s.candyRouteSettings.GetValue(ctx, key)
}

func TestCandyMonitorAdminRouteGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		user int64
		code int
	}{
		{"anonymous", 0, 401}, {"invalid", 0, 401}, {"user", 11, 403}, {"unacknowledged", 10, 423},
		{"accounts.read", 0, 403}, {"full_access", 0, 403}, {"legacy", 0, 403}, {"admin", 9, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{JWT: config.JWTConfig{Secret: uuid.NewString(), ExpireHour: 1}}
			repo := &candyRouteSettings{legacy: uuid.NewString()}
			settings := service.NewSettingService(&monitorRouteSettings{repo}, cfg)
			settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
			users := &candyRouteUsers{}
			userService := service.NewUserService(users, nil, nil, nil)
			auth := service.NewAuthService(nil, users, nil, nil, cfg, settings, nil, nil, nil, nil, nil, nil, nil)
			guard := middleware.NewAdminAuthMiddleware(auth, userService, settings, nil)
			header, value := "Authorization", ""
			switch tc.name {
			case "invalid":
				value = "Bearer " + uuid.NewString()
			case "legacy":
				header, value = "X-Api-Key", repo.legacy
			case "accounts.read", "full_access":
				policy := adminaccess.Policy{FullAccess: tc.name == "full_access"}
				if !policy.FullAccess {
					policy.Rules = []adminaccess.Rule{{Permissions: []string{"accounts.read"}, GroupIDs: []int64{1}, AccountTypes: []string{"apikey"}}}
				}
				key, _, err := settings.CreateScopedAdminKey(t.Context(), service.ScopedAdminKeyInput{Name: tc.name, Enabled: true, ConfirmFullAccess: policy.FullAccess, Policy: policy}, 9)
				require.NoError(t, err)
				header, value = "X-Api-Key", key
			case "user", "admin", "unacknowledged":
				user, err := users.GetByID(t.Context(), tc.user)
				require.NoError(t, err)
				token, err := auth.GenerateToken(t.Context(), user)
				require.NoError(t, err)
				value = "Bearer " + token
			}
			router := gin.New()
			// Enforce step-up using the production gate. This fixture has no
			// TOTP, so sensitive writes must stop before parsing the request.
			step := middleware.NewStepUpAuthMiddleware(&service.TotpService{}, userService, settings)
			RegisterAdminRoutes(router.Group("/api/v1"), monitorHandlers(), guard, func(c *gin.Context) { c.Next() }, step, settings, nil)
			for _, route := range monitorEndpoints {
				req := httptest.NewRequest(route.method, monitorBase+route.path+"?owner=1", nil)
				if value != "" {
					req.Header.Set(header, value)
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				want := tc.code
				if tc.name == "admin" {
					require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
					if route.stepUp {
						want = 403
						require.Contains(t, w.Body.String(), "STEP_UP_TOTP_NOT_ENABLED", route.path)
					} else {
						require.Contains(t, w.Body.String(), "CANDY_MONITOR_INVALID", route.path)
					}
				}
				if want == 423 {
					require.Contains(t, w.Body.String(), "ADMIN_COMPLIANCE_ACK_REQUIRED")
				}
				require.Equal(t, want, w.Code, "%s %s %s", route.method, route.path, w.Body.String())
			}
		})
	}
}

func monitorAdmin(c *gin.Context) {
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9})
	c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
	c.Set("auth_method", service.AuditAuthMethodJWT)
	c.Next()
}

func TestCandyMonitorRouteOperationAndStepUp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, missing := range []bool{false, true} {
		r := gin.New()
		var operation string
		r.Use(monitorAdmin, func(c *gin.Context) { c.Next(); operation = c.GetString("audit_action") })
		var step gin.HandlerFunc
		if !missing {
			step = func(c *gin.Context) { c.Next() }
		}
		registerCandyMonitorRoutes(r.Group("/api/v1/admin"), monitorHandlers(), step)
		require.Len(t, r.Routes(), len(monitorEndpoints))
		for _, route := range monitorEndpoints {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route.method, monitorBase+route.path+"?owner=1", nil))
			if missing && route.stepUp {
				require.Equal(t, 503, w.Code, route.path)
				require.Contains(t, w.Body.String(), "STEP_UP_UNAVAILABLE")
				require.Empty(t, operation)
			} else {
				require.Equal(t, 400, w.Code, route.path)
				require.Equal(t, "admin.candy_monitor."+route.op, operation, route.path)
			}
		}
	}
}

func TestCandyMonitorGlobalPanelLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = client.Close() })
	settings := service.NewSettingService(&candyRouteSettings{limited: true}, nil)
	r := gin.New()
	pass := func(c *gin.Context) { c.Next() }
	RegisterAdminRoutes(r.Group("/api/v1"), monitorHandlers(), monitorAdmin, pass, pass, settings, middleware.NewPanelRateLimiter(client, settings))
	for _, tc := range []struct {
		method, path string
		status       int
	}{{"POST", "/summaries/query", 400}, {"GET", "/runs", 429}, {"PUT", "/settings", 429}, {"POST", "/policies/options", 429}} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, monitorBase+tc.path, nil))
		require.Equal(t, tc.status, w.Code, w.Body.String())
		if tc.status == 429 {
			require.NotEmpty(t, w.Header().Get("Retry-After"))
		}
	}
}
