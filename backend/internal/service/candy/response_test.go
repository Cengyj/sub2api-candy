//go:build unit

package candy

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	answerLine        = "FINAL_ANSWER: 21"
	assistantItem     = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"FINAL_ANSWER: 21"}]}`
	completedResponse = `{"status":"completed","output":[` + assistantItem + `]}`
	testDelta         = "data: " + `{"type":"response.output_text.delta","delta":"FINAL_ANSWER: 21"}` + "\n\n"
	testDone          = "data: " + `{"type":"response.completed","response":{"status":"completed"}}` + "\n\n"
)

func readTestResponse(in, contentType string) Observation {
	return ReadResponse(strings.NewReader(in), contentType, "gpt-5.4", "medium")
}

func TestReadResponseJSON(t *testing.T) {
	if got := ReadResponse(nil, "", "gpt-5.4", "medium"); got.ErrorCode != "empty_response" {
		t.Fatal("nil body must be classified as empty")
	}
	const body = `{
		"model":"gpt-5.4-2026-03-05","status":"completed","reasoning":{"effort":"medium"},
		"output":[
			{"type":"reasoning","summary":[{"text":"FINAL_ANSWER: 32"}]},
			{"type":"function_call","arguments":"FINAL_ANSWER: 99"},
			{"type":"message","role":"user","content":[{"type":"output_text","text":"FINAL_ANSWER: 0"}]},
			{"type":"message","role":"assistant","content":[
				{"type":"reasoning_text","text":"FINAL_ANSWER: 29"},
				{"type":"output_text","text":"9 圆、12 星。\r\n"},
				{"type":"output_text","text":"FINAL_ANSWER: 21"}]}
		],
		"usage":{"input_tokens":120,"output_tokens":37,"output_tokens_details":{"reasoning_tokens":0}}
	}`
	got := readTestResponse(body, "application/json; charset=utf-8")
	if got.ErrorCode != "" || got.Model != "gpt-5.4-2026-03-05" || got.Effort != "medium" ||
		got.Output != "9 圆、12 星。\r\n"+answerLine || got.InputTokens == nil || *got.InputTokens != 120 ||
		got.OutputTokens == nil || *got.OutputTokens != 37 || got.ReasoningTokens == nil || *got.ReasoningTokens != 0 {
		t.Fatalf("unexpected observation %+v", got)
	}
	got = readTestResponse(completedResponse, "application/json")
	if got != (Observation{Output: answerLine}) {
		t.Fatalf("unknown metadata must remain absent: %+v", got)
	}
}

func TestReadResponseMetadata(t *testing.T) {
	// If a later observation contradicts the request, an earlier echo of
	// the request is no longer evidence of the effective model or effort.
	const prefix = "data: " + `{"type":"response.created","response":{"model":"gpt-5.4","reasoning":{"effort":"medium"}}}` + "\n\n"
	for _, tt := range []struct{ field, code string }{
		{`"model":"gpt-5.5"`, "model_mismatch"},
		{`"reasoning":{"effort":"high"}`, "effort_mismatch"},
	} {
		final := "data: " + `{"type":"response.completed","response":{` + tt.field + `,"usage":{"input_tokens":78,"output_tokens":-1},` + completedResponse[1:] + "}\n\n"
		got := readTestResponse(prefix+final, "text/event-stream")
		if got.Output != "" || got.ErrorCode != tt.code || got.InputTokens == nil || *got.InputTokens != 78 || got.OutputTokens != nil ||
			(tt.code == "model_mismatch" && got.Model != "") || (tt.code == "effort_mismatch" && got.Effort != "") {
			t.Fatalf("mismatch should keep known usage and clear conflicting observations: %+v", got)
		}
	}
}

func TestReadResponseStream(t *testing.T) {
	prefix := ": heartbeat\r\n\r\nevent: response.created\r\ndata: " + `{"type":"response.created",` + "\r\ndata: " + `"response":{"status":"in_progress","model":"gpt-5.4","reasoning":{"effort":"medium"}}}` + "\r\n\r\n" +
		"data: " + `{"type":"response.reasoning_summary_text.delta","delta":"FINAL_ANSWER: 29"}` + "\n\n"
	textDone := "data: " + `{"type":"response.output_text.done","text":"FINAL_ANSWER: 21"}` + "\n\n"
	itemDone := "data: " + `{"type":"response.output_item.done","item":` + assistantItem + "}\n\n"
	final := "data: " + `{"type":"response.completed","response":` + completedResponse + `,"usage":{"input_tokens":5}}` + "\n\n"
	for name, body := range map[string]string{
		"all events and duplicate completion": testDelta + textDone + itemDone + final + final + "data: [DONE]\n\n",
		"delta only":                          testDelta + testDone,
		"done text only":                      textDone + testDone,
		"done item only":                      itemDone + testDone,
		"terminal snapshot only":              final,
		"named event":                         testDelta + "event: response.done\ndata: " + `{"response":{"status":"completed"}}` + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			// Small reads split frame boundaries and exercise CRLF and multiline data.
			got := ReadResponse(iotest.OneByteReader(strings.NewReader(prefix+body)), "text/event-stream; charset=UTF-8", "gpt-5.4", "medium")
			if got.ErrorCode != "" || got.Output != answerLine || got.Model != "gpt-5.4" || got.Effort != "medium" {
				t.Fatalf("unexpected stream observation %+v", got)
			}
			if strings.Contains(body, final) && (got.InputTokens == nil || *got.InputTokens != 5) {
				t.Fatal("missing terminal usage")
			}
		})
	}
}

func TestReadResponseRejectsInvalidOrIncomplete(t *testing.T) {
	stream := "text/event-stream"
	jsonType := "application/json"
	for _, tt := range []struct{ name, contentType, body, want string }{
		{"empty", jsonType, "\n", "empty_response"},
		{"empty stream", stream, "", "empty_response"},
		{"empty text", jsonType, strings.ReplaceAll(completedResponse, answerLine, " "), "empty_response"},
		{"tool only", jsonType, strings.ReplaceAll(completedResponse, "message", "function_call"), "empty_response"},
		{"not assistant", jsonType, strings.ReplaceAll(completedResponse, "assistant", "system"), "empty_response"},
		{"untrusted output", jsonType, `{"status":"completed","output_text":"FINAL_ANSWER: 21"}`, "empty_response"},
		{"truncated", jsonType, strings.Replace(completedResponse, "completed", "incomplete", 1), "truncated"},
		{"incomplete item", jsonType, strings.Replace(completedResponse, `"role"`, `"status":"incomplete","role"`, 1), "truncated"},
		{"incomplete details", jsonType, `{"incomplete_details":{"reason":"max_output_tokens"},` + completedResponse[1:], "truncated"},
		{"unconfirmed", jsonType, `{"output":[` + assistantItem + `]}`, "invalid_response"},
		{"duplicate status", jsonType, `{"status":"incomplete",` + completedResponse[1:], "invalid_response"},
		{"malformed", jsonType, completedResponse + "!", "invalid_response"},
		{"bad encoding", jsonType, strings.ReplaceAll(completedResponse, answerLine, "\xff"+answerLine), "invalid_response"},
		{"nul text", jsonType, strings.ReplaceAll(completedResponse, answerLine, `\u0000`+answerLine), "invalid_response"},
		{"json error", jsonType, `{"error":{"message":"sample-private-data"}}`, "upstream_error"},
		{"model mismatch", jsonType, `{"model":"sample-private-data",` + completedResponse[1:], "model_mismatch"},
		{"invalid date", jsonType, `{"model":"gpt-5.4-2026-02-29",` + completedResponse[1:], "model_mismatch"},
		{"effort mismatch", jsonType, `{"reasoning":{"effort":"sample-private-data"},` + completedResponse[1:], "effort_mismatch"},
		{"conflicting efforts", jsonType, `{"reasoning_effort":"high","reasoning":{"effort":"medium"},` + completedResponse[1:], "effort_mismatch"},
		{"empty snapshot", stream, testDelta + "data: " + `{"type":"response.completed","response":{"status":"completed","output":[]}}` + "\n\n", "invalid_response"},
		{"empty done text", stream, testDelta + "data: " + `{"type":"response.output_text.done","text":""}` + "\n\n" + testDone, "invalid_response"},
		{"non-assistant done", stream, testDelta + "data: " + `{"type":"response.output_item.done","item":{"type":"message","role":"user","content":[]}}` + "\n\n" + testDone, "invalid_response"},
		{"not completed", stream, testDelta, "incomplete_stream"},
		{"done sentinel only", stream, testDelta + "data: [DONE]\n\n", "incomplete_stream"},
		{"truncated final frame", stream, testDelta + strings.TrimSuffix(testDone, "\n"), "incomplete_stream"},
		{"stream incomplete", stream, testDelta + "data: " + `{"type":"response.incomplete"}` + "\n\n", "truncated"},
		{"stream failed", stream, testDelta + "data: " + `{"type":"response.failed","response":{"error":{"message":"sample-private-data"}}}` + "\n\n", "upstream_error"},
		{"stream error", stream, testDelta + "data: " + `{"type":"error","message":"sample-private-data"}` + "\n\n", "upstream_error"},
		{"bad event", stream, testDelta + "data: !\n\n" + testDone, "invalid_response"},
		{"conflicting event", stream, testDelta + "event: response.incomplete\n" + testDone, "invalid_response"},
		{"stream status incomplete", stream, testDelta + strings.Replace(testDone, `"status":"completed"`, `"status":"incomplete"`, 1), "truncated"},
		{"stream status failed", stream, testDelta + strings.Replace(testDone, `"status":"completed"`, `"status":"failed"`, 1), "upstream_error"},
		{"stream switched model", stream, "data: " + `{"type":"response.created","response":{"model":"gpt-5.5"}}` + "\n\n" + testDelta + testDone, "model_mismatch"},
		{"unconfirmed done", stream, testDelta + "data: " + `{"type":"response.done","response":{"status":"in_progress"}}` + "\n\n", "incomplete_stream"},
		{"malformed delta", stream, testDelta + "data: " + `{"type":"response.output_text.delta"}` + "\n\n" + testDone, "invalid_response"},
		{"malformed item", stream, testDelta + "data: " + `{"type":"response.output_item.done"}` + "\n\n" + testDone, "invalid_response"},
		{"embedded rate limit", stream, testDelta + "data: " + `{"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","message":"sample-private-data"}}}` + "\n\n", "rate_limited"},
		{"embedded error", stream, testDelta + "data: " + `{"type":"response.error","message":"sample-private-data"}` + "\n\n" + testDone, "upstream_error"},
		{"conflicting delta", stream, testDelta + "data: " + `{"type":"response.completed","response":` + strings.Replace(completedResponse, "21", "29", 1) + "}\n\n", "invalid_response"},
		{"stream changed response", stream, "data: " + `{"type":"response.created","response":{"id":"resp_a"}}` + "\n\n" + testDelta + strings.Replace(testDone, `"status"`, `"id":"resp_b","status"`, 1), "invalid_response"},
		{"different snapshots", stream, "data: " + `{"type":"response.created","response":{"model":"gpt-5.4-2026-03-01"}}` + "\n\n" + testDelta + strings.Replace(testDone, `"status"`, `"model":"gpt-5.4-2026-03-02","status"`, 1), "model_mismatch"},
		{"stream switched effort", stream, testDelta + strings.Replace(testDone, `"response":`, `"reasoning_effort":"low","response":`, 1), "effort_mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := readTestResponse(tt.body, tt.contentType)
			if got.ErrorCode != tt.want || got.Output != "" || strings.Contains(fmt.Sprint(got), "sample-private-data") {
				t.Fatalf("want %s with no untrusted text, got %+v", tt.want, got)
			}
		})
	}
}

func TestReadResponseLimits(t *testing.T) {
	limit := strings.Repeat("x", (32<<10)-len(answerLine)) + answerLine
	got := readTestResponse(strings.Replace(completedResponse, answerLine, limit, 1), "application/json")
	if got.Output != limit || got.ErrorCode != "" {
		t.Fatalf("32 KiB should fit, got error %q", got.ErrorCode)
	}
	for _, tt := range []struct{ contentType, body string }{
		{"application/json", strings.Replace(completedResponse, answerLine, limit+"!", 1)},
		{"application/json", strings.Repeat(" ", 2<<20) + completedResponse},
		{"text/event-stream", strings.Replace(testDelta, answerLine, limit, 1) + testDelta + testDone},
		{"text/event-stream", strings.Repeat("data:"+strings.Repeat("x", 1024)+"\n", 260) + "\n" + testDone},
		{"text/event-stream", ":" + strings.Repeat("x", 1<<20) + "\n\n" + testDelta + testDone},
		{"text/event-stream", strings.Repeat(":"+strings.Repeat("x", 1024)+"\n\n", 2048) + testDelta + testDone},
	} {
		got = readTestResponse(tt.body, tt.contentType)
		if got.ErrorCode != "truncated" || got.Output != "" {
			t.Fatalf("oversized response must never be graded, got %q (%d bytes)", got.ErrorCode, len(got.Output))
		}
	}
}

func TestReadResponseIOErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{io.ErrUnexpectedEOF, "transport_error"},
		{context.Canceled, "cancelled"},
		{context.DeadlineExceeded, "timeout"},
	} {
		for _, ct := range []string{"application/json", "text/event-stream"} {
			got := ReadResponse(iotest.ErrReader(tt.err), ct, "gpt-5.4", "medium")
			if got.ErrorCode != tt.want || got.Output != "" {
				t.Fatalf("want %s for %s, got %+v", tt.want, ct, got)
			}
		}
	}
}
