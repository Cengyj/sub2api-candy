//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func observeCandyLimitResponse(t *testing.T, ctx context.Context, resp *http.Response, oauth bool) candy.Observation {
	t.Helper()
	s := candyProbeService()
	repo := &openAIAccountTestRepo{}
	s.accountRepo = repo
	a := candyProbeAccount()
	if oauth {
		a.Type = AccountTypeOAuth
		a.Credentials = map[string]any{"access_token": "unit-only-token", "chatgpt_account_id": "test-tenant"}
	}
	body := &candyCloseTracker{ReadCloser: resp.Body}
	resp.Body = body
	var armed, sent, called int
	s.httpUpstream = candyProbe{send: func(*http.Request, string, int64, int) (*http.Response, error) {
		sent++
		return resp, nil
	}}
	got, err := s.CallCandy(ctx, a, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error { armed++; return nil }, func() { called++ })
	require.NoError(t, err)
	require.Equal(t, [4]int{1, 1, 1, 1}, [4]int{armed, sent, called, body.closed})
	require.Empty(t, repo.updatedExtra)
	require.Zero(t, repo.rateLimitedID)
	require.Zero(t, repo.setErrorID)
	require.Zero(t, repo.clearedErrorID)
	require.Equal(t, map[string]any{"openai_responses_supported": true}, a.Extra)
	require.Empty(t, got.Output)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private-")
	return got
}

func TestCandyUpstreamLimitDiagnosticScope(t *testing.T) {
	const body = `{"error":{"type":"tokens","code":"rate_limit_exceeded","message":"private-message","headers":{"authorization":"private-token"}}}`
	for _, tc := range []struct {
		name                     string
		status                   int
		oauth                    bool
		data, code, source, kind string
	}{
		{"key", 429, false, body, "rate_limited", "http_429", "tokens"},
		{"oauth", 429, true, `{"error":{"code":"usage_limit_reached"}}`, "rate_limited", "http_429", "window"},
		{"embedded json", 200, true, body, "rate_limited", "json", "tokens"},
		{"embedded sse", 200, true, "event: error\ndata: " + body + "\n\n", "rate_limited", "sse", "tokens"},
		{"unauthorized", 401, false, body, "unauthorized", "", ""},
		{"unavailable", 503, true, body, "upstream_error", "", ""},
		{"timeout", 504, true, body, "timeout", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := newJSONResponse(tc.status, tc.data)
			resp.Header.Set("Retry-After", "60")
			resp.Header.Set("X-Codex-Primary-Used-Percent", "100")
			resp.Header.Set("X-Codex-Primary-Window-Minutes", "300")
			resp.Header.Set("X-Codex-Primary-Reset-After-Seconds", "120")
			resp.Header.Set("Set-Cookie", "private-cookie")
			got := observeCandyLimitResponse(t, t.Context(), resp, tc.oauth)
			require.Equal(t, tc.code, got.ErrorCode)
			r := got.RateLimit
			if tc.kind == "" {
				require.Nil(t, r)
				return
			}
			require.True(t, r.Valid())
			require.Equal(t, tc.source, r.Source)
			require.Equal(t, tc.kind, r.Kind)
			require.Equal(t, tc.status == 429, r.RetryAt != nil)
			if tc.kind == "window" {
				require.Len(t, r.Windows, 1)
				require.Equal(t, 300, r.Windows[0].Minutes)
				require.NotNil(t, r.ResetAt)
			} else {
				require.Empty(t, r.Windows)
				require.Nil(t, r.ResetAt)
			}
		})
	}
}

func TestCandyUpstreamBounds429DiagnosticRead(t *testing.T) {
	for _, tc := range []struct {
		name, code string
	}{
		{"stalled", "rate_limited"},
		{"cancelled", "cancelled"},
		{"deadline", "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				defer writer.Close()
				resp := &http.Response{StatusCode: http.StatusTooManyRequests, Body: reader}
				ctx := t.Context()
				switch tc.code {
				case "cancelled":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					time.AfterFunc(time.Millisecond, cancel)
				case "timeout":
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
					defer cancel()
				}
				start := time.Now()
				got := observeCandyLimitResponse(t, ctx, resp, false)
				require.Equal(t, tc.code, got.ErrorCode)
				require.LessOrEqual(t, time.Since(start), 250*time.Millisecond)
				if tc.code == "rate_limited" {
					require.Equal(t, 250*time.Millisecond, time.Since(start))
					require.Equal(t, &candy.RateLimit{Source: "http_429", Kind: "unknown"}, got.RateLimit)
				} else {
					require.Nil(t, got.RateLimit)
				}
			})
		})
	}
}
