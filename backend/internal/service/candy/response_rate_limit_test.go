//go:build unit

package candy

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestReadResponseStructuredRateLimits(t *testing.T) {
	const usage = `{"code":"usage_limit_reached","resets_in_seconds":60,"message":"private-message","headers":{"retry-after":"10","authorization":"private-token"}}`
	for _, tc := range []struct {
		name, body, contentType, source, kind string
		reset, retry                          bool
	}{
		{"error", `{"error":` + usage + `}`, "application/json", "json", "usage", true, true},
		{"error type", `{"error":{"type":"insufficient_quota","message":"private-message"}}`, "", "json", "quota", false, false},
		{"failed", `{"status":"failed","error":{"type":"tokens","code":"rate_limit_exceeded"}}`, "", "json", "tokens", false, false},
		{"nested", `{"response":{"status":"failed","error":` + usage + `}}`, "application/json", "json", "usage", true, true},
		{"bare code", `{"code":"usage_limit_reached","resets_in_seconds":60}`, "", "json", "usage", true, false},
		{"named error", "event: error\n" + sseFrame(`{"code":"rate_limit_exceeded"}`), "text/event-stream", "sse", "rate", false, false},
		{"data only", sseFrame(`{"error":` + usage + `}`), "", "sse", "usage", true, true},
		{"data only code", sseFrame(`{"code":"usage_limit_reached","resets_in_seconds":60}`), "", "sse", "usage", true, false},
		{"response.error", sseFrame(`{"type":"response.error","error":` + usage + `}`), "text/event-stream", "sse", "usage", true, true},
		{"failure after output", testDelta + sseFrame(`{"type":"response.failed","response":{"status":"failed","error":`+usage+`}}`), "", "sse", "usage", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readTestResponse(tc.body, tc.contentType)
			r := got.RateLimit
			if got.ErrorCode != "rate_limited" || got.Output != "" || !r.Valid() ||
				r.Kind != tc.kind || r.Source != tc.source || (r.ResetAt != nil) != tc.reset || (r.RetryAt != nil) != tc.retry {
				t.Fatalf("unexpected observation %+v, limit %+v", got, r)
			}
			raw, err := json.Marshal(got)
			if err != nil || strings.Contains(string(raw), "private-") {
				t.Fatal("unsafe diagnostic")
			}
		})
	}
}

func TestReadResponseLimitsPreserveUsageAndIgnoreAssistantProse(t *testing.T) {
	const failure = `{"type":"response.failed","response":{"model":"gpt-5.4","reasoning":{"effort":"medium"},"usage":{"input_tokens":120,"output_tokens":7},"error":{"code":"rate_limit_exceeded"}}}`
	got := readTestResponse(testDelta+sseFrame(failure), "text/event-stream")
	if got.ErrorCode != "rate_limited" || !got.RateLimit.Valid() || got.Output != "" || got.Model != "gpt-5.4" || got.Effort != "medium" ||
		got.InputTokens == nil || *got.InputTokens != 120 || got.OutputTokens == nil || *got.OutputTokens != 7 {
		t.Fatalf("lost checked metadata: %+v", got)
	}
	const text = "rate_limit_exceeded is an error"
	got = readTestResponse(strings.Replace(completedResponse, answerLine, text, 1), "application/json")
	if got.ErrorCode != "" || got.Output != text || got.RateLimit != nil {
		t.Fatalf("assistant text must not supply a diagnostic: %+v", got)
	}
}

func TestReadResponseNonLimitFailuresKeepUpstreamError(t *testing.T) {
	for _, body := range []string{
		`{"error":{"type":"invalid_request_error","code":"invalid_value","message":"usage_limit_reached"}}`,
		sseFrame(`{"type":"error","error":{"type":"authentication_error","code":"invalid_api_key"}}`),
		sseFrame(`{"type":"response.failed","response":{"status":"failed","error":{"type":"server_error","code":"internal_error"}}}`),
	} {
		got := readTestResponse(body, "")
		if got.ErrorCode != "upstream_error" || got.RateLimit != nil || got.Output != "" {
			t.Fatalf("unexpected non-limit error: %+v", got)
		}
	}
}

