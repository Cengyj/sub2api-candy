package candy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Only these projections cross the upstream trust boundary. Never retain the
// original error, arbitrary labels, headers, account IDs or upstream messages.
type RateLimit struct {
	Kind    string            `json:"kind"`
	Source  string            `json:"source"`
	Windows []RateLimitWindow `json:"windows,omitempty"`
	ResetAt *time.Time        `json:"reset_at,omitempty"`
	RetryAt *time.Time        `json:"retry_at,omitempty"`
}

type RateLimitWindow struct {
	Minutes int        `json:"minutes"`
	ResetAt *time.Time `json:"reset_at,omitempty"`
}

// LimitError is an input-only projection, also used for embedded errors.
// Raw values distinguish an omitted hint from an invalid or contradictory one.
type LimitError struct {
	Code            string         `json:"code"`
	Type            string         `json:"type"`
	Status          jsontext.Value `json:"status"`
	StatusCode      jsontext.Value `json:"status_code"`
	Success         jsontext.Value `json:"success"`
	OK              jsontext.Value `json:"ok"`
	OutputText      limitPayload   `json:"output_text"`
	Choices         limitPayload   `json:"choices"`
	Delta           limitPayload   `json:"delta"`
	Output          jsontext.Value `json:"output"`
	ResetsAt        jsontext.Value `json:"resets_at"`
	ResetsInSeconds jsontext.Value `json:"resets_in_seconds"`
	Headers         jsontext.Value `json:"headers"`
}

const (
	limitBodyBytes = 32 << 10
	maxLimitRetry  = 5 * time.Minute
	maxLimitUsage  = 7 * 24 * time.Hour
)

func limitResetBound(kind string) time.Duration {
	switch kind {
	case "requests", "tokens", "requests_tokens", "rate", "concurrency":
		return time.Hour
	case "usage", "usage_organization", "model", "window":
		return maxLimitUsage
	}
	return 0
}

func validLimitTime(at *time.Time) bool {
	return at == nil || at.Location() == time.UTC && at.Year() >= 2000 && at.Year() < 2100 && at.Nanosecond() == 0
}

func laterLimit(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		return b
	}
	return a
}

// Valid checks stored observations independently of the current clock.
func (r *RateLimit) Valid() bool {
	if r == nil || (r.Source != "http_429" && r.Source != "json" && r.Source != "sse") ||
		!validLimitTime(r.ResetAt) || !validLimitTime(r.RetryAt) {
		return false
	}
	switch r.Kind {
	case "unknown", "quota", "credit", "spend_key", "spend_project", "spend_organization", "capacity":
		if r.ResetAt != nil {
			return false
		}
	default:
		if limitResetBound(r.Kind) == 0 {
			return false
		}
	}
	if r.Windows == nil {
		return r.Kind != "window"
	}
	if r.Source != "http_429" || (r.Kind != "window" && r.Kind != "model") || len(r.Windows) == 0 || len(r.Windows) > 2 {
		return false
	}
	var latest *time.Time
	complete := true
	for i, w := range r.Windows {
		if (w.Minutes != 300 && w.Minutes != 10080) || i > 0 && r.Windows[i-1].Minutes >= w.Minutes || !validLimitTime(w.ResetAt) {
			return false
		}
		complete = complete && w.ResetAt != nil
		latest = laterLimit(latest, w.ResetAt)
	}
	if !complete {
		return r.ResetAt == nil
	}
	return r.ResetAt != nil && r.ResetAt.Equal(*latest)
}

// WaitUntil never infers a quota reset from a generic 429 or a billing error.
// A retry hint cannot fill a gap in a known set of exhausted windows.
func (r *RateLimit) WaitUntil(now time.Time) *time.Time {
	if !r.Valid() || limitResetBound(r.Kind) == 0 || len(r.Windows) > 0 && r.ResetAt == nil {
		return nil
	}
	if r.RetryAt != nil && r.RetryAt.After(limitCeil(now.Add(maxLimitRetry))) ||
		r.ResetAt != nil && r.ResetAt.After(limitCeil(now.Add(limitResetBound(r.Kind)))) {
		return nil
	}
	for _, w := range r.Windows {
		if w.ResetAt.After(limitCeil(now.Add(time.Duration(w.Minutes) * time.Minute))) {
			return nil
		}
	}
	at := laterLimit(r.ResetAt, r.RetryAt)
	if at == nil || !at.After(now) {
		return nil
	}
	until := *at
	return &until
}

