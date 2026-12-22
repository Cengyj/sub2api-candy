//go:build unit

package repository

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type candyHTTPSettings struct{ service.SettingRepository }

func (candyHTTPSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return nil, nil
}

type candyHTTPProbe struct {
	*httpUpstreamService
	send func(*http.Request, string) (*http.Response, error)
}

func (p candyHTTPProbe) DoWithTLS(req *http.Request, proxy string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.send(req, proxy)
}

// Start with the real service builder so the repository sees a legitimate,
// internal-only marker, scoped credentials and a normal HTTP dispatch trace.
func (p candyHTTPProbe) run(t *testing.T, ctx context.Context, endpoint string, proxy *service.Proxy, want string, armed, called int32) {
	t.Helper()
	cfg := p.cfg
	account := &service.Account{
		ID: 739, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 3,
		Credentials: map[string]any{"api_key": "unit-test-key", "base_url": endpoint},
		Extra:       map[string]any{"openai_responses_supported": true},
	}
	if proxy != nil {
		account.Proxy, account.ProxyID = proxy, &proxy.ID
	}
	s := service.NewAccountTestService(nil, nil, nil, nil, nil, p, cfg, nil)
	s.SetOpenAIGatewayService(&service.OpenAIGatewayService{})
	s.SetSettingService(service.NewSettingService(candyHTTPSettings{}, cfg))
	var arms, calls atomic.Int32
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := s.CallCandy(ctx, account, "gpt-5.4", "gpt-5.4", "medium",
		strings.Repeat("x", upstreamGzipMinBodyBytes), func() error { arms.Add(1); return nil }, func() { calls.Add(1) })
	require.NoError(t, err)
	require.Equal(t, want, result.ErrorCode)
	require.Equal(t, armed, arms.Load())
	require.Equal(t, called, calls.Load())
}

func newCandyHTTPProbe() candyHTTPProbe {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true // loopback fixtures only
	cfg.Gateway.OpenAIHTTP2.Enabled = true
	cfg.Gateway.OpenAIHTTP2.AllowProxyFallbackToHTTP1 = true
	cfg.Gateway.OpenAIHTTP2.FallbackErrorThreshold = 1
	cfg.Gateway.UpstreamGzipRequestHosts = []string{"127.0.0.1"}
	return candyHTTPProbe{httpUpstreamService: NewHTTPUpstream(cfg).(*httpUpstreamService)}
}

func candyHTTPProxy(srv *httptest.Server) *service.Proxy {
	addr := srv.Listener.Addr().(*net.TCPAddr)
	return &service.Proxy{ID: 9, Protocol: "http", Host: addr.IP.String(), Port: addr.Port, Status: service.StatusActive, Username: "fixture-user", Password: "fixture-pass"}
}

func TestCandyHTTPUpstreamIsolatedSingleDispatch(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)
	var direct, received, replayed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		if r.Method != http.MethodPost || r.URL.String() != target.URL+"/v1/responses" || !r.Close ||
			r.Header.Get("Authorization") != "Bearer unit-test-key" || r.Header.Get("Content-Encoding") != "" ||
			r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-Idempotency-Key") != "" ||
			r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("fixture-user:fixture-pass")) {
			t.Error("unexpected proxy route, replay headers, connection mode, encoding or credentials")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || len(raw) <= upstreamGzipMinBodyBytes {
			t.Error("actual request body was absent or compressed")
		}
		w.Header().Set("Location", target.URL+"/unused")
		w.WriteHeader(http.StatusFound)
	}))
	defer proxy.Close()
	accountProxy := candyHTTPProxy(proxy)
	p := newCandyHTTPProbe()
	key, _, err := normalizeProxyURL(accountProxy.URL())
	require.NoError(t, err)
	expired := time.Now().Add(-time.Minute)
	state := &openAIHTTP2FallbackState{errorCount: 1, fallbackUntil: expired}
	p.openAIHTTP2Fallbacks.Store(key, state)
	for _, useTLS := range []bool{true, false} {
		var body io.ReadCloser
		p.send = func(req *http.Request, proxyURL string) (*http.Response, error) {
			require.True(t, service.IsCandyUpstreamRequest(req.Context()))
			req.Header["iDeMpOtEnCy-KeY"] = []string{"stale"}
			req.Header.Set("X-Idempotency-Key", "stale")
			req.GetBody = func() (io.ReadCloser, error) {
				replayed.Add(1)
				return nil, errors.New("unexpected replay")
			}
			var resp *http.Response
			var err error
			if useTLS {
				resp, err = p.httpUpstreamService.DoWithTLS(req, proxyURL, 739, 3, nil)
			} else {
				resp, err = p.Do(req, proxyURL, 739, 3)
			}
			require.NoError(t, err)
			require.Nil(t, resp.Request.GetBody)
			body = resp.Body
			return resp, nil
		}
		p.run(t, t.Context(), target.URL, accountProxy, "upstream_error", 1, 1)
		require.NotNil(t, body)
		_, err := body.Read(make([]byte, 1))
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
		require.NoError(t, body.Close())
	}
	require.EqualValues(t, 2, received.Load())
	require.Zero(t, direct.Load())
	require.Zero(t, replayed.Load())
	require.Empty(t, p.clients)
	require.Equal(t, 1, state.errorCount)
	require.Equal(t, expired, state.fallbackUntil)
	require.NotContains(t, logs.String(), "fixture-")
	require.NotContains(t, logs.String(), "unit-test-key")
}

