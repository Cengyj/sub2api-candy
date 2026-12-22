//go:build unit

package candy

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadResponseUnlabelledFraming(t *testing.T) {
	const stream = testDelta + testDone
	for _, tt := range []struct{ name, contentType, body string }{
		{"named event", "", "event: response.output_text.delta\n" + stream},
		{"data only", "", stream},
		{"blank lines and comments", "", "\r\n\n: heartbeat\r\n\r\n" + stream},
		{"event metadata", "", "id: fixture\nretry: 1000\n" + stream},
		{"plain text", "text/plain; charset=utf-8", stream},
		{"binary default", "application/octet-stream", stream},
		{"explicit stream with conflicting parameters", "Text/Event-Stream; charset=utf-8; charset=ascii", stream},
		{"JSON", "", "\r\n \t" + completedResponse},
		{"framing inside JSON", "", `{"metadata":"event: response.failed\ndata: example",` + completedResponse[1:]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ReadResponse(iotest.OneByteReader(strings.NewReader(tt.body)), tt.contentType, "gpt-5.4", "medium")
			if got != (Observation{Output: answerLine}) {
				t.Fatalf("unexpected observation %+v", got)
			}
		})
	}
}

func TestReadResponseUnlabelledRejectsMixedOrIncompleteData(t *testing.T) {
	const stream = testDelta + testDone
	for _, tt := range []struct{ name, body, code string }{
		{"not at line start", " " + stream, "invalid_response"},
		{"HTML prefix", "<html>\n\n" + stream, "invalid_response"},
		{"JSON then stream", completedResponse + "\n\n" + stream, "invalid_response"},
		{"stream then JSON", stream + completedResponse + "\n\n", "invalid_response"},
		{"comment then JSON", ": heartbeat\n\n" + completedResponse + "\n\n" + stream, "invalid_response"},
		{"conflicting event", "event: response.failed\n" + stream, "invalid_response"},
		{"missing completion", testDelta, "incomplete_stream"},
		{"partial completion", strings.TrimSuffix(stream, "\n"), "incomplete_stream"},
		{"empty snapshot", testDelta + sseFrame(`{"type":"response.completed","response":{"output":[]}}`), "invalid_response"},
		{"error after end", stream + sseFrame("[DONE]") + testDelta, "invalid_response"},
		{"model mismatch", testDelta + sseFrame(`{"type":"response.completed","model":"other"}`), "model_mismatch"},
		{"rate limit", sseFrame(`{"type":"error","code":"rate_limit_exceeded"}`), "rate_limited"},
		{"empty", "", "empty_response"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := readTestResponse(tt.body, "")
			if got.ErrorCode != tt.code || got.Output != "" {
				t.Fatalf("want %q and no output, got %+v", tt.code, got)
			}
		})
	}
	for _, ct := range []string{"application/json", "Application/JSON; charset=utf-8; charset=ascii"} {
		if got := readTestResponse(stream, ct); got.ErrorCode != "invalid_response" || got.Output != "" {
			t.Fatalf("explicit JSON must not be retried as an event stream: %s", ct)
		}
	}
	for _, prefix := range []string{"", "d", "data:", stream, completedResponse} {
		reader := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(context.DeadlineExceeded))
		if got := ReadResponse(reader, "", "gpt-5.4", "medium"); got.ErrorCode != "timeout" || got.Output != "" {
			t.Fatalf("lost timeout after %d bytes: %+v", len(prefix), got)
		}
	}
}

func TestReadResponseUnlabelledLimits(t *testing.T) {
	for _, tt := range []struct {
		body, padding string
		limit         int
	}{
		{completedResponse, " ", maxFrameBytes},
		{testDelta + testDone, "\n", maxStreamBytes},
	} {
		for _, extra := range []int{0, 4096} {
			wire := tt.body + strings.Repeat(tt.padding, tt.limit-len(tt.body)+extra)
			reader := strings.NewReader(wire)
			got := ReadResponse(reader, "", "gpt-5.4", "medium")
			if extra == 0 && got != (Observation{Output: answerLine}) {
				t.Fatalf("answer at %d-byte limit lost: %+v", tt.limit, got)
			}
			if extra != 0 && (got != (Observation{ErrorCode: "truncated"}) || reader.Len() != extra-1) {
				t.Fatalf("expected a single overflow byte past %d, got %+v, remaining %d", tt.limit, got, reader.Len())
			}
		}
	}
}

func TestReadResponseStreamReaderError(t *testing.T) {
	for _, ct := range []string{"", "text/event-stream"} {
		reader := io.MultiReader(strings.NewReader(testDelta+testDone), iotest.ErrReader(bufio.ErrBufferFull))
		if got := ReadResponse(reader, ct, "gpt-5.4", "medium"); got.ErrorCode != "transport_error" || got.Output != "" {
			t.Fatalf("underlying read error after completion: %+v", got)
		}
	}
}
