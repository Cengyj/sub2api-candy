//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type candyProbe struct {
	HTTPUpstream
	send func(*http.Request, string, int64, int) (*http.Response, error)
}

func (p candyProbe) DoWithTLS(req *http.Request, proxy string, id int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.send(req, proxy, id, limit)
}

func candyProbeAccount() *Account {
	return &Account{
		ID: 9371, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 3,
		Credentials: map[string]any{"api_key": "unit-only-token", "base_url": "https://upstream.test/v1"},
		Extra:       map[string]any{"openai_responses_supported": true},
	}
}

func candyProbeService() *AccountTestService {
	return &AccountTestService{cfg: &config.Config{}, settingService: &SettingService{settingRepo: candyPolicyRepo{}}, openaiGatewayService: &OpenAIGatewayService{}}
}

func candyProbeResponse(output string) *http.Response {
	response := newJSONResponse(http.StatusOK, fmt.Sprintf(
		`{"model":"gpt-5.4","reasoning":{"effort":"medium"},"status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":%q}]}]}`, output))
	response.Header.Set("Content-Type", "application/json")
	response.Header.Set("x-codex-primary-used-percent", "95")
	return response
}

func TestCandyUpstreamOptionsAreLocalAndAccountSpecific(t *testing.T) {
	s := candyProbeService()
	account := candyProbeAccount()
	options := s.CandyOptions(t.Context(), account)
	require.Empty(t, options.Check("gpt-5.4", "medium"))
	require.Empty(t, options.Check("gpt-6.3-astra", "max"))
	for _, effort := range []string{"", "none", "max", "ultra", "HIGH", "high "} {
		require.Equal(t, "unsupported_effort", options.Check("gpt-5.4", effort))
	}
	for _, model := range []string{"arbitrary", "gpt-image-2", "codex-auto-review", "gpt-5.4-high"} {
		require.Equal(t, "unsupported_model", options.Check(model, "medium"))
	}
	account.Credentials["model_mapping"] = map[string]any{
		"gpt-5.4": "gpt-5.4", "gpt-5.4-mini": "gpt-5.4", "gpt-5.5": "gpt-5.5", "gpt-5.6": "gpt-5.6",
	}
	disabled := false
	account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
		Models: map[string]UpstreamModelMetadata{
			"gpt-5.4": {SupportedReasoningLevels: []string{"high", "unknown", "max", "low"}},
			"gpt-5.5": {Reasoning: &disabled},
			"gpt-5.6": {InputModalities: []string{"image"}},
		},
	})
	options = s.CandyOptions(t.Context(), account)
	require.Equal(t, []candy.Model{{
		ID: "gpt-5.4", UpstreamModel: "gpt-5.4", Efforts: []string{"low", "high"},
		Source: "account", DefaultEffort: "low",
	}}, options.Models)
	account.Extra[modelRateLimitsKey] = map[string]any{"gpt-5.4": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}
	require.Empty(t, s.CandyOptions(t.Context(), account).Models)
}

func TestCandyUpstreamOptionHintsFollowEffectiveModel(t *testing.T) {
	s := candyProbeService()
	account := candyProbeAccount()
	// Without an upstream snapshot or an allowlist, only built-in candidates apply.
	options := s.CandyOptions(t.Context(), account)
	require.NotEmpty(t, options.Models)
	for _, model := range options.Models {
		require.Equal(t, "builtin", model.Source)
		require.Equal(t, "medium", model.DefaultEffort)
		require.Empty(t, options.Check(model.ID, model.DefaultEffort))
	}

	const id = "gpt-5.4"
	check := func(source, preferred string) {
		t.Helper()
		got := s.CandyOptions(t.Context(), account)
		require.Equal(t, []candy.Model{{
			ID: id, UpstreamModel: id, Efforts: []string{"low", "medium", "high"},
			Source: source, DefaultEffort: preferred,
		}}, got.Models)
		require.Empty(t, got.Check(id, preferred))
		require.Equal(t, "unsupported_effort", got.Check(id, "ultra"))
		require.False(t, account.modelMappingCacheReady)
	}
	snapshot := func(level string) {
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{
			Models: map[string]UpstreamModelMetadata{
				id: {DefaultReasoningLevel: level, SupportedReasoningLevels: []string{"low", "medium", "high", "ultra"}},
			},
		})
	}
	for _, level := range []string{"", "ultra", "xhigh", "unknown"} {
		snapshot(level)
		check("catalog", "medium")
	}
	snapshot("high")
	check("catalog", "high")
	account.Credentials["model_mapping"] = map[string]any{id: id}
	check("account", "high")
	account.Extra["openai_passthrough"] = true
	check("catalog", "high")
	account.Extra["openai_passthrough_model_filter"] = true
	check("account", "high")
}

