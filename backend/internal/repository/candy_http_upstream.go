package repository

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

var errCandyTransport = errors.New("evaluation transport failed")

type candyCheckedHostKey struct{}

// ValidateCandyHost runs before the durable dispatch reservation. Normal
// gateway validation uses a background DNS timeout. A manual evaluation must
// cancel that lookup with the request, well before attempting RoundTrip.
func (s *httpUpstreamService) ValidateCandyHost(req *http.Request) (*http.Request, error) {
	if req == nil || req.URL == nil || !service.IsCandyUpstreamRequest(req.Context()) || req.Context().Err() != nil {
		return nil, service.ErrCandyNotDispatched
	}
	host := req.URL.Hostname()
	if host == "" {
		return nil, service.ErrCandyNotDispatched
	}
	if !s.shouldValidateResolvedIP() && !service.HTTPUpstreamPublicHostsOnly(req.Context()) {
		return req, nil
	}
	if net.ParseIP(host) != nil {
		if s.validateRequestHost(req) != nil {
			return nil, service.ErrCandyNotDispatched
		}
	} else {
		ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, service.ErrCandyNotDispatched
		}
		for _, ip := range ips {
			if urlvalidator.IsBlockedHost(ip.String()) {
				return nil, service.ErrCandyNotDispatched
			}
		}
	}
	return req.WithContext(context.WithValue(req.Context(), candyCheckedHostKey{}, host)), nil
}

// OpenAI evaluations use standard certificate verification. Custom fingerprint
// dialers are Anthropic-only and can log proxy responses, so an unexpected
// profile must not enter that path or silently change the requested transport.
func (s *httpUpstreamService) candyTransport(req *http.Request, proxyURL string, profile *tlsfingerprint.Profile) (*http.Transport, error) {
	ctx := req.Context()
	if profile != nil || ctx.Err() != nil || req.Method != http.MethodPost || req.Body == nil ||
		req.URL == nil || req.URL.Hostname() == "" || req.URL.User != nil ||
		(req.URL.Scheme != "http" && req.URL.Scheme != "https") || !service.HTTPUpstreamRedirectsDisabled(ctx) {
		return nil, service.ErrCandyNotDispatched
	}
	if (s.shouldValidateResolvedIP() || service.HTTPUpstreamPublicHostsOnly(ctx)) &&
		ctx.Value(candyCheckedHostKey{}) != req.URL.Hostname() {
		// No slow DNS lookups after arming. Missing or stale validation fails closed.
		return nil, service.ErrCandyNotDispatched
	}
	_, proxy, err := normalizeProxyURL(proxyURL)
	if err != nil {
		return nil, service.ErrCandyNotDispatched
	}
	// A fresh HTTP/1 connection avoids both retries on reused connections and
	// HTTP/2 stream retries. Do not consult or update shared fallback state.
	settings := s.applyProfilePoolSettings(defaultPoolSettings(s.cfg), service.HTTPUpstreamProfileOpenAI)
	transport, err := buildUpstreamTransport(settings, proxy, upstreamProtocolModeOpenAIH1)
	if err != nil {
		return nil, service.ErrCandyNotDispatched
	}
	transport.DisableKeepAlives = true
	return transport, nil
}

func (s *httpUpstreamService) doCandyUpstream(req *http.Request, proxyURL string, profile *tlsfingerprint.Profile) (*http.Response, error) {
	transport, err := s.candyTransport(req, proxyURL, profile)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	ctx, cancel := context.WithCancel(req.Context())
	attempt := req.Clone(ctx)
	attempt.GetBody = nil
	for key := range attempt.Header {
		if strings.EqualFold(key, "Idempotency-Key") || strings.EqualFold(key, "X-Idempotency-Key") {
			delete(attempt.Header, key)
		}
	}
	if ctx.Err() != nil {
		cancel()
		_ = attempt.Body.Close()
		transport.CloseIdleConnections()
		return nil, service.ErrCandyNotDispatched
	}
	// RoundTrip never follows redirects. No request compression, access-denied
	// retries, detached usage drains or gateway logging wrappers are involved.
	resp, err := transport.RoundTrip(attempt)
	if err != nil {
		cancel()
		transport.CloseIdleConnections()
		if reqErr := req.Context().Err(); reqErr != nil {
			return nil, reqErr
		}
		var networkErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr) && networkErr.Timeout() {
			return nil, context.DeadlineExceeded
		}
		// Neither proxy authentication details nor an untrusted CONNECT status
		// message may leave this boundary, even as part of a wrapped error.
		return nil, errCandyTransport
	}
	resp.Body = wrapTrackedBody(&cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}, transport.CloseIdleConnections)
	return resp, nil
}
