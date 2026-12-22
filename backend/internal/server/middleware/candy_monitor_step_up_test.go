//go:build unit

package middleware

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type monitorStepUpSettings struct {
	service.SettingRepository
	value string
	err   error
	reads int
}

func (s *monitorStepUpSettings) GetValue(_ context.Context, key string) (string, error) {
	s.reads++
	if key != service.SettingKeyStepUpEnabled || s.reads > 1 {
		return "", errors.New("unexpected settings read")
	}
	return s.value, s.err
}

type monitorStepUpCache struct {
	service.TotpCache
	granted  bool
	err      error
	sessions []string
}

func (s *monitorStepUpCache) HasStepUpGrant(_ context.Context, id int64, session string) (bool, error) {
	if id != 7 {
		return false, errors.New("unexpected admin")
	}
	s.sessions = append(s.sessions, session)
	return s.granted, s.err
}

func TestCandyMonitorStepUpStrictSettingAndBoundSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const action = candyMonitorRoute + "/actions/1/restore"
	const adjacent = candyMonitorRoute + "-other"
	failed := errors.New("private database detail")
	for _, tc := range []struct {
		name, path, value    string
		settingErr, grantErr error
		granted              bool
		status               int
	}{
		{"not_configured", action, "", service.ErrSettingNotFound, nil, false, 204},
		{"disabled", action, "false", nil, nil, false, 204},
		{"setting_unreadable", action, "", failed, nil, false, 503},
		{"invalid_setting", action, "TRUE", nil, nil, false, 503},
		{"empty_setting", action, "", nil, nil, false, 503},
		{"missing_grant", action, "true", nil, nil, false, 403},
		{"grant_unreadable", action, "true", nil, failed, false, 503},
		{"bound_grant", action, "true", nil, nil, true, 204},
		{"adjacent_route_keeps_default", adjacent, "", failed, nil, false, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &monitorStepUpSettings{value: tc.value, err: tc.settingErr}
			cache := &monitorStepUpCache{granted: tc.granted, err: tc.grantErr}
			users := &stubJWTUserRepo{users: map[int64]*service.User{7: {ID: 7, Role: service.RoleAdmin, TotpEnabled: true}}}
			settings := service.NewSettingService(repo, nil)
			totp := service.NewTotpService(users, nil, cache, settings, nil, nil)
			guard := NewStepUpAuthMiddleware(totp, service.NewUserService(users, nil, nil, nil), settings)
			r := gin.New()
			r.POST(tc.path, func(c *gin.Context) {
				c.Set(string(ContextKeyUser), AuthSubject{UserID: 7})
				c.Set("auth_method", service.AuditAuthMethodJWT)
				c.Set(ContextKeySessionID, "session-7")
			}, gin.HandlerFunc(guard), func(c *gin.Context) { c.Status(204) })
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, 1, repo.reads)
			require.NotContains(t, w.Body.String(), "private")
			if tc.status == 503 {
				require.Contains(t, w.Body.String(), "STEP_UP_UNAVAILABLE")
			}
			if tc.value == "true" {
				require.Equal(t, []string{"session-7"}, cache.sessions)
			} else {
				require.Empty(t, cache.sessions)
			}
		})
	}
}

func TestCandyMonitorStepUpMissingDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = candyMonitorRoute + "/settings"
	for _, settings := range []*service.SettingService{nil, {}, service.NewSettingService(&monitorStepUpSettings{value: "true"}, nil)} {
		r := gin.New()
		r.PUT(path, gin.HandlerFunc(NewStepUpAuthMiddleware(nil, nil, settings)), func(*gin.Context) { t.Fatal("unprotected write") })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("PUT", path, nil))
		require.Equal(t, 503, w.Code)
	}
}