func TestCandyUpstreamRejectsBeforeDispatch(t *testing.T) {
	future := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name   string
		change func(*Account)
		code   string
	}{
		{"other platform", func(a *Account) { a.Platform = PlatformAnthropic }, "unsupported_account"},
		{"shadow", func(a *Account) { a.ParentAccountID = &a.ID }, "unsupported_account"},
		{"identity", func(a *Account) { a.Type = AccountTypeOAuth; a.Credentials["auth_mode"] = OpenAIAuthModeAgentIdentity }, "unsupported_account"},
		{"PAT", func(a *Account) { a.Type = AccountTypeOAuth; a.Credentials["auth_mode"] = "personalAccessToken" }, "unsupported_account"},
		{"legacy PAT", func(a *Account) {
			a.Type = AccountTypeOAuth
			a.Credentials["openai_auth_mode"] = "personal_access_token"
		}, "unsupported_account"},
		{"unmarked PAT", func(a *Account) { a.Type = AccountTypeOAuth; a.Credentials["access_token"] = "at-test" }, "unsupported_account"},
		{"PAT as API key", func(a *Account) { a.Credentials["api_key"] = "at-test" }, "unsupported_account"},
		{"legacy agent identity", func(a *Account) { a.Type = AccountTypeOAuth; a.Credentials["openai_auth_mode"] = "agent_identity" }, "unsupported_account"},
		{"setup token", func(a *Account) { a.Type = AccountTypeSetupToken }, "unsupported_account"},
		{"synthetic", func(a *Account) { a.Extra["synthetic_ui_test"] = true }, "unsupported_account"},
		{"unknown responses", func(a *Account) { delete(a.Extra, "openai_responses_supported") }, "responses_unconfirmed"},
		{"malformed probe", func(a *Account) { a.Extra["openai_responses_supported"] = "true" }, "responses_unconfirmed"},
		{"unsupported responses", func(a *Account) { a.Extra["openai_responses_supported"] = false }, "unsupported_account"},
		{"conflicting capability", func(a *Account) {
			a.Extra["openai_responses_supported"] = false
			a.Extra["openai_responses_mode"] = "force_responses"
		}, "responses_unconfirmed"},
		{"embeddings only", func(a *Account) { a.Credentials["openai_capabilities"] = []any{"embeddings"} }, "unsupported_account"},
		{"chat only", func(a *Account) { a.Extra["openai_responses_mode"] = "force_chat_completions" }, "unsupported_account"},
		{"credentials", func(a *Account) { delete(a.Credentials, "api_key") }, "account_unavailable"},
		{"numeric credential", func(a *Account) { a.Credentials["api_key"] = 42 }, "account_unavailable"},
		{"invalid URL value", func(a *Account) { a.Credentials["base_url"] = false }, "account_unavailable"},
		{"numeric OAuth identity", func(a *Account) {
			a.Type = AccountTypeOAuth
			a.Credentials = map[string]any{"access_token": "test-token", "chatgpt_account_id": 1234}
		}, "account_unavailable"},
		{"bad token", func(a *Account) { a.Credentials["api_key"] = "invalid\r\nx-header: value" }, "account_unavailable"},
		{"bad proxy", func(a *Account) {
			a.Proxy = &Proxy{ID: 9, Host: "proxy.test", Port: 80, Status: StatusActive, Protocol: "invalid"}
			a.ProxyID = &a.Proxy.ID
		}, "account_unavailable"},
		{"expired oauth", func(a *Account) {
			a.Type = AccountTypeOAuth
			a.Credentials["access_token"] = "old"
			a.Credentials["chatgpt_account_id"] = "test-tenant"
			a.Credentials["expires_at"] = "1"
		}, "account_unavailable"},
		{"disabled", func(a *Account) { a.Schedulable = false }, "account_unavailable"},
		{"quota", func(a *Account) { a.Extra["quota_limit"] = 1; a.Extra["quota_used"] = 1 }, "account_unavailable"},
		{"global pause", func(a *Account) { a.Extra["codex_7d_used_percent"] = 85.0 }, "account_unavailable"},
		{"cooldown", func(a *Account) { a.RateLimitResetAt = &future }, "account_unavailable"},
		{"missing proxy", func(a *Account) { a.ProxyID = &a.ID }, "account_unavailable"},
		{"disallowed host", func(a *Account) { a.Credentials["base_url"] = "https://blocked.test" }, "account_unavailable"},
		{"URL user info", func(a *Account) { a.Credentials["base_url"] = "https://user@upstream.test" }, "account_unavailable"},
		{"unverified mapping", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "unknown-gpt-5.4-mini"} }, "unsupported_model"},
		{"non-text mapping", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-image-2"} }, "unsupported_model"},
		{"broken mapping", func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"gpt-5.4": 42} }, "unsupported_model"},
		{"broken snapshot", func(a *Account) { a.Extra[UpstreamModelMetadataExtraKey] = "invalid" }, "unsupported_model"},
		{"exhausted without pause", func(a *Account) { a.Extra["codex_5h_used_percent"] = 100.0; a.Extra["auto_pause_5h_disabled"] = true }, "account_unavailable"},
		{"oauth reset threshold", func(a *Account) {
			a.Type = AccountTypeOAuth
			a.Credentials["access_token"] = "unit-only-token"
			a.Credentials["chatgpt_account_id"] = "test-tenant"
			a.Extra[OpenAIAutoResetCreditEnabledExtraKey] = true
			a.Extra[OpenAIAutoResetCredit5hThresholdExtraKey] = .5
			a.Extra["codex_5h_used_percent"] = 51
		}, "account_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := candyProbeAccount()
			tc.change(account)
			upstream := &queuedHTTPUpstream{}
			s := candyProbeService()
			s.httpUpstream = upstream
			s.cfg.Security.URLAllowlist.Enabled = true
			s.cfg.Security.URLAllowlist.UpstreamHosts = []string{"upstream.test", "chatgpt.com", "api.openai.com"}
			s.settingService.settingRepo = candyPolicyRepo{values: map[string]string{SettingKeyOpsAdvancedSettings: `{"openai_account_quota_auto_pause":{"default_threshold_7d":0.8}}`}}
			options := s.CandyOptions(t.Context(), account)
			require.NotNil(t, options.Models)
			require.Empty(t, options.Models)
			got, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error {
				t.Fatal("an unavailable account was armed")
				return nil
			}, func() { t.Fatal("an unavailable account was marked as called") })
			require.NoError(t, err)
			require.Equal(t, tc.code, got.ErrorCode)
			require.Empty(t, upstream.requests)
			_, notified := openAIAutoResetSchedulerNotifiedAt.Load(account.ID)
			require.False(t, notified, "evaluation must never queue a credit reset")
		})
	}
}

