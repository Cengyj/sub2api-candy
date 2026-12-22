//go:build unit

package candy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyRateLimitIdentifiers(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	retry := now.Add(20 * time.Second)
	for _, tc := range []struct {
		code, typ, kind string
		wait            bool
	}{
		{"insufficient_quota", "insufficient_quota", "quota", false},
		{"credit_balance_exhausted", "insufficient_quota", "credit", false},
		{"api_key_spend_limit_exceeded", "", "spend_key", false},
		{"project_spend_limit_exceeded", "", "spend_project", false},
		{"organization_spend_limit_exceeded", "", "spend_organization", false},
		{"organization_usage_limit_exceeded", "usage_limit_reached", "usage_organization", true},
		{"", "usage_limit_reached", "usage", true},
		{"rate_limit_exceeded", "requests", "requests", true},
		{"rate_limit_exceeded", "tokens", "tokens", true},
		{"rate_limit_exceeded", "rate_limit_error", "rate", true},
		{"concurrency_limit_exceeded", "rate_limit_error", "concurrency", true},
		{"model_rate_limit_exceeded", "rate_limit_error", "model", true},
		{"slow_down", "", "capacity", false},
		{"server_is_overloaded", "rate_limit_error", "capacity", false},
		{"insufficient_quota", "usage_limit_reached", "unknown", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			body := fmt.Sprintf(`{"error":{"code":%q,"type":%q,"message":"secret","headers":{"retry-after":"20","Authorization":"secret"}}}`, tc.code, tc.typ)
			var env struct {
				Error *LimitError `json:"error"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &env))
			for _, source := range []string{"http_429", "json", "sse"} {
				var r *RateLimit
				if source == "http_429" {
					r = ClassifyHTTP429(nil, strings.NewReader(body), false, "", now)
				} else {
					r = ClassifyLimitEvent(env.Error, "", source, now)
				}
				require.True(t, r.Valid())
				expect := &RateLimit{Kind: tc.kind, Source: source, RetryAt: &retry}
				if tc.kind == "unknown" {
					expect.RetryAt = nil // Contradictory errors cannot supply trusted hints.
				}
				require.Equal(t, expect, r)
				if tc.wait {
					require.Equal(t, &retry, r.WaitUntil(now))
				} else {
					require.Nil(t, r.WaitUntil(now))
				}
				data, err := json.Marshal(r)
				require.NoError(t, err)
				require.NotContains(t, string(data), "secret")
			}
		})
	}
	require.Nil(t, ClassifyLimitEvent(nil, "", "sse", now))
	require.Nil(t, ClassifyLimitEvent(&LimitError{Type: "tokens"}, "", "sse", now))
	require.Nil(t, ClassifyLimitEvent(&LimitError{Code: "unrelated", Type: "tokens"}, "", "sse", now))
	require.Nil(t, ClassifyLimitEvent(&LimitError{Code: "invalid_request", Type: "not_a_rate_limit_error"}, "", "json", now))
	require.Nil(t, ClassifyLimitEvent(nil, "usage_limit_reached", "http_429", now))
	require.Equal(t, &RateLimit{Kind: "rate", Source: "sse"}, ClassifyLimitEvent(nil, "rate_limit_exceeded", "sse", now))
}

func TestCandyRateLimitCodexWindows(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	short, long := now.Add(40*time.Second), now.Add(90*time.Second)
	h := http.Header{}
	for key, val := range map[string]string{
		"primary-used-percent": "100.0", "primary-window-minutes": "10080", "primary-reset-after-seconds": "90",
		"secondary-used-percent": "100", "secondary-window-minutes": "300", "secondary-reset-after-seconds": "40",
	} {
		h.Set("x-codex-"+key, val)
	}
	classify := func(h http.Header, oauth bool, model, code string) *RateLimit {
		t.Helper()
		r := ClassifyHTTP429(h, strings.NewReader(`{"error":{"code":"`+code+`"}}`), oauth, model, now)
		require.True(t, r.Valid())
		return r
	}
	want := &RateLimit{Kind: "window", Source: "http_429", ResetAt: &long, Windows: []RateLimitWindow{{300, &short}, {10080, &long}}}
	r := classify(h, true, "gpt-6.1-sol", "usage_limit_reached")
	require.Equal(t, want, r)
	require.Equal(t, &long, r.WaitUntil(now))
	require.Equal(t, &long, r.WaitUntil(short))
	require.Nil(t, r.WaitUntil(long))
	want.Kind = "model"
	require.Equal(t, want, classify(h, true, "gpt-5.3-codex-spark", "rate_limit_exceeded"))
	require.Equal(t, want, classify(h, true, "gpt-6.1-sol", "model_usage_limit_reached"))
	for _, tc := range []struct{ code, kind string }{
		{"credit_balance_exhausted", "credit"}, {"api_key_spend_limit_exceeded", "spend_key"}, {"slow_down", "capacity"},
	} {
		require.Equal(t, &RateLimit{Kind: tc.kind, Source: "http_429"}, classify(h, true, "gpt-5.3-codex-spark", tc.code))
	}
	require.Equal(t, &RateLimit{Kind: "rate", Source: "http_429"}, classify(h, false, "gpt-6.1-sol", "rate_limit_exceeded"))
	for _, bad := range []string{"", "0", "-1", "1.5", "604801", "999999999999999999999999"} {
		m := h.Clone()
		m.Set("Retry-After", "5")
		m.Set("x-codex-primary-reset-after-seconds", bad)
		got := classify(m, true, "gpt-6.1-sol", "usage_limit_reached")
		require.Nil(t, got.ResetAt)
		require.Nil(t, got.WaitUntil(now))
		require.Equal(t, []RateLimitWindow{{300, &short}, {10080, nil}}, got.Windows)
	}
	for _, bad := range []string{"NaN", "+Inf", "101", "-1"} {
		m := h.Clone()
		m.Set("x-codex-secondary-used-percent", bad)
		require.Nil(t, classify(m, true, "gpt-6.1-sol", "").WaitUntil(now))
	}
	for _, bad := range []string{"", "15", "10080"} {
		m := h.Clone()
		m.Set("x-codex-secondary-window-minutes", bad)
		got := classify(m, true, "gpt-6.1-sol", "")
		require.Empty(t, got.Windows)
		require.Nil(t, got.WaitUntil(now))
	}
	conflicting := h.Clone()
	conflicting.Set("x-codex-primary-used-percent", "99")
	conflicting.Set("x-codex-primary-window-minutes", "300")
	require.Nil(t, classify(conflicting, true, "gpt-6.1-sol", "usage_limit_reached").WaitUntil(now))
	precise := h.Clone()
	precise.Set("x-codex-primary-used-percent", "99.9999999999999999")
	require.Equal(t, []RateLimitWindow{{300, &short}}, classify(precise, true, "gpt-6.1-sol", "").Windows)
	explicit := ClassifyHTTP429(h, strings.NewReader(`{"error":{"type":"tokens","code":"rate_limit_exceeded"}}`), true, "gpt-6.1-sol", now)
	require.Equal(t, &RateLimit{Kind: "tokens", Source: "http_429"}, explicit)
	h.Set("x-codex-primary-used-percent", "99.95")
	require.Equal(t, []RateLimitWindow{{300, &short}}, classify(h, true, "gpt-6.1-sol", "").Windows)
	h.Del("x-codex-secondary-used-percent")
	require.Equal(t, &RateLimit{Kind: "unknown", Source: "http_429"}, classify(h, true, "gpt-6.1-sol", ""))
}

func TestCandyRateLimitAPIKeyDimensions(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	h := http.Header{"x-ratelimit-remaining-requests": {"0"}, "x-ratelimit-reset-requests": {"14s"}, "Retry-After": {"5"}}
	r := ClassifyHTTP429(h, strings.NewReader(`{"code":"rate_limit_exceeded"}`), false, "", now)
	reset, retry := now.Add(14*time.Second), now.Add(5*time.Second)
	require.Equal(t, &RateLimit{Kind: "requests", Source: "http_429", ResetAt: &reset, RetryAt: &retry}, r)
	require.Equal(t, &reset, r.WaitUntil(now))
	h.Set("x-ratelimit-remaining-tokens", "0")
	h.Set("x-ratelimit-reset-tokens", "1m0.1s")
	reset = now.Add(61 * time.Second)
	r = ClassifyHTTP429(h, nil, false, "", now)
	require.Equal(t, &RateLimit{Kind: "requests_tokens", Source: "http_429", ResetAt: &reset, RetryAt: &retry}, r)
	require.Equal(t, &reset, r.WaitUntil(now))
	h.Del("x-ratelimit-reset-tokens")
	require.Nil(t, ClassifyHTTP429(h, nil, false, "", now).WaitUntil(now))
	h.Set("x-ratelimit-reset-tokens", "2s")
	h["x-ratelimit-remaining-requests"] = []string{"1"}
	r = ClassifyHTTP429(h, nil, false, "", now)
	require.Equal(t, "tokens", r.Kind)
	require.Equal(t, &retry, r.WaitUntil(now))
	h.Set("x-ratelimit-remaining-tokens", "1")
	require.Equal(t, &RateLimit{Kind: "unknown", Source: "http_429", RetryAt: &retry}, ClassifyHTTP429(h, nil, false, "", now))
	for _, bad := range []string{"-1s", "0", "0s", "1h1s", "123456", "NaN", "1e6s"} {
		h.Set("x-ratelimit-remaining-tokens", "0")
		h.Set("x-ratelimit-reset-tokens", bad)
		require.Nil(t, ClassifyHTTP429(h, nil, false, "", now).WaitUntil(now))
	}
}

func TestCandyRateLimitClockAndHintConflicts(t *testing.T) {
	base := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	now := base.Add(600 * time.Millisecond).In(time.FixedZone("local", 8*3600))
	for _, tc := range []struct {
		code string
		max  int
	}{
		{"rate_limit_exceeded", 3600}, {"concurrency_limit_exceeded", 3600}, {"usage_limit_reached", 604800}, {"model_usage_limit_reached", 604800},
	} {
		e := &LimitError{Code: tc.code, ResetsInSeconds: jsontext.Value(fmt.Sprint(tc.max))}
		expected := base.Add(time.Duration(tc.max+1) * time.Second)
		r := ClassifyLimitEvent(e, "", "sse", now)
		require.Equal(t, &expected, r.ResetAt)
		require.Equal(t, &expected, r.WaitUntil(now))
		require.Nil(t, r.WaitUntil(base))
		e.ResetsInSeconds = jsontext.Value(fmt.Sprint(tc.max + 1))
		require.Nil(t, ClassifyLimitEvent(e, "", "sse", now).WaitUntil(now))
	}
	for _, tc := range []struct {
		headers http.Header
		sec     int
	}{
		{http.Header{"Retry-After": {"300"}}, 301},
		{http.Header{"Retry-After": {"0.5"}}, 2},
		{http.Header{"Retry-After-Ms": {"250"}}, 1},
		{http.Header{"Retry-After": {base.Add(9 * time.Second).Format(http.TimeFormat)}}, 9},
		{http.Header{"Retry-After": {"301"}}, 0},
		{http.Header{"Retry-After": {"1", "1"}}, 0},
		{http.Header{"Retry-After": {"2"}, "Retry-After-Ms": {"20000"}}, 0},
	} {
		r := ClassifyHTTP429(tc.headers, strings.NewReader(`{"error":{"type":"rate_limit_exceeded"}}`), false, "", now)
		if tc.sec == 0 {
			require.Nil(t, r.WaitUntil(now))
		} else {
			expected := base.Add(time.Duration(tc.sec) * time.Second)
			require.Equal(t, &expected, r.WaitUntil(now))
		}
	}
	mixed := &LimitError{Code: "rate_limit_exceeded", Headers: jsontext.Value(`{"Retry-After-Ms":250}`)}
	retry := base.Add(time.Second)
	require.Equal(t, &retry, ClassifyLimitEvent(mixed, "", "sse", now).WaitUntil(now))
	mixed.Headers = jsontext.Value(`{"Retry-After":"20","retry-after":"20"}`)
	require.Nil(t, ClassifyLimitEvent(mixed, "", "sse", now).WaitUntil(now))
	reset := base.Add(60 * time.Second)
	body := fmt.Sprintf(`{"response":{"error":{"type":"usage_limit_reached","resets_at":"%d","resets_in_seconds":"60"}}}`, reset.Unix())
	expected := reset.Add(time.Second)
	require.Equal(t, &expected, ClassifyHTTP429(nil, strings.NewReader(body), true, "", now).WaitUntil(now))
	for _, at := range []string{"-1", "0", "1.5", "1e6", "null", fmt.Sprint(base.UnixMilli()), fmt.Sprint(base.Unix()), fmt.Sprint(base.Unix() + 120)} {
		e := &LimitError{Code: "usage_limit_reached", ResetsAt: jsontext.Value(at), ResetsInSeconds: jsontext.Value("60"), Headers: jsontext.Value(`{"retry-after":"12"}`)}
		require.Nil(t, ClassifyLimitEvent(e, "", "json", now).WaitUntil(now), at)
	}
}

func TestCandyRateLimitBoundedUnknown(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	h := http.Header{"Retry-After": {"120"}}
	retry := now.Add(120 * time.Second)
	want := &RateLimit{Kind: "unknown", Source: "http_429", RetryAt: &retry}
	for _, body := range []string{"", `{}`, `{"message":"rate_limit_exceeded","output":"usage_limit_reached"}`,
		`{"error":{"code":"fixture_error"}}`,
		`{"error":{"code":"rate_limit_exceeded","code":"other"}}`,
		`{"resets_at":1234,"error":{"code":"rate_limit_exceeded","resets_in_seconds":2}}`,
		`{"error":{"code":"usage_limit_reached"}}{}`,
		`{"error":{"code":"usage_limit_reached"},"response":{"error":{"code":"other"}}}`,
		`{"error":{"code":"rate_limit_exceeded"}`, "not json"} {
		got := ClassifyHTTP429(h, strings.NewReader(body), false, "", now)
		require.Equal(t, want, got)
		require.Nil(t, got.WaitUntil(now))
	}
	require.Equal(t, want, ClassifyHTTP429(h, iotest.ErrReader(errors.New("secret")), false, "", now))
	reader := strings.NewReader(`{"code":"rate_limit_exceeded"}` + strings.Repeat(" ", 33000))
	size := reader.Len()
	require.Equal(t, want, ClassifyHTTP429(h, reader, false, "", now))
	require.LessOrEqual(t, size-reader.Len(), 32<<10)
}

func TestCandyRateLimitValidateStoredProjection(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	later := now.Add(time.Minute)
	for _, r := range []*RateLimit{nil, {}, {Kind: "unknown", Source: "HTTP_429"}, {Kind: "message", Source: "json"},
		{Kind: "quota", Source: "http_429", ResetAt: &later},
		{Kind: "usage", Source: "json", Windows: []RateLimitWindow{}},
		{Kind: "window", Source: "http_429"},
		{Kind: "window", Source: "sse", Windows: []RateLimitWindow{{300, nil}}},
		{Kind: "window", Source: "http_429", Windows: []RateLimitWindow{{15, nil}}},
		{Kind: "model", Source: "http_429", Windows: []RateLimitWindow{{300, nil}, {300, nil}}},
		{Kind: "model", Source: "http_429", Windows: []RateLimitWindow{{10080, nil}, {300, nil}}},
		{Kind: "window", Source: "http_429", Windows: []RateLimitWindow{{300, &later}, {10080, nil}}, ResetAt: &later},
		{Kind: "window", Source: "http_429", Windows: []RateLimitWindow{{300, &later}, {10080, &now}}, ResetAt: &now},
		{Kind: "window", Source: "http_429", Windows: []RateLimitWindow{{300, &later}}},
	} {
		require.False(t, r.Valid(), r)
		require.Nil(t, r.WaitUntil(now))
	}
	for _, bad := range []time.Time{now.In(time.FixedZone("bad", 0)), now.Add(time.Nanosecond), now.AddDate(-27, 0, 0), now.AddDate(74, 0, 0)} {
		require.False(t, (&RateLimit{Kind: "rate", Source: "json", RetryAt: &bad}).Valid())
	}
}

func TestCandyRateLimitConflictingEnvelopesNeverWait(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	const usage = `"error":{"code":"usage_limit_reached","resets_in_seconds":604800}`
	headers := http.Header{
		"Retry-After":                    {"20"},
		"x-ratelimit-remaining-requests": {"0"}, "x-ratelimit-reset-requests": {"60s"},
		"x-codex-primary-used-percent": {"100"}, "x-codex-primary-window-minutes": {"10080"},
		"x-codex-primary-reset-after-seconds": {"604800"},
	}
	for _, body := range []string{
		`{"type":"insufficient_quota",` + usage + `}`,
		`{"type":"response.completed",` + usage + `}`,
		`{"type":"response.failed","response":{"type":"insufficient_quota",` + usage + `}}`,
		`{"type":"error","status":"completed",` + usage + `}`,
		`{"status":"success",` + usage + `}`,
		`{"status":"in_progress",` + usage + `}`,
		`{"status":200,` + usage + `}`,
		`{"success":true,` + usage + `}`,
		`{"ok":true,` + usage + `}`,
		`{"output_text":"secret",` + usage + `}`,
		`{"output":[{"text":"secret"}],` + usage + `}`,
		`{"delta":"secret",` + usage + `}`,
		`{"response":{"choices":[{"message":"secret"}],` + usage + `}}`,
		`{"status_code":200,` + usage + `}`,
		`{"status":"completed","code":"rate_limit_exceeded","resets_in_seconds":60}`,
		`{"response":{"status":"incomplete",` + usage + `}}`,
		`{"response":{"status":"failed","code":"insufficient_quota",` + usage + `}}`,
		`{"response":{"status":"failed","headers":{},` + usage + `}}`,
		`{"error":{"status":"success","code":"rate_limit_exceeded"}}`,
		`{"error":{"type":"tokens","code":"insufficient_quota"}}`,
		`{"error":{"type":"not_a_limit","code":"usage_limit_reached"}}`,
		`{"code":"project_spend_limit_exceeded",` + usage + `}`,
		`{"type":"response.done"}`,
	} {
		var envelope limitEnvelope
		require.NoError(t, json.Unmarshal([]byte(body), &envelope), body)
		_, ok := envelope.detail()
		require.False(t, ok, body)
		for _, oauth := range []bool{true, false} {
			got := ClassifyHTTP429(headers, strings.NewReader(body), oauth, "gpt-6.1-sol", now)
			require.True(t, got.Valid(), body)
			require.Equal(t, "unknown", got.Kind, body)
			require.Nil(t, got.ResetAt, body)
			require.Empty(t, got.Windows, body)
			require.Nil(t, got.WaitUntil(now), body)
		}
	}
	for _, body := range []string{
		`{"type":"error","status":429,` + usage + `}`,
		`{"type":"usage_limit_reached","status_code":"429",` + usage + `}`,
		`{"type":"response.error","success":false,` + usage + `}`,
		`{"type":"response.failed","response":{"type":"response","status":"failed","output":[ ],` + usage + `}}`,
	} {
		got := ClassifyHTTP429(headers, strings.NewReader(body), true, "gpt-6.1-sol", now)
		require.Equal(t, "window", got.Kind, body)
		expected := now.Add(7 * 24 * time.Hour)
		require.Equal(t, &expected, got.WaitUntil(now), body)
	}
}

func TestCandyRateLimitDimensionsNeedExplicitErrors(t *testing.T) {
	now := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	for _, source := range []string{"json", "sse"} {
		for _, dimension := range []string{"tokens", "requests", "tokens_per_minute", "requests_per_minute"} {
			for _, e := range []*LimitError{{Code: dimension}, {Type: dimension}, {Code: dimension, Type: dimension}} {
				e.ResetsInSeconds = jsontext.Value("3600")
				require.Nil(t, ClassifyLimitEvent(e, "", source, now))
			}
			require.Nil(t, ClassifyLimitEvent(&LimitError{ResetsInSeconds: jsontext.Value("3600")}, dimension, source, now))
		}
		for _, tc := range []struct{ code, typ, want string }{
			{"", "token_rate_limit_exceeded", "tokens"},
			{"", "request_rate_limit_exceeded", "requests"},
			{"rate_limit_exceeded", "tokens", "tokens"},
			{"rate_limit_error", "requests", "requests"},
		} {
			e := &LimitError{Type: tc.typ, ResetsInSeconds: jsontext.Value("60")}
			require.True(t, validLimitEnvelope(LimitError{Code: tc.code}, e))
			r := ClassifyLimitEvent(e, tc.code, source, now)
			require.True(t, r.Valid())
			require.Equal(t, tc.want, r.Kind)
			expected := now.Add(time.Minute)
			require.Equal(t, &expected, r.WaitUntil(now))
		}
	}
}
