package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The same account remains eligible in other groups. Only requests in
// group 73 count towards the simulated removal between two attempts.
type openAIAdmissionTestGuard struct {
	allow     int32
	attempts  atomic.Int32
	accountID atomic.Int64
}

type openAIAdmissionPauseGuard struct {
	attempts int
}

func (g *openAIAdmissionPauseGuard) CheckCandyMonitorAdmission(_ context.Context, _ *int64, id int64) error {
	g.attempts++
	if id == 10 {
		return errors.New("paused")
	}
	return nil
}

func TestOpenAIAdmissionAccountPauseIncludesUngroupedHTTPAndWS(t *testing.T) {
	svc := &OpenAIGatewayService{}
	guard := &openAIAdmissionPauseGuard{}
	svc.SetCandyMonitorAdmissionGuard(guard)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	a := &Account{ID: 10, Platform: PlatformOpenAI}
	ctx := t.Context()
	require.NoError(t, svc.admitOpenAIRequest(ctx, c, a, nil), "unrelated background work")
	c.Set("api_key", &APIKey{})
	require.ErrorIs(t, svc.admitOpenAIRequest(ctx, c, a, nil), ErrOpenAIAdmissionDenied)
	for _, group := range []int64{0, 20, 21} {
		c.Set("api_key", &APIKey{GroupID: &group})
		require.ErrorIs(t, svc.admitOpenAIRequest(ctx, c, a, nil), ErrOpenAIAdmissionDenied)
		dial := svc.openAIWSDialAdmission(group, a.ID)
		require.NotNil(t, dial)
		require.ErrorIs(t, dial(ctx), ErrOpenAIAdmissionDenied)
		require.ErrorIs(t, svc.checkOpenAIAdmission(ctx, &group, a.ID), ErrOpenAIAdmissionDenied)
		require.NoError(t, svc.openAIWSDialAdmission(group, 11)(ctx))
	}
	require.Equal(t, 13, guard.attempts)
}

func (g *openAIAdmissionTestGuard) CheckCandyMonitorAdmission(_ context.Context, gid *int64, accountID int64) error {
	if gid == nil || *gid != 73 {
		return nil
	}
	g.accountID.Store(accountID)
	if g.attempts.Add(1) > g.allow {
		return errors.New("private membership query detail")
	}
	return nil
}

func TestOpenAIAdmissionGuardPublication(t *testing.T) {
	svc := &OpenAIGatewayService{}
	gid := int64(73)
	guard := &openAIAdmissionTestGuard{}
	svc.SetCandyMonitorAdmissionGuard(guard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 128; i++ {
			svc.SetCandyMonitorAdmissionGuard(guard)
			svc.SetCandyMonitorAdmissionGuard(nil)
		}
	}()
	for i := 0; i < 128; i++ {
		require.ErrorIs(t, svc.checkOpenAIAdmission(context.Background(), &gid, 1), ErrOpenAIAdmissionDenied)
	}
	<-done
	require.EqualValues(t, 128, guard.attempts.Load())
}