func limitKind(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "insufficient_quota", "quota_exceeded", "billing_hard_limit_reached":
		return "quota"
	case "insufficient_credit", "insufficient_credits", "insufficient_credit_balance", "credit_balance_too_low", "credit_balance_exhausted", "credits_exhausted":
		return "credit"
	case "api_key_spend_limit_reached", "api_key_spend_limit_exceeded", "key_spend_limit_reached":
		return "spend_key"
	case "project_spend_limit_reached", "project_spend_limit_exceeded":
		return "spend_project"
	case "organization_spend_limit_reached", "organization_spend_limit_exceeded", "org_spend_limit_exceeded":
		return "spend_organization"
	case "organization_usage_limit_reached", "organization_usage_limit_exceeded", "org_usage_limit_exceeded":
		return "usage_organization"
	case "usage_limit_reached", "usage_limit_exceeded":
		return "usage"
	case "requests", "requests_per_minute", "request_rate_limit_exceeded":
		return "requests"
	case "tokens", "tokens_per_minute", "token_rate_limit_exceeded":
		return "tokens"
	case "rate_limit_exceeded", "rate_limit_error", "rate_limit", "too_many_requests":
		return "rate"
	case "concurrency_limit_exceeded", "concurrent_requests_limit_exceeded", "concurrency_limit_reached":
		return "concurrency"
	case "model_rate_limit_exceeded", "model_usage_limit_reached", "model_limit_reached", "model_rate_limit_reached", "model_usage_limit_exceeded":
		return "model"
	case "server_is_overloaded", "slow_down", "server_overloaded":
		return "capacity"
	}
	return ""
}

// A generic rate-limit code often accompanies a more specific type. Never
// choose a wait duration between two conflicting, equally specific reasons.
func (e LimitError) kind(outer string) string {
	kind, dimension := "", ""
	unknownCode := false
	for i, raw := range []string{outer, e.Code, e.Type} {
		k := limitKind(raw)
		// A naked dimension never establishes a refusal. Keep the original
		// spelling distinct from explicit errors such as token_rate_limit_exceeded.
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "tokens", "requests", "tokens_per_minute", "requests_per_minute":
			if dimension != "" && dimension != k {
				dimension = "unknown"
			} else {
				dimension = k
			}
			continue
		}
		if i < 2 && raw != "" && k == "" {
			unknownCode = true
		}
		switch {
		case k == "", k == kind, k == "rate" && kind != "":
			continue
		case kind == "", kind == "rate":
			kind = k
		case kind == "quota" && (k == "credit" || strings.HasPrefix(k, "spend_")):
			kind = k
		case k == "quota" && (kind == "credit" || strings.HasPrefix(kind, "spend_")):
			continue
		case kind == "usage" && (k == "usage_organization" || k == "model"):
			kind = k
		case k == "usage" && (kind == "usage_organization" || kind == "model"):
			continue
		default:
			return "unknown"
		}
	}
	if unknownCode && kind != "" {
		return "unknown"
	}
	if dimension != "" && kind != "" {
		if kind != "rate" && kind != dimension {
			return "unknown"
		}
		return dimension
	}
	return kind
}

// A successful, cancelled or otherwise contradictory envelope cannot
// authorize a wait even if it contains a valid error code and a future reset.
func (e LimitError) consistentFailure() bool {
	// A failed response can contain an empty output array. An actual
	// answer alongside the error makes the diagnosis unsafe to use.
	if len(e.Output) != 0 && e.Output.Kind() != 'n' &&
		(e.Output.Kind() != '[' || len(e.Output) < 2 || len(bytes.TrimSpace(e.Output[1:len(e.Output)-1])) != 0) {
		return false
	}
	if bool(e.OutputText) || bool(e.Choices) || bool(e.Delta) ||
		len(e.OK) != 0 && string(e.OK) != "false" ||
		len(e.Success) != 0 && string(e.Success) != "false" ||
		len(e.StatusCode) != 0 && limitRaw(e.StatusCode) != "429" {
		return false
	}
	if len(e.Status) != 0 {
		switch limitRaw(e.Status) {
		case "failed", "error", "429":
		default:
			return false
		}
	}
	switch e.Type {
	case "", "error", "response", "response.error", "response.failed":
		return true
	}
	return limitKind(e.Type) != ""
}

