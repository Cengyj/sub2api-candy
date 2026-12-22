package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"golang.org/x/net/http/httpguts"
)

type candyUpstreamContextKey struct{}

// ErrCandyNotDispatched is reserved for local rejections before RoundTrip.
// It is never returned for a failed connection or a rejected HTTP response.
var ErrCandyNotDispatched = errors.New("evaluation request was not dispatched")

type candyHostValidator interface {
	ValidateCandyHost(*http.Request) (*http.Request, error)
}

// IsCandyUpstreamRequest lets HTTPUpstream isolate a paid evaluation from the
// gateway's pooled connections, retry policies and proxy health tracking.
// The marker can only be set here. It is never read from an HTTP header.
func IsCandyUpstreamRequest(ctx context.Context) bool {
	return ctx != nil && ctx.Value(candyUpstreamContextKey{}) == true
}

func (s *AccountTestService) candyTarget(account *Account) (candyTarget, bool) {
	// GetCredential accepts historical numeric timestamps and treats other
	// malformed values as empty. A non-string base_url must never silently
	// redirect a third-party key to the default OpenAI host.
	fields := []string{"api_key", "base_url"}
	if account.IsOpenAIOAuth() {
		fields = []string{"access_token", "chatgpt_account_id", "user_agent"}
	}
	for _, key := range fields {
		if value, set := account.Credentials[key]; set {
			if _, ok := value.(string); !ok {
				return candyTarget{}, false
			}
		}
	}
	target := candyTarget{account: account}
	base := account.GetOpenAIBaseURL()
	target.token = account.GetOpenAIProtocolAPIKey()
	if account.IsOpenAIOAuth() {
		base = chatgptCodexAPIURL
		target.token = account.GetOpenAIAccessToken()
		tenant := account.GetChatGPTAccountID()
		if strings.TrimSpace(tenant) == "" || !httpguts.ValidHeaderFieldValue(tenant) ||
			!httpguts.ValidHeaderFieldValue(account.GetOpenAIUserAgent()) ||
			(account.Credentials["expires_at"] != nil && account.GetOpenAITokenExpiresAt() == nil) {
			return candyTarget{}, false
		}
	}
	validated, err := s.validateUpstreamBaseURL(base)
	if err != nil || target.token == "" || strings.ContainsAny(target.token, " \t") || !httpguts.ValidHeaderFieldValue(target.token) {
		return candyTarget{}, false
	}
	parsed, err := url.Parse(validated)
	if err != nil || parsed.User != nil || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return candyTarget{}, false
	}
	target.endpoint = buildOpenAIResponsesURLForPlatform(account.Platform, validated)
	if account.ProxyID != nil {
		proxy := account.Proxy
		if proxy == nil || proxy.ID <= 0 || proxy.ID != *account.ProxyID || !proxy.IsActive() || proxy.IsExpired(time.Now()) ||
			proxy.Port < 1 || proxy.Port > 65535 || (proxy.Username == "") != (proxy.Password == "") {
			return candyTarget{}, false
		}
		target.proxy, _, err = proxyurl.Parse(proxy.URL())
		if err != nil || target.proxy == "" {
			return candyTarget{}, false
		}
	}
	return target, true
}

func candyHeaderKey(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

// A fixed request, thread or installation identity could link independent
// rounds. Include both HTTP and metadata spellings used by Codex clients.
var candyScopeHeaders = func() map[string]bool {
	names := map[string]bool{
		"idempotency-key": true, "x-idempotency-key": true,
		"prompt-cache-key": true, "previous-response-id": true,
		"parent-thread-id": true, codexParentThreadIDHeader: true, openAISubagentHeader: true,
		openAIWSTurnStateHeader: true, openAIWSTurnMetadataHeader: true,
	}
	for _, name := range explicitOpenAIHeaderSessionNames {
		names[candyHeaderKey(name)] = true
	}
	for _, field := range codexAccountIdentityFields {
		name := candyHeaderKey(field.name)
		names[name] = true
		if !strings.HasPrefix(name, "x-") {
			names["x-codex-"+name] = true
		}
	}
	return names
}()

func (target candyTarget) request(ctx context.Context, model, effort, prompt string) (*http.Request, error) {
	payload := map[string]any{
		"model": model, "stream": true, "store": false,
		"reasoning": map[string]string{"effort": effort},
		"input": []map[string]any{{
			"role": "user", "content": []map[string]string{{"type": "input_text", "text": prompt}},
		}},
	}
	if target.account.IsOpenAIOAuth() {
		// The Codex endpoint requires instructions and rejects max_output_tokens.
		payload["instructions"] = "请独立解答用户的题目，遵守题面指定的输出格式。"
	} else {
		payload["max_output_tokens"] = 4096
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx = WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI))
	ctx = context.WithValue(ctx, candyUpstreamContextKey{}, true)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.GetBody = nil // A paid probe must not be replayed by a retrying transport.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+target.token)
	if target.account.IsOpenAIOAuth() {
		ensureCodexIdentityHeaders(req.Header)
		setOpenAIChatGPTAccountHeaders(req.Header, target.account)
		enforceCodexIdentityHeadersWithUA(req.Header, target.account.GetOpenAIUserAgent())
	} else if !isOfficialOpenAIModelsBaseURL(target.endpoint) {
		applyOpenAICodexProbeHeaders(req.Header)
	}
	// A management request has no end-user identity. Never interpolate an
	// inherited gateway scope into account-specific headers.
	windowID := req.Header.Get(openAIWSWindowIDHeader)
	target.account.ApplyHeaderOverrides(withoutHeaderOverrideRequestScope(ctx), req.Header)
	for name := range req.Header {
		if candyScopeHeaders[candyHeaderKey(name)] {
			delete(req.Header, name)
		}
	}
	// Only the compatible API-key probe generated a per-request window.
	// Neither the official API nor OAuth needs an injected session here.
	if windowID != "" {
		req.Header.Set(openAIWSWindowIDHeader, windowID)
	}
	return req, nil
}