func TestOpenAIAdmissionChatFallbackRechecksMembership(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	account := structuredInputRetryTestAccount()
	guard := &openAIAdmissionTestGuard{allow: 1}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","code":"invalid_type","param":"input","message":"Invalid type for 'input': expected a string, but got an array instead."}}`)),
		},
		{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader("data: " + `{"type":"response.completed","response":{"id":"resp_peer","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n")),
		},
	}}
	svc := &OpenAIGatewayService{cfg: structuredInputRetryTestConfig(), httpUpstream: upstream}
	svc.SetCandyMonitorAdmissionGuard(guard)
	forward := func(groupID int64) (*OpenAIForwardResult, *httptest.ResponseRecorder, error) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("api_key", &APIKey{GroupID: &groupID})
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
		return result, rec, err
	}

	result, rec, err := forward(73)
	require.ErrorIs(t, err, ErrOpenAIAdmissionDenied)
	require.NotContains(t, err.Error(), "private")
	require.Nil(t, result)
	require.Empty(t, rec.Body.String(), "local denial must reach the handler before any response is committed")
	require.EqualValues(t, 2, guard.attempts.Load())
	require.Equal(t, account.ID, guard.accountID.Load())
	require.Len(t, upstream.requests, 1, "raw fallback must not reuse an old admission")
	require.Equal(t, "/v1/responses", upstream.requests[0].URL.Path)

	result, _, err = forward(74)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.requests, 2)
	require.EqualValues(t, 2, guard.attempts.Load())
}

func TestOpenAIAdmissionResponsesTransportRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed bool
	}{{"removed_before_retry", true}, {"no_monitor", false}} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &openAIResetRetryUpstream{
				errors:    []error{syscall.ECONNRESET, nil},
				responses: []*http.Response{nil, openAIResetRetryStreamResponse("retry", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
			}
			c, rec, body, svc := newOpenAIResetRetryForward(t, upstream, nil)
			gid := int64(73)
			c.Set("api_key", &APIKey{GroupID: &gid})
			guard := &openAIAdmissionTestGuard{allow: 1}
			if tc.managed {
				svc.SetCandyMonitorAdmissionGuard(guard)
			}
			result, err := svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), body)
			if tc.managed {
				require.ErrorIs(t, err, ErrOpenAIAdmissionDenied)
				require.Nil(t, result)
				require.Empty(t, rec.Body.String())
				require.Len(t, upstream.requests, 1)
				require.EqualValues(t, 2, guard.attempts.Load())
				return
			}
			require.NoError(t, err)
			require.Len(t, upstream.requests, 2)
			require.Equal(t, 5, result.Usage.InputTokens)
			require.Contains(t, rec.Body.String(), "response.completed")
		})
	}
}

func TestOpenAIAdmissionResponsesRejectedFieldRetry(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","stream":false,"truncation":"auto","input":"keep"}`)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: 'truncation'.","param":"truncation"}}`),
	}}
	svc := newOpenAIRejectedFieldTestService(upstream)
	c := newOpenAIRejectedFieldTestContext(body)
	gid := int64(73)
	c.Set("api_key", &APIKey{GroupID: &gid})
	guard := &openAIAdmissionTestGuard{allow: 1}
	svc.SetCandyMonitorAdmissionGuard(guard)
	result, err := svc.Forward(context.Background(), c, newOpenAIRejectedFieldTestAccount(), body)
	require.ErrorIs(t, err, ErrOpenAIAdmissionDenied)
	require.Nil(t, result)
	require.False(t, c.Writer.Written())
	require.EqualValues(t, 2, guard.attempts.Load())
	require.Len(t, upstream.requests, 1)
}

func TestOpenAIAdmissionWSHTTPBridgeRejectsBeforeSend(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	guard := &openAIAdmissionTestGuard{}
	svc.SetCandyMonitorAdmissionGuard(guard)
	account := &Account{ID: 129, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	gid := int64(73)
	c.Set("api_key", &APIKey{GroupID: &gid})
	payload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","previous_response_id":"resp_old","input":[{"role":"user","content":"continue"}]}`)
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
		context.Background(), c, account, "access-token", payload, len(payload),
		"gpt-5.6-sol", "", "", "", "", 2, nil,
		func([]byte) error { t.Fatal("unexpected downstream frame"); return nil },
	)
	require.Nil(t, result)
	requireOpenAIAdmissionReconnect(t, err)
	require.Empty(t, upstream.requests)
	require.EqualValues(t, 1, guard.attempts.Load())
}

func requireOpenAIAdmissionReconnect(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, ErrOpenAIAdmissionDenied)
	var closeErr *OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	var failover *UpstreamFailoverError
	require.False(t, errors.As(err, &failover))
}

// Every unexpected handshake would return a quota signal shared across groups.
type openAIAdmissionWSDialer struct {
	calls   atomic.Int32
	allowed []openAIWSClientConn
}

func (d *openAIAdmissionWSDialer) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	i := int(d.calls.Add(1)) - 1
	if i < len(d.allowed) {
		return d.allowed[i], 0, nil, nil
	}
	headers := make(http.Header)
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "7200")
	headers.Set("x-codex-primary-window-minutes", "10080")
	headers.Set("Retry-After", "7200")
	return nil, http.StatusTooManyRequests, headers, errors.New("rate limited")
}

func monitorOpenAIAdmissionWSHealth(svc *OpenAIGatewayService, account *Account) *openAIWSRateLimitSignalRepo {
	repo := &openAIWSRateLimitSignalRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{*account}}}
	svc.accountRepo = repo
	svc.rateLimitService = &RateLimitService{accountRepo: repo}
	return repo
}