// Only the error object may provide timing hints. Check the enclosing
// document separately so neither it nor its headers can override the error.
func validLimitEnvelope(outer LimitError, detail *LimitError) bool {
	if !outer.consistentFailure() {
		return false
	}
	if detail == nil {
		return outer.kind("") != "unknown"
	}
	if !detail.consistentFailure() || len(outer.ResetsAt) != 0 || len(outer.ResetsInSeconds) != 0 || len(outer.Headers) != 0 {
		return false
	}
	kind := detail.kind(outer.Code)
	if kind == "unknown" {
		return false
	}
	switch typ := limitKind(outer.Type); typ {
	case "", kind:
		return true
	case "rate":
		return kind == "requests" || kind == "tokens" || kind == "concurrency"
	}
	return false
}

type limitEnvelope struct {
	LimitError
	Error    *LimitError `json:"error"`
	Response *struct {
		LimitError
		Error *LimitError `json:"error"`
	} `json:"response"`
}

// A legitimate provider failure may use its own error type. Only apply
// the stricter limit envelope rules when a structured field names a limit.
func (envelope *limitEnvelope) mentionsLimit() bool {
	known := func(e *LimitError) bool {
		return e != nil && (limitKind(e.Code) != "" || limitKind(e.Type) != "")
	}
	nested := envelope.Response
	return known(&envelope.LimitError) || known(envelope.Error) ||
		nested != nil && (known(&nested.LimitError) || known(nested.Error))
}

// detail selects exactly one error after validating every surrounding layer.
func (envelope *limitEnvelope) detail() (*LimitError, bool) {
	e := envelope.Error
	if nested := envelope.Response; nested != nil {
		if e != nil || nested.Error == nil || nested.Code != "" || !validLimitEnvelope(nested.LimitError, nested.Error) {
			return nil, false
		}
		e = nested.Error
	}
	if !validLimitEnvelope(envelope.LimitError, e) {
		return nil, false
	}
	if e == nil {
		e = &envelope.LimitError
	}
	return e, true
}

// ClassifyLimitEvent only sees the failing JSON object or SSE event. Headers
// on an outer HTTP 200 describe the connection, not this error.
func ClassifyLimitEvent(e *LimitError, code, source string, now time.Time) *RateLimit {
	if source != "json" && source != "sse" {
		return nil
	}
	if e == nil {
		e = &LimitError{}
	}
	kind := e.kind(code)
	if kind == "" || !e.consistentFailure() {
		return nil
	}
	r := &RateLimit{Kind: kind, Source: source}
	if kind != "unknown" {
		r.applyHints(*e, nil, now.UTC())
	}
	return r
}

// ClassifyHTTP429 consumes at most 32 KiB. At the exact limit EOF is
// unproven, so do not interpret a potentially truncated JSON prefix.
func ClassifyHTTP429(h http.Header, body io.Reader, oauth bool, model string, now time.Time) *RateLimit {
	r := &RateLimit{Kind: "unknown", Source: "http_429"}
	now = now.UTC()
	var envelope limitEnvelope
	unknown := func() *RateLimit {
		r.Kind = "unknown"
		r.applyHints(LimitError{}, h, now)
		return r
	}
	if body != nil {
		data, err := io.ReadAll(io.LimitReader(body, limitBodyBytes))
		if err != nil || len(data) == limitBodyBytes {
			return unknown()
		}
		data = bytes.TrimSpace(data)
		if len(data) > 0 && (data[0] != '{' || json.Unmarshal(data, &envelope) != nil) {
			return unknown()
		}
	}
	e, ok := envelope.detail()
	if !ok {
		return unknown()
	}
	r.Kind = e.kind(envelope.Code)
	if r.Kind == "" && (envelope.Code != "" || e.Code != "" || limitKind(e.Type) != "") {
		return unknown()
	}
	switch r.Kind {
	case "", "usage", "rate", "model", "requests", "tokens":
		if oauth && r.Kind != "requests" && r.Kind != "tokens" {
			ok := r.codexWindows(h, now)
			if model == "gpt-5.3-codex-spark" && r.Kind != "" && r.Kind != "unknown" {
				r.Kind = "model"
			}
			if !ok {
				return r
			}
		} else if !oauth && r.Kind != "model" && r.Kind != "usage" {
			if !r.apiDimensions(h, now) {
				return r
			}
		}
	}
	if r.Kind == "" {
		r.Kind = "unknown"
	}
	r.applyHints(*e, h, now)
	return r
}