// CallCandy performs a single pinned Responses call. Only a failed reservation
// is returned as an error. Upstream failures are safe, stable observation codes,
// with none of the recovery, quota writeback or failover of a connectivity test.
func (s *AccountTestService) CallCandy(
	ctx context.Context, account *Account, model, upstreamModel, effort, prompt string,
	beforeSend func() error, onCalled func(),
) (candy.Observation, error) {
	if ctx.Err() != nil {
		return candyTransportFailure(ctx.Err()), nil
	}
	options, target := s.candyPreflight(ctx, account, model)
	if code := options.Check(model, effort); code != "" {
		return candy.Observation{ErrorCode: code}, nil
	}
	if upstreamModel == "" || ResolveOpenAIAccountUpstreamModelForRequest(target.account, model, false) != upstreamModel {
		return candy.Observation{ErrorCode: "mapping_changed"}, nil
	}
	if s.httpUpstream == nil || beforeSend == nil || onCalled == nil || prompt == "" {
		return candy.Observation{ErrorCode: "internal_error"}, nil
	}
	req, err := target.request(ctx, upstreamModel, effort, prompt)
	if err != nil {
		return candy.Observation{ErrorCode: "internal_error"}, nil
	}
	if validator, ok := s.httpUpstream.(candyHostValidator); ok {
		req, err = validator.ValidateCandyHost(req)
		if ctx.Err() != nil {
			return candyTransportFailure(ctx.Err()), nil
		}
		if err != nil || req == nil {
			return candy.Observation{ErrorCode: "account_unavailable"}, nil
		}
	}
	// Record a started call promptly even while waiting for slow response
	// headers. A transport may not implement tracing (or fail before a write),
	// so notify on return too. OnceFunc synchronizes with any active trace.
	// This only proves an attempted dispatch, never receipt or billing.
	notify := sync.OnceFunc(onCalled)
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { notify() },
	}))
	profile := s.tlsFPProfileService.ResolveTLSProfile(target.account)
	if err := beforeSend(); err != nil {
		return candy.Observation{}, err
	}
	if s.pluginManager.ShouldRouteOpenAIOAuth(target.account) {
		return candy.Observation{ErrorCode: "plugin_unsupported"}, nil
	}
	if err := ctx.Err(); err != nil {
		return candyTransportFailure(err), nil
	}
	resp, err := s.httpUpstream.DoWithTLS(req, target.proxy, target.account.ID, target.account.Concurrency, profile)
	var closeLimitBody func()
	if resp != nil && resp.Body != nil {
		if resp.StatusCode == http.StatusTooManyRequests {
			closeLimitBody = sync.OnceFunc(func() { _ = resp.Body.Close() })
			defer closeLimitBody()
		} else {
			defer func() { _ = resp.Body.Close() }()
		}
	}
	if !errors.Is(err, ErrCandyNotDispatched) {
		notify()
	}
	if ctx.Err() != nil {
		return candyTransportFailure(ctx.Err()), nil
	}
	if errors.Is(err, ErrCandyNotDispatched) {
		return candy.Observation{ErrorCode: "account_unavailable"}, nil
	}
	if errors.Is(err, context.Canceled) {
		// The request context is still live, so the peer/transport stopped it.
		return candy.Observation{ErrorCode: "transport_error"}, nil
	}
	if err != nil {
		return candyTransportFailure(err), nil
	}
	if resp == nil {
		return candy.Observation{ErrorCode: "empty_response"}, nil
	}
	switch resp.StatusCode {
	case http.StatusOK:
		result := candy.ReadResponse(resp.Body, resp.Header.Get("Content-Type"), upstreamModel, effort)
		if ctx.Err() != nil {
			return candyTransportFailure(ctx.Err()), nil
		}
		if result.ErrorCode == "cancelled" {
			result.ErrorCode = "transport_error"
		}
		if target.sensitiveOutput(result.Output, req.Header) {
			result.Output, result.ErrorCode = "", "invalid_response"
		}
		return result, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return candy.Observation{ErrorCode: "unauthorized"}, nil
	case http.StatusTooManyRequests:
		// The status already confirms a limit. Bound the optional diagnostic
		// read separately so a stalled error page cannot occupy a model slot
		// for the entire call timeout. The isolated transport's Close cancels
		// the underlying request before waiting for an active Read to end.
		if closeLimitBody != nil {
			timer := time.AfterFunc(250*time.Millisecond, closeLimitBody)
			defer timer.Stop()
		}
		limit := candy.ClassifyHTTP429(resp.Header, resp.Body, target.account.IsOpenAIOAuth(), upstreamModel, time.Now())
		if ctx.Err() != nil {
			return candyTransportFailure(ctx.Err()), nil
		}
		return candy.Observation{ErrorCode: "rate_limited", RateLimit: limit}, nil
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return candy.Observation{ErrorCode: "timeout"}, nil
	default:
		return candy.Observation{ErrorCode: "upstream_error"}, nil
	}
}