func TestCandyUpstreamOneRequestPinnedToAccount(t *testing.T) {
	for _, oauth := range []bool{false, true} {
		t.Run(fmt.Sprintf("oauth=%t", oauth), func(t *testing.T) {
			account := candyProbeAccount()
			account.Proxy = &Proxy{ID: 9, Host: "proxy.test", Port: 8080, Protocol: "http", Status: StatusActive}
			account.ProxyID = &account.Proxy.ID
			account.Credentials[credKeyHeaderOverrideEnabled] = true
			account.Credentials[credKeyHeaderOverrides] = map[string]any{"X-Fixture": "unit-only-value"}
			if oauth {
				account.Type = AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "unit-only-token", "chatgpt_account_id": "test-tenant"}
			}
			repo := &openAIAccountTestRepo{}
			s := candyProbeService()
			s.accountRepo = repo
			prompt := candy.Prompt(candy.Fixed())
			var marked, sent, notified int
			s.httpUpstream = candyProbe{send: func(req *http.Request, proxy string, id int64, limit int) (*http.Response, error) {
				sent++
				require.Equal(t, sent, marked)
				require.Zero(t, notified)
				trace := httptrace.ContextClientTrace(req.Context())
				require.NotNil(t, trace)
				trace.WroteRequest(httptrace.WroteRequestInfo{})
				trace.WroteRequest(httptrace.WroteRequestInfo{})
				require.Equal(t, 1, notified)
				require.Equal(t, account.ID, id)
				require.Equal(t, account.Concurrency, limit)
				require.Equal(t, account.Proxy.URL(), proxy)
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				require.True(t, IsCandyUpstreamRequest(req.Context()))
				require.Equal(t, HTTPUpstreamProfileOpenAI, HTTPUpstreamProfileFromContext(req.Context()))
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, "Bearer unit-only-token", req.Header.Get("Authorization"))
				require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
				require.Nil(t, req.GetBody)
				raw, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				body := map[string]any{}
				require.NoError(t, json.Unmarshal(raw, &body))
				require.Equal(t, "gpt-5.4", body["model"])
				require.Equal(t, map[string]any{"effort": "medium"}, body["reasoning"])
				require.Equal(t, true, body["stream"])
				require.Equal(t, false, body["store"])
				require.Equal(t, []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": prompt}}}}, body["input"])
				require.Len(t, body, 6, "no tools, cache keys, prior conversation or reference answer")
				require.NotContains(t, string(raw), "21")
				require.NotContains(t, string(raw), "29")
				if oauth {
					require.Equal(t, chatgptCodexAPIURL, req.URL.String())
					require.Equal(t, "test-tenant", req.Header.Get("Chatgpt-Account-Id"))
					require.Equal(t, "请独立解答用户的题目，遵守题面指定的输出格式。", body["instructions"])
					require.NotEmpty(t, req.Header.Get("Originator"))
					require.NotEmpty(t, req.Header.Get("User-Agent"))
					require.NotEmpty(t, req.Header.Get("Version"))
					require.Equal(t, "responses=experimental", req.Header.Get("OpenAI-Beta"))
				} else {
					require.Equal(t, "https://upstream.test/v1/responses", req.URL.String())
					// ApplyHeaderOverrides writes lower-case wire keys directly.
					// Header.Get canonicalizes its argument and misses this entry.
					require.Equal(t, []string{"unit-only-value"}, req.Header["x-fixture"])
					require.NotContains(t, req.Header, "X-Fixture")
					require.Equal(t, "unit-only-value", getHeaderRaw(req.Header, "x-fixture"))
					require.Equal(t, float64(4096), body["max_output_tokens"])
				}
				return candyProbeResponse("FINAL_ANSWER: 21"), nil
			}}
			if oauth {
				options := s.CandyOptions(t.Context(), account)
				require.Equal(t, "unsupported_model", options.Check("gpt-5.6", "medium"))
				require.Equal(t, "unsupported_model", options.Check("gpt-5.5", "medium"))
			}
			got, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "medium", prompt, func() error { marked++; return nil }, func() { notified++ })
			require.NoError(t, err)
			require.Equal(t, 1, sent)
			require.Equal(t, 1, marked)
			require.Equal(t, 1, notified)
			require.Empty(t, got.ErrorCode)
			require.Equal(t, "FINAL_ANSWER: 21", got.Output)
			require.Empty(t, repo.updatedExtra)
			require.Equal(t, map[string]any{"openai_responses_supported": true}, account.Extra)
		})
	}
}