func requireOpenAIAdmissionWSUnchanged(t *testing.T, svc *OpenAIGatewayService, repo *openAIWSRateLimitSignalRepo) {
	t.Helper()
	require.Empty(t, repo.rateLimitCalls)
	require.Empty(t, repo.updateExtra)
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(&repo.accounts[0], "gpt-5.1"))
	recorder, ok := svc.httpUpstream.(*httpUpstreamRecorder)
	require.True(t, ok)
	require.Empty(t, recorder.requests, "no HTTP failover for local denial")
}

func TestOpenAIAdmissionWSPassthroughRejectsRemovedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		allowed int32
		msgType coderws.MessageType
	}{
		{"before_dial", 0, coderws.MessageText},
		{"before_first_write", 1, coderws.MessageText},
		{"next_text", 2, coderws.MessageText},
		{"next_binary", 2, coderws.MessageBinary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			upstream := newStagedPassthroughConn()
			svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
			guard := &openAIAdmissionTestGuard{allow: tc.allowed}
			svc.SetCandyMonitorAdmissionGuard(guard)
			account := passthroughLifecycleAccount()
			dialer := &openAIAdmissionWSDialer{}
			if tc.allowed > 0 {
				dialer.allowed = []openAIWSClientConn{upstream}
			}
			svc.openaiWSPassthroughDialer = dialer
			repo := monitorOpenAIAdmissionWSHealth(svc, account)
			gid := int64(73)
			var completed, rejected atomic.Int32
			hooks := &OpenAIWSIngressHooks{AfterTurn: func(_ int, _ *OpenAIForwardResult, err error) {
				if err == nil {
					completed.Add(1)
				} else if errors.Is(err, ErrOpenAIAdmissionDenied) {
					rejected.Add(1)
				}
			}}
			server, serverErr := startOpenAIWSHookRecordingServerForGroup(t, ctx, svc, account, hooks, &gid)
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			if tc.allowed == 2 {
				requirePassthroughUpstreamWrite(t, upstream, 2*time.Second)
				upstream.Send(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
				_, err := readPassthroughLifecycleFrame(t, client, 2*time.Second)
				require.NoError(t, err)
				require.NoError(t, client.Write(ctx, tc.msgType, []byte(`{"type":"response.create","model":"gpt-5.1"}`)))
				// Acknowledge the server's close control frame.
				_, _ = readPassthroughLifecycleFrame(t, client, 2*time.Second)
			}
			select {
			case err := <-serverErr:
				requireOpenAIAdmissionReconnect(t, err)
			case <-ctx.Done():
				t.Fatal("ingress did not exit after local denial")
			}
			require.Equal(t, account.ID, guard.accountID.Load())
			require.Equal(t, tc.allowed+1, guard.attempts.Load())
			require.EqualValues(t, len(dialer.allowed), dialer.calls.Load())
			requireOpenAIAdmissionWSUnchanged(t, svc, repo)
			if tc.allowed == 2 {
				require.EqualValues(t, 1, completed.Load())
				require.EqualValues(t, 1, rejected.Load(), "the rejected follow-up must finalize once")
			} else {
				require.Zero(t, completed.Load())
			}
			require.Empty(t, upstream.writes, "no rejected frame or replay may reach upstream")
		})
	}
}

