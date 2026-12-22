package candy

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	maxStreamBytes = 2 << 20
	maxFrameBytes  = 256 << 10
	maxOutputBytes = 32 << 10
)

// Observation only holds visible assistant text and checked response metadata.
// Missing observations stay unknown, including the difference between zero
// reported tokens and no token count.
type Observation struct {
	Output, Model, Effort, ErrorCode           string
	InputTokens, OutputTokens, ReasoningTokens *int64
	RateLimit                                  *RateLimit
}

// A compatible stream can omit a terminal snapshot. Explicit null, however,
// is not evidence for falling back to earlier text. Decode in the same strict
// v2 decoder so duplicate names and malformed UTF-8 are rejected throughout.
type responseField[T any] struct {
	value   T
	present bool
}

func (f *responseField[T]) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() == 'n' {
		return errors.New("unexpected null in response")
	}
	f.present = true
	return json.UnmarshalDecode(d, &f.value)
}

// A second answer format contradicts an error-only document. Check for
// its presence without keeping a copy of untrusted assistant content.
type limitPayload bool

func (p *limitPayload) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	*p = d.PeekKind() != 'n'
	return d.SkipValue()
}

// Absent IDs and role/type hints are allowed on compatible events, but
// explicit empty or null values must not silently acquire a default identity.
type responseName string

func (n *responseName) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if err := json.UnmarshalDecode(d, (*string)(n)); err != nil {
		return err
	}
	if *n == "" {
		return errors.New("invalid response identity")
	}
	return nil
}

// Decode null as a present but empty echo. This lets observe invalidate
// earlier evidence and retain independent usage from the same frame.
type responseEcho responseField[string]

func (f *responseEcho) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	f.present = true
	return json.UnmarshalDecode(d, &f.value)
}

// Usage is exported as JSON numbers; counts that browsers cannot represent
// exactly are unknown. Answer integers use a separate decimal-string contract.
type tokenCount int64

func (n *tokenCount) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	token, err := d.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != '0' {
		return errors.New("invalid token count")
	}
	v, err := token.Int()
	if errors.Is(err, strconv.ErrRange) || v > 1<<53-1 {
		*n = -1
		return nil
	}
	*n = tokenCount(v)
	return err
}