func TestReadResponseRejectsUntrustedLimitHints(t *testing.T) {
	const limit = `"error":{"code":"usage_limit_reached","resets_in_seconds":60}`
	const event = `{"type":"error",` + limit + `}`
	for _, tc := range []struct{ name, body, code string }{
		{"message only", `{"error":{"message":"rate_limit_exceeded"}}`, "upstream_error"},
		{"duplicate code", `{"error":{"code":"other","code":"usage_limit_reached"}}`, "invalid_response"},
		{"two errors", `{` + limit + `,"response":{` + limit + `}}`, "invalid_response"},
		{"conflicting type", `{"response":{"type":"response.completed",` + limit + `}}`, "invalid_response"},
		{"conflicting success", `{` + limit + `,` + completedResponse[1:], "invalid_response"},
		{"in progress", sseFrame(`{"type":"response.failed","response":{"status":"in_progress",` + limit + `}}`), "invalid_response"},
		{"cancelled", `{"status":"cancelled",` + limit + `}`, "upstream_error"},
		{"incomplete", `{"type":"response.incomplete",` + limit + `}`, "truncated"},
		{"model mismatch", `{"model":"other",` + limit + `}`, "model_mismatch"},
		{"effort mismatch", sseFrame(`{"type":"error","reasoning_effort":"low",` + limit + `}`), "effort_mismatch"},
		{"wrong name", "event: response.failed\n" + sseFrame(event), "invalid_response"},
		{"late error", testDelta + testDone + sseFrame(event), "invalid_response"},
		{"truncated frame", strings.TrimSuffix(sseFrame(event), "\n"), "incomplete_stream"},
		{"completed with error", sseFrame(`{"type":"response.completed",` + limit + `}`), "invalid_response"},
		{"conflicting status", sseFrame(`{"type":"response.completed","response":{"status":"failed",` + limit + `}}`), "upstream_error"},
		{"cross response", sseFrame(`{"type":"response.created","response":{"id":"a"}}`) + sseFrame(`{"type":"error","response_id":"b",`+limit+`}`), "invalid_response"},
		{"sequence gap", sseFrame(`{"type":"response.created","sequence_number":1}`) + sseFrame(`{"type":"error","sequence_number":3,`+limit+`}`), "incomplete_stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readTestResponse(tc.body, "")
			if got.ErrorCode != tc.code || got.Output != "" || got.RateLimit != nil {
				t.Fatalf("want %s without a limit, got %+v", tc.code, got)
			}
		})
	}
}

