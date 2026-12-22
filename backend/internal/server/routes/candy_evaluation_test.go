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

type candyRouteUsers struct{ scopedRouteUsers }

func (r *candyRouteUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	role := service.RoleAdmin
	if id == 11 {
		role = service.RoleUser
	}
	return &service.User{ID: id, Role: role, Status: service.StatusActive}, nil
}

func (r *candyRouteUsers) GetFirstAdmin(ctx context.Context) (*service.User, error) {
	return r.GetByID(ctx, 9)
}

type candyRouteSettings struct {
	service.SettingRepository
	legacy  string
	limited bool
}

func (s *candyRouteSettings) GetValue(_ context.Context, key string) (string, error) {
	switch key {
	case service.SettingKeyAdminAPIKey:
		return s.legacy, nil
	case "admin_compliance_acknowledgement:9":
		return `{"version":"` + service.AdminComplianceVersion + `"}`, nil
	case service.SettingKeyPanelRateLimitSettings:
		if s.limited {
			return `{"enabled":true,"user_rpm":1,"heavy_rpm":1,"exempt_admin":false}`, nil
		}
	}
	return "", service.ErrSettingNotFound
}

func TestCandyAdminRouteGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const report = "/54e41e7c-e21a-45fd-81e4-a62496ffe59b"
	const base = "/api/v1/admin/accounts/3/candy-evaluations"
	const legacyHeader = "X-Api-Key"
	for _, tc := range []struct {
		name   string
		user   int64
		status int
	}{
		{"anonymous", 0, 401}, {"invalid", 0, 401}, {"user", 11, 403}, {"unacknowledged", 10, 423},
		{"accounts.read", 0, 403}, {"full_access", 0, 403}, {"legacy", 0, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{JWT: config.JWTConfig{Secret: uuid.NewString(), ExpireHour: 1}}
			settingsRepo := &candyRouteSettings{legacy: uuid.NewString()}
			settings := service.NewSettingService(settingsRepo, cfg)
			settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
			users := &candyRouteUsers{}
			auth := service.NewAuthService(nil, users, nil, nil, cfg, settings, nil, nil, nil, nil, nil, nil, nil)
			guard := middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), settings, nil)
			header, value := "Authorization", ""
			switch tc.name {
			case "legacy":
				header, value = legacyHeader, settingsRepo.legacy
			case "invalid":
				value = "Bearer " + uuid.NewString()
			case "accounts.read", "full_access":
				policy := adminaccess.Policy{FullAccess: tc.name == "full_access"}
				if !policy.FullAccess {
					policy.Rules = []adminaccess.Rule{{Permissions: []string{"accounts.read"}, GroupIDs: []int64{1}, AccountTypes: []string{"apikey"}}}
				}
				key, _, err := settings.CreateScopedAdminKey(t.Context(), service.ScopedAdminKeyInput{Name: tc.name, Enabled: true, ConfirmFullAccess: policy.FullAccess, Policy: policy}, 9)
				require.NoError(t, err)
				header, value = legacyHeader, key
			case "user", "unacknowledged":
				user, err := users.GetByID(t.Context(), tc.user)
				require.NoError(t, err)
				token, err := auth.GenerateToken(t.Context(), user)
				require.NoError(t, err)
				value = "Bearer " + token
			}
			router := gin.New()
			// A nil evaluation service makes any accidental dispatch fail this test.
			h := &handler.Handlers{Admin: &handler.AdminHandlers{CandyEvaluation: admin.NewCandyEvaluationHandler(nil)}}
			pass := func(c *gin.Context) { c.Next() }
			RegisterAdminRoutes(router.Group("/api/v1"), h, guard, pass, pass, settings, nil)
			for _, route := range []struct{ method, suffix string }{
				{"GET", "/options"}, {"POST", ""}, {"POST", report + "/rounds/1"}, {"POST", report + "/cancel"},
				{"GET", ""}, {"GET", report}, {"GET", report + "/export"},
			} {
				t.Run(route.method+route.suffix, func(t *testing.T) {
					r := httptest.NewRequest(route.method, base+route.suffix, nil)
					if value != "" {
						r.Header.Set(header, value)
					}
					w := httptest.NewRecorder()
					router.ServeHTTP(w, r)
					require.Equal(t, tc.status, w.Code, w.Body.String())
					if tc.status == 423 {
						require.Contains(t, w.Body.String(), "ADMIN_COMPLIANCE_ACK_REQUIRED")
					}
				})
			}
		})
	}
}

func TestCandyPanelRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { _ = client.Close() })
	settings := service.NewSettingService(&candyRouteSettings{limited: true}, nil)
	guard := func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9})
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Next()
	}
	pass := func(c *gin.Context) { c.Next() }
	r := gin.New()
	h := &handler.Handlers{Admin: &handler.AdminHandlers{CandyEvaluation: admin.NewCandyEvaluationHandler(nil)}}
	RegisterAdminRoutes(r.Group("/api/v1"), h, guard, pass, pass, settings, middleware.NewPanelRateLimiter(client, settings))
	for _, status := range []int{400, 429} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/admin/accounts/3/candy-evaluations", nil))
		require.Equal(t, status, w.Code, w.Body.String())
		if status == 429 {
			require.NotEmpty(t, w.Header().Get("Retry-After"))
		}
	}
}