func candyTransportFailure(err error) candy.Observation {
	var networkErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return candy.Observation{ErrorCode: "cancelled"}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkErr) && networkErr.Timeout():
		return candy.Observation{ErrorCode: "timeout"}
	default:
		return candy.Observation{ErrorCode: "transport_error"}
	}
}

// Reject reflected credentials as a whole. Rewriting only parts of an answer
// could turn an invalid last line into a gradeable one.
var candySecretPattern = regexp.MustCompile(`(?i)\b(?:(?:authorization|cookie|api[_ -]?key|(?:access|refresh|id|session)[_ -]?token|password|secret|chatgpt[-_]account[-_]id|proxy[-_]authorization|client[-_]secret|token)["']?\s*[:=]|(?:basic|bearer)\s+\S+|[\w.+-]+@[\w.-]+\.[a-z]+|(?:sk|rk|sess|at)-[a-z0-9_-]{8,}|eyJ[\w-]+\.[\w-]+\.[\w-]+|(?:https?|socks5h?)://)`)

var candySecretHeaderName = regexp.MustCompile(`(?i)(auth|token|secret|cookie|password|api[-_]?key|credential)`)

func (target candyTarget) sensitiveOutput(output string, headers http.Header) bool {
	if output == "" {
		return false
	}
	if candySecretPattern.MatchString(output) || strings.Contains(output, target.token) {
		return true
	}
	for _, key := range []string{"api_key", "access_token", "refresh_token", "id_token", "chatgpt_account_id", "chatgpt_user_id", "organization_id", "email"} {
		if value := target.account.GetCredential(key); value != "" && strings.Contains(output, value) {
			return true
		}
	}
	// Short feature flags and usernames such as "1" or "a" occur naturally
	// inside correct answers. Check these as lines or complete fields. Secrets
	// must never be reflected, even if they happen to be short.
	shortValues := make(map[string]bool)
	if proxy := target.account.Proxy; proxy != nil {
		if proxy.Password != "" && strings.Contains(output, proxy.Password) {
			return true
		}
		if len(proxy.Username) >= 4 && strings.Contains(output, proxy.Username) {
			return true
		}
		if proxy.Username != "" && len(proxy.Username) < 4 {
			shortValues[proxy.Username] = true
		}
	}
	for name, values := range headers {
		for _, value := range values {
			if value == "" {
				continue
			}
			if len(value) < 4 && !candySecretHeaderName.MatchString(name) {
				shortValues[value] = true
			} else if strings.Contains(output, value) {
				return true
			}
		}
	}
	// A header name by itself can be ordinary prose. A complete outgoing
	// header line remains sensitive, including short values and mixed casing.
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if shortValues[line] {
			return true
		}
		name, _, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		switch name {
		case "host", "content-length", "accept-encoding", "connection", "user-agent", "transfer-encoding", "proxy-username", "proxy_username":
			return true // Includes implicit headers added by net/http.
		}
		if getHeaderRaw(headers, name) != "" {
			return true
		}
	}
	return false
}