type responseUsage struct {
	InputTokens  *tokenCount `json:"input_tokens"`
	OutputTokens *tokenCount `json:"output_tokens"`
	Details      struct {
		ReasoningTokens *tokenCount `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// Only project fields needed by the evaluation. Never copy error descriptions,
// tool arguments, reasoning text, response IDs or arbitrary headers into results.
type responseFields struct {
	Type            responseName          `json:"type"`
	Role            responseName          `json:"role"`
	ID              responseName          `json:"id"`
	ResponseID      responseName          `json:"response_id"`
	Status          responseField[string] `json:"status"`
	Error           *struct{}             `json:"error"`
	Code            string                `json:"code"`
	Incomplete      *struct{}             `json:"incomplete_details"`
	Model           responseEcho          `json:"model"`
	ReasoningEffort responseEcho          `json:"reasoning_effort"`
	Effort          responseEcho          `json:"effort"`
	Reasoning       struct {
		Effort responseEcho `json:"effort"`
	} `json:"reasoning"`
	Usage  responseUsage              `json:"usage"`
	Output responseList[responseItem] `json:"output"`
}

// The Responses document has a top-level "text" configuration object.
// Only a string on response.output_text.done is a visible segment.
type eventText struct{ value *string }

func (t *eventText) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() == '{' {
		return d.SkipValue()
	}
	return json.UnmarshalDecode(d, &t.value)
}

type responseEvent struct {
	responseFields
	Sequence     responseField[uint64]         `json:"sequence_number"`
	Response     responseField[responseFields] `json:"response"`
	Item         *responseItem                 `json:"item"`
	ItemID       responseName                  `json:"item_id"`
	OutputIndex  responseField[uint32]         `json:"output_index"`
	ContentIndex responseField[uint32]         `json:"content_index"`
	Part         *responsePart                 `json:"part"`
	Delta        responseField[string]         `json:"delta"`
	Text         eventText                     `json:"text"`
}

type responseReader struct {
	result                    Observation
	model, effort, responseID string
	output                    responseOutput
	completed                 bool
	sequence                  responseField[uint64]
	created                   bool
}

// ReadResponse accepts one Responses JSON document or one SSE turn. The caller
// owns the HTTP body and its deadline. Expose text only after a clean end of
// input, including the frames after the first apparent completion.
func ReadResponse(body io.Reader, contentType, requestedModel, requestedEffort string) Observation {
	if body == nil {
		return Observation{ErrorCode: "empty_response"}
	}
	r := responseReader{model: requestedModel, effort: requestedEffort}
	// Conflicting charset parameters must not turn an explicit JSON media
	// type into an unknown one. Only the base type determines framing.
	base, _, _ := strings.Cut(contentType, ";")
	mediaType, _, _ := mime.ParseMediaType(base)
	switch mediaType {
	case "text/event-stream":
		r.result.ErrorCode = r.readStream(body, false)
	case "", "text/plain", "application/octet-stream":
		// Codex may omit Content-Type even for a complete Responses stream.
		// Select a decoder once, before consuming any part of the response.
		r.result.ErrorCode = r.readStream(body, true)
	default:
		r.result.ErrorCode = r.readJSON(body)
	}
	if r.result.ErrorCode == "" {
		text, code := r.output.text()
		if code != "" {
			r.result.ErrorCode = code
		} else if strings.TrimSpace(text) == "" {
			r.result.ErrorCode = "empty_response"
		} else {
			r.result.Output = text // Grade must see the exact, untrimmed bytes.
		}
	}
	return r.result
}

// Reject JSON-escaped NUL even in an unknown field. A literal backslash
// followed by "u0000" is ordinary text and must be left unchanged.
func decodeResponse(data []byte, event *responseEvent) bool {
	for rest := data; ; {
		i := bytes.Index(rest, []byte(`\u0000`))
		if i == -1 {
			break
		}
		j := i
		for j > 0 && rest[j-1] == '\\' {
			j--
		}
		if (i-j)%2 == 0 {
			return false
		}
		rest = rest[i+6:]
	}
	return bytes.HasPrefix(bytes.TrimLeft(data, " \t\r\n"), []byte("{")) && json.Unmarshal(data, event) == nil
}

func (r *responseReader) readJSON(body io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(body, maxFrameBytes+1))
	if err != nil {
		return readErrorCode(err)
	}
	if len(data) > maxFrameBytes {
		return "truncated"
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "empty_response"
	}
	var response responseEvent
	if !decodeResponse(data, &response) {
		return "invalid_response"
	}
	if code := r.observe(&response); code != "" {
		return code
	}
	if code := r.failure(&response, "json", data); code != "" {
		return code
	}
	if response.Response.present || response.Status.value != "completed" || (response.Role != "" && response.Role != "assistant") {
		return "invalid_response"
	}
	switch response.Type {
	case "", "response", "response.completed", "response.done":
	default:
		return "invalid_response"
	}
	return r.output.snapshot(response.Output)
}

func readErrorCode(err error) string {
	var networkErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkErr) && networkErr.Timeout():
		return "timeout"
	default:
		return "transport_error"
	}
}

// Consult only a structured failure in the current document or event. A
// successful HTTP response's rate headers describe the request budget, not
// the cause of a later SSE error. Never use assistant text or error prose.
func (r *responseReader) failure(e *responseEvent, source string, data []byte) string {
	outer, inner := &e.responseFields, &e.Response.value
	failed := outer.Status.value == "failed" || inner.Status.value == "failed"
	switch e.Type {
	case "response.cancelled", "response.canceled", "response.cancel", "cancelled", "canceled":
		return "upstream_error"
	case "response.incomplete":
		return "truncated"
	case "error", "response.error", "response.failed":
		// Explicit error event. Some providers put the code on this envelope.
	default:
		if outer.Error == nil && inner.Error == nil && !failed && !e.bareErrorCode() {
			// A known error code contradicts any apparent success, even
			// when the provider omitted the nested error object.
			if hasLimitCode(outer.Code) || hasLimitCode(inner.Code) {
				return "invalid_response"
			}
			return ""
		}
		if e.Type != "" && e.Type != "response" {
			// A delta, completion or other non-error event cannot set a wait.
			if failed {
				return "upstream_error"
			}
			return "invalid_response"
		}
	}
	if r.completed || (outer.Status.present && outer.Status.value != "failed") ||
		(inner.Status.present && inner.Status.value != "failed") ||
		outer.Role != "" || inner.Role != "" || len(outer.Output) != 0 || len(inner.Output) != 0 ||
		e.Item != nil || e.Part != nil || e.Delta.present || e.Text.value != nil ||
		e.ItemID != "" || e.OutputIndex.present || e.ContentIndex.present {
		return "invalid_response"
	}
	if outer.Error == nil && inner.Error == nil && outer.Code == "" && inner.Code == "" {
		return "upstream_error"
	}
	// Decode the optional diagnostics only on failures. This keeps the
	// success path small and applies the same conflict checks as HTTP 429.
	var envelope limitEnvelope
	if json.Unmarshal(data, &envelope) != nil {
		return "invalid_response"
	}
	detail, ok := envelope.detail()
	if !ok {
		if !envelope.mentionsLimit() {
			return "upstream_error"
		}
		return "invalid_response"
	}
	if limit := ClassifyLimitEvent(detail, envelope.Code, source, time.Now()); limit != nil {
		r.result.RateLimit = limit
		return "rate_limited"
	}
	return "upstream_error"
}

func (e *responseEvent) bareErrorCode() bool {
	return e.Type == "" && e.Code != "" && (!e.Status.present || e.Status.value == "failed") && !e.Response.present
}

func hasLimitCode(code string) bool {
	return code != "" && (LimitError{Code: code}).kind("") != ""
}

// Usage may advance during a stream, but simultaneous or duplicate final
// observations must agree. Keep valid counters even on a model mismatch.
func mergeTokenCount(current **int64, completed bool, outer, inner *tokenCount) bool {
	if outer == nil && inner == nil {
		return true
	}
	var count *int64
	for _, n := range []*tokenCount{outer, inner} {
		if n == nil || *n < 0 {
			continue
		}
		value := (*int64)(n)
		if (count != nil && *count != *value) || (completed && *current != nil && **current != *value) {
			*current = nil
			return false
		}
		count = value
	}
	*current = count
	return true
}

// MatchesObservedModel validates a stored model echo using the same rules as
// a single response event, including the handling of dated snapshots.
func MatchesObservedModel(upstream, observed string) bool {
	reader := responseReader{model: upstream}
	return reader.observeModel(observed)
}

// OpenAI can report the requested base name and its dated snapshot during one
// turn. Never accept a different alias, arbitrary suffix or a second date.
func (r *responseReader) observeModel(model string) bool {
	if r.model == "" || model == "" || len(model) > 128 {
		return false
	}
	if model != r.model {
		// A dated outbound ID is already pinned to one exact snapshot.
		if sep := len(r.model) - len(time.DateOnly) - 1; sep > 0 && r.model[sep] == '-' {
			if _, err := time.Parse(time.DateOnly, r.model[sep+1:]); err == nil {
				return false
			}
		}
		date, ok := strings.CutPrefix(model, r.model+"-")
		if t, err := time.Parse(time.DateOnly, date); !ok || err != nil || t.Year() == 0 ||
			(r.result.Model != "" && r.result.Model != r.model && r.result.Model != model) {
			return false
		}
	}
	if r.result.Model == "" || model != r.model {
		r.result.Model = model
	}
	return true
}

func (r *responseReader) observe(e *responseEvent) string {
	outer, inner := &e.responseFields, &e.Response.value
	if inner.Type != "" && inner.Type != "response" && inner.Type != outer.Type {
		return "invalid_response"
	}
	for _, name := range []responseName{outer.ID, outer.ResponseID, inner.ID, inner.ResponseID} {
		id := string(name)
		if id != "" {
			if len(id) > 256 || (r.responseID != "" && r.responseID != id) {
				return "invalid_response"
			}
			r.responseID = id
		}
	}

	a, b := outer.Usage, inner.Usage
	inputOK := mergeTokenCount(&r.result.InputTokens, r.completed, a.InputTokens, b.InputTokens)
	outputOK := mergeTokenCount(&r.result.OutputTokens, r.completed, a.OutputTokens, b.OutputTokens)
	reasoningOK := mergeTokenCount(&r.result.ReasoningTokens, r.completed, a.Details.ReasoningTokens, b.Details.ReasoningTokens)
	var modelMismatch, effortMismatch bool
	for _, v := range []*responseFields{outer, inner} {
		if v.Model.present && !r.observeModel(v.Model.value) {
			modelMismatch = true
		}
		for _, field := range []responseEcho{v.Reasoning.Effort, v.ReasoningEffort, v.Effort} {
			effort := field.value
			if !field.present {
				continue
			}
			if effort == "" || len(effort) > 16 || effort != r.effort {
				effortMismatch = true
			} else {
				r.result.Effort = effort
			}
		}
	}
	if modelMismatch {
		r.result.Model = ""
	}
	if effortMismatch {
		r.result.Effort = ""
	}
	switch {
	case modelMismatch:
		return "model_mismatch"
	case effortMismatch:
		return "effort_mismatch"
	case !inputOK || !outputOK || !reasoningOK:
		return "invalid_response"
	}
	for _, v := range []*responseFields{outer, inner} {
		switch v.Status.value {
		case "cancelled", "canceled":
			return "upstream_error"
		case "incomplete":
			return "truncated"
		case "completed", "in_progress", "queued", "failed":
		default:
			if v.Status.present {
				return "invalid_response"
			}
		}
		if v.Incomplete != nil {
			return "truncated"
		}
	}
	return ""
}