// Header.Get silently chooses the first value. Proxy-added duplicates are
// ambiguous even when the names differ only by case.
func limitHeader(h http.Header, name string) string {
	var value string
	for key, entries := range h {
		if strings.EqualFold(key, name) {
			if value != "" || len(entries) != 1 || strings.TrimSpace(entries[0]) == "" {
				return "!"
			}
			value = strings.TrimSpace(entries[0])
		}
	}
	return value
}

func limitSeconds(raw string, bound time.Duration, now time.Time) *time.Time {
	sec, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || sec == 0 || sec > uint64(bound/time.Second) {
		return nil
	}
	return limitAfter(time.Duration(sec)*time.Second, bound, now)
}

func limitCeil(t time.Time) time.Time {
	if t.Nanosecond() != 0 {
		t = t.Truncate(time.Second).Add(time.Second)
	}
	return t.UTC()
}

func limitAfter(d, bound time.Duration, now time.Time) *time.Time {
	if d <= 0 || d > bound {
		return nil
	}
	at := limitCeil(now.Add(d))
	if !validLimitTime(&at) {
		return nil
	}
	return &at
}

func (r *RateLimit) codexWindows(h http.Header, now time.Time) bool {
	var windows [2]RateLimitWindow
	var seenMinutes string
	for _, prefix := range []string{"x-codex-primary-", "x-codex-secondary-"} {
		raw := limitHeader(h, prefix+"used-percent")
		if raw == "" {
			continue
		}
		// Compare decimal components without rounding a value such as
		// 99.9999999999999999 to a falsely exhausted window.
		whole, fraction, decimal := strings.Cut(raw, ".")
		used, err := strconv.ParseUint(whole, 10, 8)
		mins := limitHeader(h, prefix+"window-minutes")
		if err != nil || used > 100 || decimal && (fraction == "" || strings.Trim(fraction, "0123456789") != "") ||
			used == 100 && strings.Trim(fraction, "0") != "" || mins != "" && mins == seenMinutes {
			r.Kind = "unknown"
			return false
		}
		seenMinutes = mins
		if used < 100 {
			continue
		}
		var slot *RateLimitWindow
		switch mins {
		case "300":
			slot = &windows[0]
			slot.Minutes = 300
		case "10080":
			slot = &windows[1]
			slot.Minutes = 10080
		default:
			// An exhausted but unidentified window is not a 5h/7d reset.
			if r.Kind != "model" {
				r.Kind = "usage"
			}
			return false
		}
		slot.ResetAt = limitSeconds(limitHeader(h, prefix+"reset-after-seconds"), time.Duration(slot.Minutes)*time.Minute, now)
	}
	complete := true
	for _, w := range windows {
		if w.Minutes != 0 {
			r.Windows = append(r.Windows, w)
			r.ResetAt = laterLimit(r.ResetAt, w.ResetAt)
			complete = complete && w.ResetAt != nil
		}
	}
	if len(r.Windows) > 0 && r.Kind != "model" {
		r.Kind = "window"
	}
	if !complete {
		r.ResetAt = nil
	}
	return complete
}