func TestReadResponseLimitCannotCoexistWithSuccessOrOutput(t *testing.T) {
	const hint = `"error":{"code":"usage_limit_reached","resets_in_seconds":604800}`
	const code = `"code":"rate_limit_exceeded"`
	for name, body := range map[string]string{
		"completed json with code": `{` + code + `,` + completedResponse[1:],
		"completed sse with code":  testDelta + sseFrame(`{"type":"response.completed",`+code+`}`),
		"completed inner code":     testDelta + sseFrame(`{"type":"response.completed","response":{"status":"completed",`+code+`}}`),
		"delta with error":         sseFrame(`{"type":"response.output_text.delta","delta":"FINAL_ANSWER: 21",`+hint+`}`) + testDone,
		"delta with code":          sseFrame(`{"type":"response.output_text.delta","delta":"FINAL_ANSWER: 21",`+code+`}`) + testDone,
		"created with error":       sseFrame(`{"type":"response.created",` + hint + `}`),
		"named delta with error":   "event: response.output_text.delta\n" + sseFrame(`{`+hint+`}`),
		"unrelated event":          sseFrame(`{"type":"telemetry",` + hint + `}`),
		"error plus delta":         sseFrame(`{"type":"error","delta":"FINAL_ANSWER: 21",` + hint + `}`),
		"error plus output":        `{"output":[` + assistantItem + `],` + hint + `}`,
		"error plus output text":   `{"output_text":"FINAL_ANSWER: 21",` + hint + `}`,
		"error plus choices":       `{"choices":[{"text":"FINAL_ANSWER: 21"}],` + hint + `}`,
		"nested output":            `{"response":{"output":[` + assistantItem + `],` + hint + `}}`,
		"outer success":            `{"success":true,` + hint + `}`,
		"outer status code":        `{"status_code":200,` + hint + `}`,
		"outer type":               `{"type":"insufficient_quota",` + hint + `}`,
		"outer timing":             `{"resets_in_seconds":60,` + hint + `}`,
		"outer headers":            `{"headers":{"retry-after":"1"},` + hint + `}`,
		"nested timing":            `{"response":{"resets_at":1,` + hint + `}}`,
		"nested status":            `{"error":{"status":"completed","code":"usage_limit_reached","resets_in_seconds":604800}}`,
		"nested code":              `{"response":{"code":"insufficient_quota",` + hint + `}}`,
		"nested status code":       sseFrame(`{"type":"response.failed","response":{"status_code":200,` + hint + `}}`),
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(body, "")
			if got.ErrorCode != "invalid_response" || got.Output != "" || got.RateLimit != nil {
				t.Fatalf("contradictory document: %+v", got)
			}
		})
	}
	// Incidental metadata such as a bare dimension is not an error code.
	for _, code := range []string{"tokens", "requests", "ok"} {
		got := readTestResponse(`{"code":"`+code+`",`+completedResponse[1:], "application/json")
		if got != (Observation{Output: answerLine}) {
			t.Fatalf("lost valid answer for metadata %q: %+v", code, got)
		}
	}
}

func TestReadResponseLimitWaitRequiresCleanStreamEnd(t *testing.T) {
	errFrame := sseFrame(`{"type":"response.failed","response":{"id":"first","status":"failed","output":[],"error":{"code":"usage_limit_reached","resets_in_seconds":604800}}}`)
	done := sseFrame("[DONE]")
	for name, tail := range map[string]string{
		"completion":       testDone,
		"other response":   sseFrame(`{"type":"response.completed","response":{"id":"second"}}`),
		"second error":     errFrame,
		"late data":        done + testDelta,
		"two sentinels":    done + done,
		"partial event":    "data: {",
		"partial sentinel": strings.TrimSuffix(done, "\n"),
		"invalid field":    completedResponse + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(errFrame+tail, "text/event-stream")
			if got.ErrorCode == "" || got.Output != "" || got.RateLimit != nil {
				t.Fatalf("contradiction after refusal: %+v", got)
			}
		})
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{io.ErrUnexpectedEOF, "transport_error"},
		{context.Canceled, "cancelled"},
		{context.DeadlineExceeded, "timeout"},
	} {
		reader := io.MultiReader(strings.NewReader(errFrame+done), iotest.ErrReader(tc.err))
		got := ReadResponse(reader, "text/event-stream", "gpt-5.4", "medium")
		if got.ErrorCode != tc.want || got.Output != "" || got.RateLimit != nil {
			t.Fatalf("read failure %v: %+v", tc.err, got)
		}
	}
	for _, tail := range []string{"", done, ": heartbeat\n\n" + done} {
		reader := iotest.OneByteReader(strings.NewReader(testDelta + errFrame + tail))
		got := ReadResponse(reader, "", "gpt-5.4", "medium")
		if got.ErrorCode != "rate_limited" || got.Output != "" || got.RateLimit.WaitUntil(time.Now()) == nil {
			t.Fatalf("lost valid refusal on clean stream: %+v", got)
		}
	}
}