func TestCandyUpstreamOAuthStreamWithoutContentType(t *testing.T) {
	const model = "gpt-6.1-sol"
	const stream = `event: response.created
data: {"type":"response.created","sequence_number":0,"response":{"id":"resp","model":"gpt-6.1-sol","reasoning":{"effort":"medium"},"status":"in_progress","output":[],"usage":null}}

event: response.output_item.added
data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"reasoning","id":"r","content":[]}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","sequence_number":2,"output_index":1,"item_id":"m","delta":"%s"}

event: response.completed
data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp","model":"gpt-6.1-sol","reasoning":{"effort":"medium"},"status":"completed","output":[{"type":"reasoning","id":"r","summary":[{"text":"FINAL_ANSWER: 99"}]},{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"%s"}]}],"usage":{"input_tokens":123,"output_tokens":45,"output_tokens_details":{"reasoning_tokens":32}}}}

`
	for _, tc := range []struct{ name, text, status, code string }{
		{"correct", "FINAL_ANSWER: 21", "correct", ""},
		{"incorrect", "FINAL_ANSWER: 29", "incorrect", ""},
		{"ungradable", "No answer", "ungradable", ""},
		{"reflected token", "unit-only-token", "failed", "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := candyProbeAccount()
			a.Type = AccountTypeOAuth
			a.Credentials = map[string]any{"access_token": "unit-only-token", "chatgpt_account_id": "test-tenant"}
			s := candyProbeService()
			var armed, sent, called int
			s.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				sent++
				require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
				body := strings.NewReader(fmt.Sprintf(stream, tc.text, tc.text))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
			}}
			got, err := s.CallCandy(t.Context(), a, model, model, "medium", candy.Prompt(candy.Fixed()),
				func() error { armed++; return nil }, func() { called++ })
			require.NoError(t, err)
			require.Equal(t, [3]int{1, 1, 1}, [3]int{armed, sent, called})
			round := candy.Round{Called: true, Status: "failed", Expected: 21}
			applyCandyObservation(&round, got)
			require.Equal(t, tc.code, round.ErrorCode)
			require.Equal(t, tc.status, round.Status)
			require.Equal(t, model, round.Model)
			require.Equal(t, "medium", round.Effort)
			require.EqualValues(t, 123, *round.InputTokens)
			require.EqualValues(t, 45, *round.OutputTokens)
			require.EqualValues(t, 32, *round.ReasoningTokens)
			if tc.code != "" {
				require.Empty(t, got.Output)
				require.Nil(t, round.Answer)
			} else {
				require.Equal(t, tc.text, round.Output)
			}
		})
	}
}

func TestCandyUpstreamPreflightAndReservation(t *testing.T) {
	upstream := &queuedHTTPUpstream{}
	s := candyProbeService()
	s.httpUpstream = upstream
	reserve := func() error { return candy.ErrCancelled }
	unexpected := func() { t.Fatal("preflight failure must not count as a call") }
	account := candyProbeAccount()
	prompt := candy.Prompt(candy.Fixed())
	_, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "medium", prompt, reserve, unexpected)
	require.ErrorIs(t, err, candy.ErrCancelled)
	got, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "max", prompt, reserve, unexpected)
	require.NoError(t, err)
	require.Equal(t, "unsupported_effort", got.ErrorCode)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err = s.CallCandy(ctx, account, "gpt-5.4", "gpt-5.4", "medium", prompt, reserve, unexpected)
	require.NoError(t, err)
	require.Equal(t, "cancelled", got.ErrorCode)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	got, err = s.CallCandy(ctx, account, "gpt-5.4", "gpt-5.4", "medium", prompt, func() error { cancel(); return nil }, unexpected)
	require.NoError(t, err)
	require.Equal(t, "cancelled", got.ErrorCode)
	require.Empty(t, upstream.requests)
}