func TestOpenAIAdmissionWSPoolRechecksInternalRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		allowed int32
		dials   int
		writes  int
	}{
		{"before_dial", 0, 0, 0},
		{"before_first_write", 1, 1, 0},
		{"before_retry_dial", 2, 1, 1},
		{"before_retry_write", 3, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
			cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeCtxPool
			first := &openAIWSCaptureConn{} // EOF before any client output forces an internal retry.
			second := &openAIWSCaptureConn{}
			pool := newOpenAIWSConnPool(cfg)
			defer pool.Close()
			dialer := &openAIAdmissionWSDialer{allowed: []openAIWSClientConn{first, second}[:tc.dials]}
			pool.setClientDialerForTest(dialer)
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
			repo := monitorOpenAIAdmissionWSHealth(svc, account)
			guard := &openAIAdmissionTestGuard{allow: tc.allowed}
			svc.SetCandyMonitorAdmissionGuard(guard)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			gid := int64(73)
			var finalized atomic.Int32
			hooks := &OpenAIWSIngressHooks{AfterTurn: func(_ int, _ *OpenAIForwardResult, err error) {
				if errors.Is(err, ErrOpenAIAdmissionDenied) {
					finalized.Add(1)
				}
			}}
			server, serverErr := startOpenAIWSHookRecordingServerForGroup(t, ctx, svc, account, hooks, &gid)
			defer server.Close()
			client := dialPassthroughLifecycleClient(t, server)
			defer func() { _ = client.CloseNow() }()
			select {
			case err := <-serverErr:
				requireOpenAIAdmissionReconnect(t, err)
			case <-ctx.Done():
				t.Fatal("pooled ingress did not exit")
			}
			require.EqualValues(t, 1, finalized.Load())
			require.Equal(t, tc.allowed+1, guard.attempts.Load())
			require.EqualValues(t, tc.dials, dialer.calls.Load())
			requireOpenAIAdmissionWSUnchanged(t, svc, repo)
			inflight, waiters, _ := pool.AccountPoolLoad(account.ID)
			require.Zero(t, inflight)
			require.Zero(t, waiters)
			ap := pool.getOrCreateAccountPool(account.ID)
			ap.mu.Lock()
			creating, failures := ap.creating, ap.prewarmFails
			ap.mu.Unlock()
			require.Zero(t, creating)
			require.Zero(t, failures)
			first.mu.Lock()
			defer first.mu.Unlock()
			second.mu.Lock()
			defer second.mu.Unlock()
			require.Len(t, first.writes, tc.writes)
			require.Empty(t, second.writes)
		})
	}
}

func TestOpenAIAdmissionWSHTTPIngressRejectsBeforeDial(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := newOpenAIWSV2TestConfig()
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	account := passthroughLifecycleAccount()
	account.Extra = map[string]any{"responses_websockets_v2_enabled": true}
	account.Credentials["base_url"] = "https://compat.example"
	svc := newPassthroughLifecycleService(cfg, newStagedPassthroughConn())
	pool := svc.getOpenAIWSConnPool()
	defer pool.Close()
	dialer := &openAIAdmissionWSDialer{}
	pool.setClientDialerForTest(dialer)
	repo := monitorOpenAIAdmissionWSHealth(svc, account)
	guard := &openAIAdmissionTestGuard{}
	svc.SetCandyMonitorAdmissionGuard(guard)
	gid := int64(73)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "unit-test-agent/1.0")
	c.Set("api_key", &APIKey{GroupID: &gid})
	body := []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.ErrorIs(t, err, ErrOpenAIAdmissionDenied)
	require.Nil(t, result)
	require.False(t, c.Writer.Written())
	require.EqualValues(t, 1, pool.SnapshotMetrics().AcquireTotal)
	require.EqualValues(t, 1, guard.attempts.Load())
	require.Zero(t, dialer.calls.Load())
	requireOpenAIAdmissionWSUnchanged(t, svc, repo)
}

func TestOpenAIAdmissionWSDelayedPrewarmCancelsBatch(t *testing.T) {
	cfg := newOpenAIWSV2TestConfig()
	account := passthroughLifecycleAccount()
	svc := &OpenAIGatewayService{cfg: cfg}
	guard := &openAIAdmissionTestGuard{}
	svc.SetCandyMonitorAdmissionGuard(guard)
	pool := svc.getOpenAIWSConnPool()
	defer pool.Close()
	dialer := &openAIAdmissionWSDialer{}
	pool.setClientDialerForTest(dialer)
	req := openAIWSAcquireRequest{
		Account: account, WSURL: "wss://compat.example/v1/responses",
		BeforeDial: svc.openAIWSDialAdmission(73, account.ID),
	}
	ap := pool.getOrCreateAccountPool(account.ID)
	pool.recordLastSuccessfulAcquire(account.ID, 0, req)
	ap.mu.Lock()
	ap.prewarmActive = true
	ap.prewarmUntil = time.Now().Add(time.Minute)
	ap.creating = 4 // Three prewarms and one unrelated acquire.
	pending := cloneOpenAIWSAcquireRequest(*ap.lastAcquire)
	ap.mu.Unlock()
	pool.prewarmConns(account.ID, pending, 3)
	require.Zero(t, dialer.calls.Load())
	require.EqualValues(t, 1, guard.attempts.Load())
	ap.mu.Lock()
	defer ap.mu.Unlock()
	require.False(t, ap.prewarmActive)
	require.True(t, ap.prewarmUntil.IsZero())
	require.Equal(t, 1, ap.creating)
	require.Zero(t, ap.prewarmFails)
}