func TestCandyHTTPUpstreamLocalRejectionsDoNotCount(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received.Add(1) }))
	defer server.Close()
	p := newCandyHTTPProbe()
	p.send = func(*http.Request, string) (*http.Response, error) {
		t.Fatal("private destination reached dispatch")
		return nil, nil
	}
	p.run(t, service.WithHTTPUpstreamPublicHostsOnly(t.Context()), server.URL, nil, "account_unavailable", 0, 0)
	p.run(t, service.WithHTTPUpstreamPublicHostsOnly(t.Context()), strings.Replace(server.URL, "127.0.0.1", "localhost", 1), nil, "account_unavailable", 0, 0)
	for _, variant := range []string{"bad proxy", "unexpected fingerprint", "lost verification", "cancelled"} {
		t.Run(variant, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "account_unavailable"
			if variant == "cancelled" {
				want = "cancelled"
			}
			p.send = func(req *http.Request, proxy string) (*http.Response, error) {
				var fp *tlsfingerprint.Profile
				switch variant {
				case "cancelled":
					cancel()
				case "unexpected fingerprint":
					fp = &tlsfingerprint.Profile{Name: "fixture-profile"}
				case "lost verification":
					req = req.WithContext(service.WithHTTPUpstreamPublicHostsOnly(req.Context()))
				case "bad proxy":
					proxy = "http://fixture-user:fixture-pass@%"
				}
				resp, err := p.httpUpstreamService.DoWithTLS(req, proxy, 739, 3, fp)
				require.ErrorIs(t, err, service.ErrCandyNotDispatched)
				require.NotContains(t, err.Error(), "fixture-")
				return resp, err
			}
			p.run(t, ctx, server.URL, nil, want, 1, 0)
		})
	}
	require.Zero(t, received.Load())
	require.Empty(t, p.clients)
}

func TestCandyHTTPUpstreamUnlabelledStream(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		// Suppress net/http's automatic text/plain response header.
		w.Header()["Content-Type"] = nil
		_, _ = io.WriteString(w, "eve")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, `nt: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"FINAL_ANSWER: 21"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed"}}

`)
	}))
	defer srv.Close()
	p := newCandyHTTPProbe()
	p.send = func(req *http.Request, proxy string) (*http.Response, error) {
		resp, err := p.Do(req, proxy, 739, 3)
		require.NoError(t, err)
		require.Empty(t, resp.Header.Get("Content-Type"))
		return resp, nil
	}
	p.run(t, t.Context(), srv.URL, nil, "", 1, 1)
	require.EqualValues(t, 1, received.Load())
}

func TestCandyHTTPUpstreamCancelsActiveStream(t *testing.T) {
	var received atomic.Int32
	disconnected, stop := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if received.Add(1) != 1 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": heartbeat\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(disconnected)
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := newCandyHTTPProbe()
	p.send = func(req *http.Request, proxy string) (*http.Response, error) {
		resp, err := p.Do(req, proxy, 739, 3)
		require.NoError(t, err)
		cancel()
		return resp, nil
	}
	p.run(t, ctx, srv.URL, nil, "cancelled", 1, 1)
	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream stream remained open after cancellation")
	}
	require.EqualValues(t, 1, received.Load())
	require.Empty(t, p.clients)
}

func TestCandyHTTPUpstreamTLSAndProxyFailure(t *testing.T) {
	var received, tunnels atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if r.TLS == nil || r.ProtoMajor != 1 {
			t.Error("a dedicated TLS HTTP/1 connection is required")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{\"status\":\"completed\",\"output\":[{\"role\":\"assistant\",\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"FINAL_ANSWER: 21\"}]}]}")
	}))
	defer srv.Close()
	p := newCandyHTTPProbe()
	p.send = func(req *http.Request, proxy string) (*http.Response, error) {
		transport, err := p.candyTransport(req, proxy, nil)
		require.NoError(t, err)
		defer transport.CloseIdleConnections()
		require.False(t, transport.ForceAttemptHTTP2)
		require.True(t, transport.DisableKeepAlives)
		// Trust only this test CA. Production continues to verify system roots.
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		return resp, nil
	}
	p.run(t, t.Context(), srv.URL, nil, "", 1, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels.Add(1)
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("expected an authenticated CONNECT")
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error("failed to simulate a proxy error")
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 407 fixture-private-status\r\nContent-Length: 0\r\n\r\n")
		_ = rw.Flush()
	}))
	defer proxy.Close()
	p.send = func(req *http.Request, rawProxy string) (*http.Response, error) {
		resp, err := p.httpUpstreamService.DoWithTLS(req, rawProxy, 739, 3, nil)
		require.ErrorIs(t, err, errCandyTransport)
		require.NotContains(t, err.Error(), "fixture-")
		return resp, err
	}
	p.run(t, t.Context(), srv.URL, candyHTTPProxy(proxy), "transport_error", 1, 1)
	require.EqualValues(t, 1, received.Load())
	require.EqualValues(t, 1, tunnels.Load())
	require.Empty(t, p.clients)
	p.openAIHTTP2Fallbacks.Range(func(_, _ any) bool {
		t.Error("dispatch created shared proxy fallback state")
		return false
	})
}
