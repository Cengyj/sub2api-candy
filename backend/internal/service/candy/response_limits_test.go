//go:build unit

package candy

import (
	"fmt"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadResponseExactLimits(t *testing.T) {
	const sse = "text/event-stream"
	const json = "application/json"

	// Include multi-byte input so a character-count implementation cannot
	// accidentally pass the byte limits.
	answer := strings.Repeat("糖", (maxOutputBytes-len(answerLine)-1)/3)
	answer += strings.Repeat(" ", maxOutputBytes-len(answer)-len(answerLine)-1) + "\n" + answerLine
	completed := testDelta + testDone
	padding := func(size int) string {
		const heartbeat = ":hb\n\n"
		return strings.Repeat(heartbeat, size/len(heartbeat)) + strings.Repeat("\n", size%len(heartbeat))
	}
	for _, test := range []struct {
		name, contentType, result string
		input                     func(extra int) string
	}{
		{"JSON", json, answerLine, func(extra int) string {
			return completedResponse + strings.Repeat(" ", maxFrameBytes-len(completedResponse)+extra)
		}},
		{"line LF", sse, answerLine, func(extra int) string {
			return ":" + strings.Repeat("x", maxFrameBytes-1+extra) + "\n\n" + completed
		}},
		{"line CRLF", sse, answerLine, func(extra int) string {
			text := strings.TrimSuffix(testDelta, "\n\n")
			return text + strings.Repeat(" ", maxFrameBytes-len(text)+extra) + "\r\n\r\n" + testDone
		}},
		{"multiline data", sse, answerLine, func(extra int) string {
			const data = "event: response.completed\ndata: {\"type\":\"response.completed\",\ndata: \"response\":{\"status\":\"completed\"}}"
			return testDelta + data + strings.Repeat(" ", maxFrameBytes-len(data)+extra) + "\n\n"
		}},
		{"multiline comment", sse, answerLine, func(extra int) string {
			prefix := strings.Repeat(":heartbeat\n", maxFrameBytes/12)
			event := strings.TrimSuffix(testDone, "\n\n")
			return testDelta + prefix + event + strings.Repeat(" ", maxFrameBytes-len(prefix)-len(event)+extra) + "\n\n"
		}},
		{"multiline comment CRLF", sse, answerLine, func(extra int) string {
			prefix := strings.Repeat(":heartbeat\r\n", maxFrameBytes/13)
			event := strings.TrimSuffix(testDone, "\n\n")
			return testDelta + prefix + event + strings.Repeat(" ", maxFrameBytes-len(prefix)-len(event)+extra) + "\r\n\r\n"
		}},
		{"mixed event fields", sse, answerLine, func(extra int) string {
			prefix := strings.Repeat("id: 12\n:heartbeat\nretry: 50\n", maxFrameBytes/30)
			return prefix + ":" + strings.Repeat(" ", maxFrameBytes-len(prefix)-1+extra) + "\n\n" + completed
		}},
		{"stream", sse, answerLine, func(extra int) string {
			return padding(maxStreamBytes-len(completed)+extra) + completed
		}},
		{"stream after completion", sse, answerLine, func(extra int) string {
			return completed + padding(maxStreamBytes-len(completed)+extra)
		}},
		{"visible JSON", json, answer, func(extra int) string {
			return strings.Replace(completedResponse, answerLine, strings.Repeat(" ", extra)+strings.Replace(answer, "\n", `\n`, 1), 1)
		}},
		{"visible SSE all layers", sse, answer, func(extra int) string {
			encoded := strings.Repeat(" ", extra) + strings.Replace(answer, "\n", `\n`, 1)
			body := testDelta + sseFrame(`{"type":"response.output_text.done","text":"FINAL_ANSWER: 21"}`) +
				sseFrame(`{"type":"response.output_item.done","item":`+assistantItem+"}") +
				sseFrame(`{"type":"response.completed","response":`+completedResponse+"}")
			return strings.ReplaceAll(body, answerLine, encoded)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for extra := range 2 {
				data := test.input(extra)
				reader := iotest.HalfReader(strings.NewReader(data))
				got := ReadResponse(reader, test.contentType, "gpt-5.4", "medium")
				if extra == 0 && (got.Output != test.result || got.ErrorCode != "") {
					t.Fatalf("at limit: got %q, %d bytes", got.ErrorCode, len(got.Output))
				}
				if extra == 1 && (got.Output != "" || got.ErrorCode != "truncated") {
					t.Fatalf("one byte over limit: got %q, %d bytes", got.ErrorCode, len(got.Output))
				}
			}
		})
	}
}

func TestReadResponseManyTinyDeltas(t *testing.T) {
	const small = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n"
	size := maxOutputBytes - len(answerLine)
	stream := strings.Repeat(small, size) + testDelta + testDone
	got := readTestResponse(stream, "text/event-stream")
	if got.ErrorCode != "" || got.Output != strings.Repeat("x", size)+answerLine {
		t.Fatalf("many tiny deltas got %q, %d bytes", got.ErrorCode, len(got.Output))
	}
	got = readTestResponse(small+stream, "text/event-stream")
	if got.ErrorCode != "truncated" || got.Output != "" {
		t.Fatalf("over-limit deltas got %q, %d bytes", got.ErrorCode, len(got.Output))
	}
}

func BenchmarkCandyResponseDeltas(b *testing.B) {
	for _, count := range []int{16, 256, 4096, 32000} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			delta := sseFrame(`{"type":"response.output_text.delta","delta":"x"}`)
			stream := strings.Repeat(delta, count) + testDelta + testDone
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for b.Loop() {
				got := readTestResponse(stream, "text/event-stream")
				if got.ErrorCode != "" || len(got.Output) != count+len(answerLine) {
					b.Fatal(got.ErrorCode)
				}
			}
		})
	}
}

func TestReadResponseMetadataBudgets(t *testing.T) {
	for extra := range 2 {
		items := strings.Repeat(`{"type":"reasoning"},`, maxOutputEntries-1+extra) + assistantItem
		parts := strings.Repeat(`{"type":"reasoning_text"},`, maxOutputEntries-1+extra) + `{"type":"output_text","text":"FINAL_ANSWER: 21"}`
		for name, data := range map[string]string{
			"items": `{"status":"completed","output":[` + items + `]}`,
			"parts": `{"status":"completed","output":[{"type":"message","role":"assistant","content":[` + parts + `]}]}`,
		} {
			got := readTestResponse(data, "application/json")
			if extra == 0 && got != (Observation{Output: answerLine}) {
				t.Fatalf("%s at metadata limit: %+v", name, got)
			}
			if extra == 1 && (got.ErrorCode == "" || got.Output != "") {
				t.Fatalf("%s over metadata limit: %+v", name, got)
			}
		}
	}
}