func TestCandyUpstreamClassifiesWithoutLeakingOrRecovering(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response *http.Response
		err      error
		code     string
	}{
		{"authentication", newJSONResponse(401, "sensitive"), nil, "unauthorized"},
		{"forbidden", newJSONResponse(403, "sensitive"), nil, "unauthorized"},
		{"quota", newJSONResponse(429, "sensitive"), nil, "rate_limited"},
		{"redirect", newJSONResponse(307, "sensitive"), nil, "upstream_error"},
		{"server", newJSONResponse(502, "sensitive"), nil, "upstream_error"},
		{"unavailable", newJSONResponse(503, "sensitive"), nil, "upstream_error"},
		{"gateway timeout", newJSONResponse(504, "sensitive"), nil, "timeout"},
		{"timeout", nil, context.DeadlineExceeded, "timeout"},
		{"upstream cancelled", nil, context.Canceled, "transport_error"},
		{"transport", nil, errors.New("sensitive"), "transport_error"},
		{"token echo", candyProbeResponse("unit-only-token\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"override echo", candyProbeResponse("unit-only-value\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"email echo", candyProbeResponse("private@example.test\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"proxy echo", candyProbeResponse("private-proxy-password\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"proxy principal", candyProbeResponse("private-user\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"whole header", candyProbeResponse("UsEr-Agent: another-value\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"basic auth echo", candyProbeResponse("Basic dGVzdA==\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"cookie echo", candyProbeResponse("Set-Cookie: session=example\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"error with response", newJSONResponse(503, "sensitive"), errors.New("sensitive"), "transport_error"},
		{"header echo", candyProbeResponse("Authorization: Bearer example\nFINAL_ANSWER: 21"), nil, "invalid_response"},
		{"nul", newJSONResponse(200, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a\u0000b"}]}]}`), nil, "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &openAIAccountTestRepo{}
			s := candyProbeService()
			s.accountRepo = repo
			account := candyProbeAccount()
			account.Credentials[credKeyHeaderOverrideEnabled] = true
			account.Credentials[credKeyHeaderOverrides] = map[string]any{"X-Fixture": "unit-only-value"}
			account.Proxy = &Proxy{ID: 123, Status: StatusActive, Host: "proxy.test", Port: 8080, Protocol: "https", Username: "private-user", Password: "private-proxy-password"}
			account.ProxyID = &account.Proxy.ID
			var calls, notified int
			var body candyCloseTracker
			if tc.response != nil {
				body.ReadCloser = tc.response.Body
				tc.response.Body = &body
			}
			s.httpUpstream = candyProbe{send: func(*http.Request, string, int64, int) (*http.Response, error) {
				calls++
				return tc.response, tc.err
			}}
			got, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error { return nil }, func() { notified++ })
			require.NoError(t, err)
			require.Equal(t, tc.code, got.ErrorCode)
			require.Empty(t, got.Output)
			require.Equal(t, 1, calls)
			require.Equal(t, 1, notified)
			if tc.response != nil {
				require.Equal(t, 1, body.closed)
			}
			require.Empty(t, repo.updatedExtra)
			require.Zero(t, repo.setErrorID)
			require.Zero(t, repo.clearedErrorID)
			require.Zero(t, repo.rateLimitedID)
			require.Equal(t, map[string]any{"openai_responses_supported": true}, account.Extra)
		})
	}
}

type candyCloseTracker struct {
	io.ReadCloser
	closed int
}

func (c *candyCloseTracker) Close() error {
	c.closed++
	return c.ReadCloser.Close()
}

var candyFixedScopeFixtures = []string{
	"Session_id", "Session-Id", "X-Session-ID", "X-OpenCode-Session", "X-Session-Affinity",
	"Conversation_id", "Conversation-Id", "X-Conversation-ID", "Idempotency-Key", "X-Idempotency-Key",
	"Installation_ID", "Installation-ID", "X-Codex-Installation-ID", "X-Client-Request-Id",
	"ThReAd-Id", "thread_id", "turn-id", "Turn_ID", "window-id", "Window_ID",
	"X-Codex-Thread-ID", "X-Codex-Turn-ID", "X-Codex-Parent-Thread-ID", "X-OpenAI-Subagent",
	"X-Codex-Turn-Metadata", "X-Codex-Turn-State", "X_Codex_Window_Id", "Prompt_Cache_Key", "Previous-Response-Id",
}

func candyFixedScopeOverrides() map[string]any {
	headers := map[string]any{
		"X-Codex-Window-ID": "fixed-window",
		"X-Fixture":         "unit-only-value", "X-User": "{{user_id}}",
		"authorization": "wrong", "Cookie": "wrong", "chatgpt-account-id": "wrong",
	}
	for _, name := range candyFixedScopeFixtures {
		headers[name] = "fixed-scope"
	}
	return headers
}

func TestCandyUpstreamRoundScope(t *testing.T) {
	for _, kind := range []string{"compatible", "official", "oauth"} {
		t.Run(kind, func(t *testing.T) {
			a := candyProbeAccount()
			switch kind {
			case "oauth":
				a.Type = AccountTypeOAuth
				a.Credentials = map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-tenant"}
			case "official":
				delete(a.Credentials, "base_url")
			}
			a.Credentials[credKeyHeaderOverrideEnabled] = true
			a.Credentials[credKeyHeaderOverrides] = candyFixedScopeOverrides()
			target, ok := candyProbeService().candyTarget(a)
			require.True(t, ok)
			var previous string
			for range 2 {
				req, err := target.request(t.Context(), "gpt-5.4", "medium", candy.Prompt(candy.Fixed()))
				require.NoError(t, err)
				require.NoError(t, req.Body.Close())
				for _, name := range candyFixedScopeFixtures {
					require.Empty(t, getHeaderRaw(req.Header, strings.ToLower(name)), name)
				}
				for _, values := range req.Header {
					require.NotContains(t, values, "fixed-scope")
					require.NotContains(t, values, "fixed-window")
				}
				if kind == "compatible" {
					window := req.Header.Get(openAIWSWindowIDHeader)
					require.NoError(t, uuid.Validate(window))
					require.NotEqual(t, previous, window)
					previous = window
				} else {
					require.Empty(t, req.Header.Values(openAIWSWindowIDHeader))
				}
				if kind == "oauth" {
					require.Equal(t, "test-tenant", req.Header.Get("Chatgpt-Account-Id"))
					require.Empty(t, getHeaderRaw(req.Header, "x-fixture"))
				} else {
					require.Equal(t, "unit-only-value", getHeaderRaw(req.Header, "x-fixture"))
				}
			}
		})
	}
}

// Exercise a real TLS exchange. Outgoing request maps may be non-canonical,
// while parsing on the wire must yield a single value and a single principal.
func TestCandyUpstreamHeaderRoundTrip(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var received, notified atomic.Int32
			hdrs := make(chan http.Header, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if received.Add(1) != 1 || r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				hdrs <- r.Header.Clone()
				if status != http.StatusOK {
					w.Header().Set("Location", "/unused")
					w.WriteHeader(status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"unit-only-value\nFINAL_ANSWER: 21"}]}]}`)
			}))
			defer srv.Close()
			account := candyProbeAccount()
			account.Credentials["base_url"] = srv.URL
			account.Credentials[credKeyHeaderOverrideEnabled] = true
			account.Credentials[credKeyHeaderOverrides] = candyFixedScopeOverrides()
			s := candyProbeService()
			s.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				require.Equal(t, []string{"unit-only-value"}, req.Header["x-fixture"])
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				client := srv.Client()
				client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
				return client.Do(req)
			}}
			ctx := WithHeaderOverrideRequestScope(t.Context(), 42, 8, nil)
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			result, err := s.CallCandy(ctx, account, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error { return nil }, func() { notified.Add(1) })
			require.NoError(t, err)
			require.EqualValues(t, 1, received.Load())
			require.EqualValues(t, 1, notified.Load())
			require.Len(t, hdrs, 1)
			headers := <-hdrs
			require.Equal(t, []string{"unit-only-value"}, headers.Values("X-Fixture"))
			require.Equal(t, []string{"Bearer unit-only-token"}, headers.Values("Authorization"))
			require.Len(t, headers.Values(openAIWSWindowIDHeader), 1)
			require.NoError(t, uuid.Validate(headers.Get(openAIWSWindowIDHeader)))
			for _, name := range candyFixedScopeFixtures {
				require.Empty(t, headers.Values(name), name)
			}
			for _, name := range []string{"X-User", "Cookie", "Chatgpt-Account-Id"} {
				require.Empty(t, headers.Values(name))
			}
			require.Empty(t, result.Output)
			if status == http.StatusOK {
				require.Equal(t, "invalid_response", result.ErrorCode, "reflected override must be rejected")
			} else {
				require.Equal(t, "upstream_error", result.ErrorCode)
			}
		})
	}
}

func TestCandyUpstreamInterruptsSlowResponse(t *testing.T) {
	for _, expected := range []string{"timeout", "cancelled"} {
		t.Run(expected, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var received, notified atomic.Int32
			stop := make(chan struct{})
			disconnected := make(chan struct{})
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if received.Add(1) != 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				if expected == "cancelled" {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"FINAL_ANSWER: 21\"}\n\n")
					w.(http.Flusher).Flush()
					cancel()
				}
				select {
				case <-r.Context().Done():
					close(disconnected)
				case <-stop:
				}
			}))
			defer srv.Close()
			defer close(stop)
			account := candyProbeAccount()
			account.Credentials["base_url"] = srv.URL
			s := candyProbeService()
			s.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				return srv.Client().Do(req)
			}}
			result, err := s.CallCandy(ctx, account, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error { return nil }, func() { notified.Add(1) })
			require.NoError(t, err)
			require.Equal(t, expected, result.ErrorCode)
			require.Empty(t, result.Output)
			require.EqualValues(t, 1, received.Load())
			require.EqualValues(t, 1, notified.Load())
			select {
			case <-disconnected:
			case <-time.After(2 * time.Second):
				t.Fatal("the upstream request was not stopped")
			}
		})
	}
}

func TestCandyUpstreamMappingAndPassthrough(t *testing.T) {
	account := candyProbeAccount()
	account.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.4-mini"}
	account.Extra = map[string]any{"openai_responses_mode": "force_responses"}
	s := candyProbeService()
	options := s.CandyOptions(t.Context(), account)
	require.Len(t, options.Models, 1)
	require.Equal(t, "gpt-5.4-mini", options.Models[0].UpstreamModel)
	require.Equal(t, "gpt-5.4", options.Models[0].ID)
	require.False(t, account.modelMappingCacheReady)
	prompt := candy.Prompt(candy.Fixed())
	var sent, armed, confirmed int
	s.httpUpstream = candyProbe{send: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		sent++
		var body map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		require.Equal(t, "gpt-5.4-mini", body["model"])
		return newJSONResponse(200, `{"model":"gpt-5.4-mini","status":"completed","output":[{"role":"assistant","type":"message","content":[{"type":"output_text","text":"FINAL_ANSWER: 21"}]}]}`), nil
	}}
	call := func(locked string) candy.Observation {
		result, err := s.CallCandy(t.Context(), account, "gpt-5.4", locked, "medium", prompt, func() error { armed++; return nil }, func() { confirmed++ })
		require.NoError(t, err)
		return result
	}
	require.Equal(t, "mapping_changed", call("gpt-5.4").ErrorCode)
	require.Zero(t, sent)
	require.Zero(t, armed)
	require.Zero(t, confirmed)
	actual := call("gpt-5.4-mini")
	require.Empty(t, actual.ErrorCode)
	require.Equal(t, "gpt-5.4-mini", actual.Model)
	require.Equal(t, "FINAL_ANSWER: 21", actual.Output)
	require.Empty(t, actual.Effort, "absence is not evidence of the requested effort")
	account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"gpt-5.4-mini": {SupportedReasoningLevels: []string{"high", "ultra"}},
	}})
	require.Equal(t, []candy.Model{{
		ID: "gpt-5.4", UpstreamModel: "gpt-5.4-mini", Efforts: []string{"high"},
		Source: "account", DefaultEffort: "high",
	}}, s.CandyOptions(t.Context(), account).Models)
	require.Equal(t, "unsupported_effort", call("gpt-5.4-mini").ErrorCode)
	delete(account.Extra, UpstreamModelMetadataExtraKey)
	account.Extra["openai_passthrough"] = true
	account.Extra["openai_passthrough_model_filter"] = true
	options = s.CandyOptions(t.Context(), account)
	require.Len(t, options.Models, 1)
	require.Equal(t, "gpt-5.4", options.Models[0].UpstreamModel)
	require.Equal(t, "mapping_changed", call("gpt-5.4-mini").ErrorCode)
	account.Credentials["model_mapping"] = map[string]any{"gpt-5.4": ""}
	account.Extra[modelRateLimitsKey] = map[string]any{"gpt-5.4": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}
	require.Equal(t, "unsupported_model", call("gpt-5.4").ErrorCode)
	require.Equal(t, 1, sent)
	require.Equal(t, 1, armed)
	require.Equal(t, 1, confirmed)
}

func TestCandyUpstreamReflectedIdentity(t *testing.T) {
	a := candyProbeAccount()
	a.Type = AccountTypeOAuth
	a.Credentials = map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-tenant"}
	a.Proxy = &Proxy{ID: 9, Host: "proxy.test", Port: 8080, Protocol: "http", Status: StatusActive, Username: "a", Password: "test-only-pass"}
	a.ProxyID = &a.Proxy.ID
	s := candyProbeService()
	target, ok := s.candyTarget(a)
	require.True(t, ok)
	req, err := target.request(t.Context(), "gpt-5.4", "medium", candy.Prompt(candy.Fixed()))
	require.NoError(t, err)
	defer req.Body.Close()
	for _, name := range []string{"ChatGPT-Account-ID", "Originator", "User-Agent", "Version"} {
		require.NotEmpty(t, req.Header.Get(name))
		require.True(t, target.sensitiveOutput(req.Header.Get(name)+"\nFINAL_ANSWER: 21", req.Header), name)
	}
	require.False(t, target.sensitiveOutput("a plausible answer\nFINAL_ANSWER: 21", req.Header))
	require.True(t, target.sensitiveOutput("a\nFINAL_ANSWER: 21", req.Header))
	require.True(t, target.sensitiveOutput("proxy_username: a\nFINAL_ANSWER: 21", req.Header))
}

func TestCandyUpstreamShortOverrides(t *testing.T) {
	s := candyProbeService()
	a := candyProbeAccount()
	delete(a.Credentials, "base_url")
	a.Credentials[credKeyHeaderOverrideEnabled] = true
	a.Credentials[credKeyHeaderOverrides] = map[string]any{"X-Feature": "1", "X-Feature-Token": "q"}
	target, ok := s.candyTarget(a)
	require.True(t, ok)
	req, err := target.request(t.Context(), "gpt-5.4", "medium", candy.Prompt(candy.Fixed()))
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())
	require.Empty(t, req.Header.Get("User-Agent"), "Go adds its implicit UA only on the wire")
	require.Equal(t, "1", getHeaderRaw(req.Header, "x-feature"))
	require.False(t, target.sensitiveOutput("FINAL_ANSWER: 21", req.Header))
	for _, line := range []string{"1", "X-Feature: 1", "Connection: close", "User-Agent: Go-http-client/1.1", "word-q-token"} {
		require.True(t, target.sensitiveOutput(line+"\nFINAL_ANSWER: 21", req.Header), line)
	}
}

func TestCandyUpstreamBoundPluginCannotBeBypassed(t *testing.T) {
	account := candyProbeAccount()
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "unit-oauth", "chatgpt_account_id": "test-tenant"}
	upstream := &queuedHTTPUpstream{}
	s := candyProbeService()
	s.pluginManager = &PluginManager{}
	s.httpUpstream = upstream
	require.Empty(t, s.CandyOptions(t.Context(), account).Check("gpt-5.4", "medium"))
	got, err := s.CallCandy(t.Context(), account, "gpt-5.4", "gpt-5.4", "medium", candy.Prompt(candy.Fixed()), func() error {
		s.pluginManager.route.Store(&pluginRoute{rolloutPercent: 100})
		return nil
	}, func() { t.Fatal("a newly bound plugin must block dispatch") })
	require.NoError(t, err)
	require.Equal(t, "plugin_unsupported", got.ErrorCode)
	require.Equal(t, "plugin_unsupported", s.CandyOptions(t.Context(), account).UnavailableReason)
	require.Empty(t, upstream.requests)
}

type candyPolicyRepo struct {
	SettingRepository
	values map[string]string
	err    error
}

func (p candyPolicyRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if _, ok := ctx.Deadline(); !ok || len(keys) != 2 {
		return nil, errors.New("policy read must be bounded and scoped")
	}
	return p.values, p.err
}

func TestCandyUpstreamReadOnlyAdmission(t *testing.T) {
	account := candyProbeAccount()
	account.Extra["codex_5h_used_percent"] = 60.0
	account.Extra["codex_5h_reset_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
	settings := map[string]string{}
	repo := &candyPolicyRepo{values: settings}
	gateway := &OpenAIGatewayService{}
	s := &AccountTestService{cfg: &config.Config{}, settingService: &SettingService{settingRepo: repo}, openaiGatewayService: gateway}
	check := func(code string) {
		t.Helper()
		require.Equal(t, code, s.CandyOptions(t.Context(), account).Check("gpt-5.4", "medium"))
		require.Equal(t, code, candyOptionsForModel(t.Context(), s, account, "gpt-5.4").Check("gpt-5.4", "medium"))
		require.Nil(t, account.TempUnschedulableUntil)
		require.Empty(t, account.TempUnschedulableReason)
	}
	check("")
	s.settingService.settingRepo = nil
	check("account_unavailable")
	s.settingService.settingRepo = repo
	settings[SettingKeyAccountSchedulingThresholds] = `{"openai":60}`
	check("account_unavailable")
	settings[SettingKeyAccountSchedulingThresholds] = `{"openai":90}`
	check("")
	settings[SettingKeyOpsAdvancedSettings] = `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.5}}`
	check("account_unavailable")
	settings[SettingKeyOpsAdvancedSettings] = "bad"
	check("account_unavailable")
	delete(settings, SettingKeyOpsAdvancedSettings)
	repo.err = errors.New("offline")
	check("account_unavailable")
	repo.err = nil
	check("")
	gateway.BlockAccountScheduling(account, time.Now().Add(time.Minute), "test")
	check("account_unavailable")
	require.True(t, gateway.isOpenAIAccountRuntimeBlocked(account))
	gateway.ClearAccountSchedulingBlock(account.ID)
	for range 2 {
		gateway.recordOpenAIAccountModelTransientFailure(account, "gpt-5.4", time.Now())
	}
	state := gateway.getOpenAIAccountModelTransientState()
	modelKey, ok := openAIAccountModelTransientKey(account.ID, "gpt-5.4")
	require.True(t, ok)
	before := state.entries[modelKey]
	check("unsupported_model")
	require.Equal(t, before, state.entries[modelKey], "preflight must leave lastTouched and cooldowns intact")
	require.Empty(t, s.CandyOptions(t.Context(), account).Check("gpt-5.4-mini", "medium"))

	account.Proxy = &Proxy{ID: 9, Host: "proxy.test", Port: 8080, Protocol: "http", Status: StatusActive}
	account.ProxyID = &account.Proxy.ID
	proxyKey, ok := openAIProxyStreamCircuitKeyForAccount(account)
	require.True(t, ok)
	circuit := gateway.getOpenAIProxyStreamCircuit()
	entry := openAIProxyStreamCircuitEntry{blockedUntil: time.Now().Add(time.Hour)}
	circuit.entries[proxyKey] = entry
	check("account_unavailable")
	entry.blockedUntil = time.Now().Add(-time.Minute)
	circuit.entries[proxyKey] = entry
	check("unsupported_model")
	require.Equal(t, entry, circuit.entries[proxyKey], "expired circuit data is not evicted by an evaluation")
}