func (r *RateLimit) apiDimensions(h http.Header, now time.Time) bool {
	var exhausted string
	var reset *time.Time
	complete := true
	for _, dimension := range []string{"requests", "tokens"} {
		remaining := limitHeader(h, "x-ratelimit-remaining-"+dimension)
		if remaining == "" {
			continue
		}
		n, err := strconv.ParseUint(remaining, 10, 64)
		if err != nil {
			r.Kind = "unknown"
			return false
		}
		if n != 0 {
			continue
		}
		if exhausted == "" {
			exhausted = dimension
		} else {
			exhausted = "requests_tokens"
		}
		raw := limitHeader(h, "x-ratelimit-reset-"+dimension)
		if raw == "" {
			complete = false
			continue
		}
		d, err := time.ParseDuration(raw)
		at := limitAfter(d, time.Hour, now)
		if err != nil || at == nil {
			r.Kind = exhausted
			return false
		}
		reset = laterLimit(reset, at)
	}
	if exhausted == "" {
		return true
	}
	if (r.Kind == "requests" || r.Kind == "tokens") && r.Kind != exhausted && exhausted != "requests_tokens" {
		r.Kind = "unknown"
		return false
	}
	r.Kind = exhausted
	if !complete && exhausted == "requests_tokens" {
		return false
	}
	r.ResetAt = reset
	return true
}

func limitRaw(v jsontext.Value) string {
	if v.Kind() != '"' {
		return string(v)
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "!"
	}
	return strings.TrimSpace(s)
}

// Absolute and relative fields describe the same reset. Allow one second
// of rounding, but reject contradictory dates rather than choosing a clock.
func matchingLimitTime(a, b *time.Time) bool {
	return a == nil || b == nil || a.Sub(*b).Abs() <= time.Second
}

func (e LimitError) reset(bound time.Duration, now time.Time) (*time.Time, bool) {
	var absolute, relative *time.Time
	if len(e.ResetsAt) > 0 {
		unix, err := strconv.ParseUint(limitRaw(e.ResetsAt), 10, 32)
		if err != nil {
			return nil, false
		}
		absolute = limitAfter(time.Unix(int64(unix), 0).Sub(now), bound, now)
		if absolute == nil {
			return nil, false
		}
	}
	if len(e.ResetsInSeconds) > 0 {
		relative = limitSeconds(limitRaw(e.ResetsInSeconds), bound, now)
		if relative == nil {
			return nil, false
		}
	}
	return laterLimit(absolute, relative), matchingLimitTime(absolute, relative)
}

func limitRetry(raw, unit string, now time.Time) *time.Time {
	if unit == "s" {
		if date, err := http.ParseTime(raw); err == nil {
			return limitAfter(date.Sub(now), maxLimitRetry, now)
		}
	}
	if len(raw) == 0 || strings.Trim(raw, "0123456789.") != "" {
		return nil
	}
	d, err := time.ParseDuration(raw + unit)
	if err != nil {
		return nil
	}
	return limitAfter(d, maxLimitRetry, now)
}

func (r *RateLimit) applyHints(e LimitError, h http.Header, now time.Time) {
	var nested http.Header
	if len(e.Headers) > 0 {
		var fields map[string]jsontext.Value
		if len(e.Headers) > limitBodyBytes || json.Unmarshal(e.Headers, &fields) != nil {
			r.discardTimes()
			return
		}
		nested = make(http.Header)
		for key, value := range fields {
			if strings.EqualFold(key, "Retry-After") || strings.EqualFold(key, "Retry-After-Ms") {
				nested.Add(key, limitRaw(value))
			}
		}
	}
	for _, hint := range []struct{ raw, unit string }{
		{limitHeader(h, "Retry-After"), "s"}, {limitHeader(h, "Retry-After-Ms"), "ms"},
		{limitHeader(nested, "Retry-After"), "s"}, {limitHeader(nested, "Retry-After-Ms"), "ms"},
	} {
		if hint.raw == "" {
			continue
		}
		at := limitRetry(hint.raw, hint.unit, now)
		if at == nil || !matchingLimitTime(r.RetryAt, at) {
			r.discardTimes()
			return
		}
		r.RetryAt = laterLimit(r.RetryAt, at)
	}
	if bound := limitResetBound(r.Kind); bound > 0 {
		reset, ok := e.reset(bound, now)
		if !ok || !matchingLimitTime(r.ResetAt, reset) {
			r.discardTimes()
			return
		}
		if r.Windows == nil {
			r.ResetAt = laterLimit(r.ResetAt, reset)
		}
	}
}

func (r *RateLimit) discardTimes() {
	r.ResetAt, r.RetryAt = nil, nil
	for i := range r.Windows {
		r.Windows[i].ResetAt = nil
	}
}
