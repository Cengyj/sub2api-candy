//go:build unit

package candy

import (
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func sseFrame(data string) string {
	return "data: " + data + "\n\n"
}

func TestReadResponseInterleavedSegments(t *testing.T) {
	// Different output items and parts arrive out of order. Each part's own
	// deltas stay in order. The terminal layers include the same text again.
	const first = `{"id":"m1","type":"message","role":"assistant","content":[{"type":"output_text","text":"圆形 9 颗，"},{"type":"output_text","text":"星形 12 颗。\n"}]}`
	const second = `{"id":"m2","type":"message","role":"assistant","content":[{"type":"output_text","text":"FINAL_ANSWER: 21"}]}`
	const hidden = `{"id":"r","type":"reasoning","summary":[{"text":"private"}]}`
	const ignored = `{"id":"u","type":"message","role":"user","content":[{"type":"output_text","text":"private"}]}`
	const final = `{"type":"response.completed","response":{"id":"resp","output":[` + hidden + "," + first + "," + second + "," + ignored + `]}}`
	prefix := sseFrame(`{"type":"response.created","response":{"id":"resp","status":"in_progress","output":[]}}`) +
		sseFrame(`{"type":"response.output_item.added","output_index":0,"item":`+hidden+"}") +
		sseFrame(`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"private"}`) +
		sseFrame(`{"type":"response.content_part.done","output_index":0,"item_id":"r","part":{"type":"reasoning_text","text":"private"}}`) +
		sseFrame(`{"type":"response.function_call_arguments.delta","delta":"private"}`) +
		sseFrame(`{"type":"response.output_item.added","output_index":2,"item":{"id":"m2","type":"message","role":"assistant","status":"in_progress","content":[]}}`) +
		sseFrame(`{"type":"response.content_part.added","output_index":2,"content_index":0,"part":{"type":"output_text","text":""}}`) +
		sseFrame(`{"type":"response.output_text.delta","item_id":"m2","delta":"FINAL_"}`) +
		sseFrame(`{"type":"response.output_text.delta","item_id":"m1","output_index":1,"content_index":1,"delta":"星形 12 颗。\n"}`) +
		sseFrame(`{"type":"response.output_text.delta","response_id":"resp","output_index":2,"delta":"ANSWER: 21"}`) +
		sseFrame(`{"type":"response.output_text.done","output_index":1,"content_index":0,"text":"圆形 9 颗，"}`) +
		sseFrame(`{"type":"response.output_item.done","output_index":3,"item":`+ignored+"}")
	text := sseFrame(`{"type":"response.output_text.done","item_id":"m2","text":"FINAL_ANSWER: 21"}`) +
		sseFrame(`{"type":"response.content_part.done","output_index":2,"part":{"type":"output_text","text":"FINAL_ANSWER: 21"}}`)
	items := sseFrame(`{"type":"response.output_item.done","item":`+second+"}") +
		sseFrame(`{"type":"response.output_item.done","item":`+first+"}")
	for name, body := range map[string]string{
		"direct":        prefix + testDone,
		"items only":    prefix + items + testDone,
		"partial done":  prefix + text + sseFrame(final),
		"full snapshot": sseFrame(final),
		"duplicates":    prefix + text + text + items + items + sseFrame(final) + sseFrame(final) + sseFrame("[DONE]"),
	} {
		t.Run(name, func(t *testing.T) {
			got := ReadResponse(iotest.OneByteReader(strings.NewReader(body)), "text/event-stream", "gpt-5.4", "medium")
			if got != (Observation{Output: "圆形 9 颗，星形 12 颗。\n" + answerLine}) {
				t.Fatalf("expected exactly one ordered assistant answer, got %+v", got)
			}
		})
	}
}

func TestReadResponseRejectsConflictingLayers(t *testing.T) {
	delta := sseFrame(`{"type":"response.output_text.delta","response_id":"r1","item_id":"a","output_index":0,"content_index":0,"delta":"FINAL_ANSWER: 21"}`)
	final := sseFrame(`{"type":"response.completed","response":` + completedResponse + "}")
	different := strings.Replace(final, "21", "29", 1)
	done := sseFrame(`{"type":"response.output_text.done","text":"FINAL_ANSWER: 21"}`)
	for name, body := range map[string]string{
		"null output":                 delta + sseFrame(`{"type":"response.completed","response":{"output":null}}`),
		"no evidence at position":     strings.Replace(delta, `"output_index":0`, `"output_index":4294967295`, 1) + testDone,
		"no evidence at part":         strings.Replace(delta, `"content_index":0`, `"content_index":4294967295`, 1) + testDone,
		"item added incomplete":       sseFrame(`{"type":"response.output_item.added","item":{"type":"message","role":"assistant","status":"incomplete"}}`) + delta + testDone,
		"empty item status":           strings.Replace(final, `"role":`, `"status":"","role":`, 1),
		"explicit hidden delta part":  strings.Replace(delta, `"delta":`, `"part":{"type":"reasoning_text"},"delta":`, 1) + testDone,
		"effort mismatch":             delta + sseFrame(`{"type":"response.completed","effort":"high","reasoning":{"effort":"medium"}}`),
		"embedded duplicate key":      strings.Replace(final, `"status":`, `"unknown":{"status":1,"status":2},"status":`, 1),
		"null response":               delta + sseFrame(`{"type":"response.completed","response":null}`),
		"empty outer output":          delta + sseFrame(`{"type":"response.completed","output":[],"response":`+completedResponse+"}"),
		"empty inner output":          delta + sseFrame(`{"type":"response.completed","output":[`+assistantItem+`],"response":{"output":[]}}`),
		"status conflict":             delta + sseFrame(`{"type":"response.completed","status":"in_progress","response":{"status":"completed"}}`),
		"null completed status":       delta + sseFrame(`{"type":"response.completed","status":null}`),
		"null done":                   delta + sseFrame(`{"type":"response.output_text.done","text":null}`) + testDone,
		"empty item":                  delta + sseFrame(`{"type":"response.output_item.done","item":{"type":"message","role":"assistant","content":[]}}`) + testDone,
		"item id conflict":            delta + sseFrame(`{"type":"response.output_text.done","item_id":"b","text":"FINAL_ANSWER: 21"}`) + testDone,
		"item changed position":       delta + sseFrame(`{"type":"response.output_text.done","output_index":1,"item_id":"a","text":"FINAL_ANSWER: 21"}`) + testDone,
		"content index mismatch":      strings.Replace(delta, `"content_index":0`, `"content_index":1`, 1) + final,
		"same text split differently": delta + strings.Replace(final, answerLine, `FINAL_"},{"type":"output_text","text":"ANSWER: 21`, 1),
		"negative index":              strings.Replace(delta, `"content_index":0`, `"content_index":-1`, 1) + testDone,
		"null index":                  strings.Replace(delta, `"output_index":0`, `"output_index":null`, 1) + testDone,
		"conflicting item ids":        delta + sseFrame(`{"type":"response.output_item.done","item_id":"a","item":{"id":"b",`+assistantItem[1:]+"}") + testDone,
		"duplicate item ids":          strings.Replace(final, assistantItem, `{"id":"a",`+assistantItem[1:]+`,{"id":"a",`+assistantItem[1:], 1),
		"user delta":                  strings.Replace(delta, `"delta":`, `"role":"user","delta":`, 1) + testDone,
		"non-assistant created":       sseFrame(`{"type":"response.created","response":{"output":[{"type":"message","role":"user"}]}}`) + delta + testDone,
		"non-assistant added":         sseFrame(`{"type":"response.output_item.added","item":{"type":"message","role":"user"}}`) + delta + testDone,
		"role change":                 delta + strings.Replace(final, "assistant", "system", 1),
		"hidden part":                 delta + sseFrame(`{"type":"response.content_part.done","part":{"type":"reasoning_text","text":"private"}}`) + testDone,
		"late delta":                  done + delta + testDone,
		"conflicting done":            delta + strings.Replace(done, "21", "29", 1) + testDone,
		"cross response":              delta + strings.Replace(done, `"text":`, `"response_id":"r2","text":`, 1) + testDone,
		"mixed envelope ids":          delta + sseFrame(`{"type":"response.completed","response_id":"r1","response":{"id":"r2"}}`),
		"contradictory terminal":      delta + final + different,
		"terminal empty":              delta + final + sseFrame(`{"type":"response.completed","output":[]}`),
		"late incomplete":             delta + final + sseFrame(`{"type":"response.incomplete"}`),
		"late error":                  delta + final + sseFrame(`{"type":"error","message":"private"}`),
		"late output":                 delta + final + delta,
		"post sentinel error":         delta + final + sseFrame("[DONE]") + sseFrame(`{"type":"error","message":"private"}`),
		"late partial frame":          delta + final + "data: {}" + "\n",
		"missing final blank":         delta + strings.TrimSuffix(testDone, "\n") + "\r",
		"upstream cancellation":       delta + sseFrame(`{"type":"response.cancelled"}`) + testDone,
		"upstream cancellation US":    delta + sseFrame(`{"type":"response.canceled"}`) + testDone,
		"duplicate response":          delta + sseFrame(`{"type":"response.completed","response":{},"response":{}}`),
		"duplicate delta":             strings.Replace(delta, `"delta":`, `"delta":"private","delta":`, 1) + testDone,
		"duplicate key in item":       strings.Replace(final, `"text":`, `"text":"private","te\u0078t":`, 1),
		"bad UTF-8 in comment":        ":\xff\n\n" + final,
		"nul in comment":              ":\x00\n\n" + final,
		"nul in hidden field":         strings.Replace(final, `"status":`, `"private":"\u0000","status":`, 1),
		"nul in delta":                strings.Replace(delta, "21", `21\u0000`, 1) + testDone,
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(body, "text/event-stream")
			if got.ErrorCode == "" || got.ErrorCode == "cancelled" || got.Output != "" {
				t.Fatalf("an incomplete or contradictory stream must fail safely, got %+v", got)
			}
		})
	}
}

func TestReadResponseIndependentMetadata(t *testing.T) {
	const known = `"model":"gpt-5.4","reasoning_effort":"medium"`
	created := sseFrame(`{"type":"response.created","response":{` + known + "}}")
	conflict := sseFrame(`{"type":"response.completed","model":"gpt-5.4-other","reasoning_effort":"high","usage":{"input_tokens":0},"response":{` +
		known + `,"usage":{"output_tokens":12,"output_tokens_details":{"reasoning_tokens":5}},` + completedResponse[1:] + "}")
	got := readTestResponse(created+conflict, "text/event-stream")
	if got.ErrorCode != "model_mismatch" || got.Model != "" || got.Effort != "" || got.Output != "" ||
		got.InputTokens == nil || *got.InputTokens != 0 || got.OutputTokens == nil || *got.OutputTokens != 12 ||
		got.ReasoningTokens == nil || *got.ReasoningTokens != 5 {
		t.Fatalf("conflicting identity fields and independent counts, got %+v", got)
	}
	usage := sseFrame(`{"type":"response.completed","usage":{"input_tokens":10},"response":` + completedResponse + "}")
	conflicting := strings.Replace(usage, `"input_tokens":10`, `"input_tokens":20`, 1)
	got = readTestResponse(usage+conflicting, "text/event-stream")
	if got.ErrorCode != "invalid_response" || got.InputTokens != nil || got.Output != "" {
		t.Fatalf("inconsistent terminal usage %+v", got)
	}
	for _, model := range []string{"gpt-5.40", "gpt-5.4-mini", "gpt-5.4-2026-03-05-extra", "gpt-5.4-2026-3-5", "gpt-5.4-0000-01-01"} {
		got := readTestResponse(`{"model":"`+model+`",`+completedResponse[1:], "application/json")
		if got.ErrorCode != "model_mismatch" || got.Output != "" || got.Model != "" {
			t.Fatalf("non-canonical snapshot %q got %+v", model, got)
		}
	}
	got = readTestResponse(strings.Replace(completedResponse, answerLine, `\\u0000\n  FINAL_ANSWER: 21\t\n`, 1), "application/json")
	if got.ErrorCode != "" || got.Output != "\\u0000\n  FINAL_ANSWER: 21\t\n" {
		t.Fatalf("preserve exact answer bytes, including literal escape; got %+v", got)
	}
}

func TestReadResponseReadFailureAfterAnswer(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{io.ErrUnexpectedEOF, "transport_error"},
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "cancelled"},
	} {
		for contentType, body := range map[string]string{
			"application/json":  completedResponse,
			"text/event-stream": testDelta + testDone + sseFrame("[DONE]"),
		} {
			reader := io.MultiReader(strings.NewReader(body), iotest.ErrReader(test.err))
			got := ReadResponse(reader, contentType, "gpt-5.4", "medium")
			if got.ErrorCode != test.code || got.Output != "" {
				t.Fatalf("%s error after a valid-looking answer got %+v", contentType, got)
			}
		}
	}
}

func TestReadResponseDocumentWireFields(t *testing.T) {
	const fields = `"id":"resp_1","object":"response","text":{"format":{"type":"text"},"verbosity":"medium"},"error":null,"incomplete_details":null,"reasoning":{"summary":null,"effort":"medium"}`
	full := `{` + fields + `,` + completedResponse[1:]
	for name, wire := range map[string]string{
		"JSON":         full,
		"nested event": sseFrame(`{"type":"response.completed","response":` + full + "}"),
		"direct event": sseFrame(`{"type":"response.completed",` + full[1:]),
	} {
		t.Run(name, func(t *testing.T) {
			contentType := "text/event-stream"
			if name == "JSON" {
				contentType = "application/json"
			}
			got := readTestResponse(wire, contentType)
			if got != (Observation{Output: answerLine, Effort: "medium"}) {
				t.Fatalf("text config must not be interpreted as output: %+v", got)
			}
		})
	}
	bad := testDelta + sseFrame(`{"type":"response.output_text.done","text":{"format":{"type":"text"}}}`) + testDone
	if got := readTestResponse(bad, "text/event-stream"); got.ErrorCode != "invalid_response" || got.Output != "" {
		t.Fatalf("a text.done event must carry a string: %+v", got)
	}
	for _, model := range []string{"gpt-5.4", "gpt-5.4-2026-03-05-2026-03-06"} {
		got := ReadResponse(strings.NewReader(`{"model":"`+model+`",`+completedResponse[1:]), "application/json", "gpt-5.4-2026-03-05", "medium")
		if got.ErrorCode != "model_mismatch" || got.Model != "" || got.Output != "" {
			t.Fatalf("a pinned snapshot must be matched exactly: %+v", got)
		}
	}
}

func TestReadResponseInterruptedTerminal(t *testing.T) {
	last := "event: response.completed\r\ndata: " + `{"type":"response.completed","response":` + completedResponse + "}\r\n\r\n"
	for i := range len(last) {
		got := readTestResponse(testDelta+last[:i], "text/event-stream")
		if got.ErrorCode == "" || got.Output != "" {
			t.Fatalf("interrupted terminal after byte %d unexpectedly yielded %+v", i, got)
		}
	}
	if got := readTestResponse(testDelta+last, "text/event-stream"); got != (Observation{Output: answerLine}) {
		t.Fatalf("complete terminal got %+v", got)
	}
}

func TestReadResponseRequiresCompleteVisiblePositions(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","delta":"FINAL_ANSWER: 21"`
	const prefix = `{"type":"response.output_text.delta","delta":"FINAL_"`
	const suffix = `{"type":"response.output_text.delta","delta":"ANSWER: 21"`
	const hidden = `{"type":"response.reasoning_text.delta","item_id":"hidden","delta":"private"`
	const tool = `{"type":"response.function_call_arguments.done","arguments":"private"`
	const generic = `{"type":"response.content_part.done","part":{"type":"output_text","text":"FINAL_ANSWER: 21"}}`
	const started = `{"type":"response.output_item.added","output_index":1,"item":{"type":"message","role":"assistant","content":[],"status":"in_progress"}}`
	second := sseFrame(delta + `,"output_index":1}`)
	withID := sseFrame(delta + `,"item_id":"hidden"}`)
	for name, wire := range map[string]string{
		"first item missing":          second,
		"middle item missing":         sseFrame(prefix+"}") + sseFrame(suffix+`,"output_index":2}`),
		"first part missing":          sseFrame(delta + `,"content_index":1}`),
		"middle part missing":         sseFrame(prefix+"}") + sseFrame(suffix+`,"content_index":2}`),
		"hole before done":            sseFrame(delta+`,"content_index":1}`) + sseFrame(strings.Replace(generic, `"part":`, `"content_index":1,"part":`, 1)),
		"ambiguous part":              sseFrame(suffix+`,"content_index":1}`) + sseFrame(prefix+"}"),
		"ambiguous item":              sseFrame(suffix+`,"output_index":1}`) + sseFrame(prefix+"}"),
		"missing numbered event":      sseFrame(prefix+`,"sequence_number":2}`) + sseFrame(suffix+`,"sequence_number":4}`),
		"backwards numbered event":    sseFrame(prefix+`,"sequence_number":2}`) + sseFrame(suffix+`,"sequence_number":1}`),
		"repeated delta number":       sseFrame(prefix+`,"sequence_number":2}`) + sseFrame(suffix+`,"sequence_number":2}`),
		"unfulfilled assistant item":  testDelta + sseFrame(started),
		"empty second part":           testDelta + sseFrame(`{"type":"response.output_text.done","content_index":1,"text":""}`),
		"empty second item":           testDelta + sseFrame(`{"type":"response.output_text.done","output_index":1,"text":""}`),
		"incomplete parent":           sseFrame(delta + `,"item":{"type":"message","role":"assistant","status":"incomplete"}}`),
		"conflicting parent":          sseFrame(`{"type":"response.output_text.done","text":"FINAL_ANSWER: 21","item":` + strings.Replace(assistantItem, "21", "29", 1) + "}"),
		"unattributed generic part":   sseFrame(generic),
		"hidden indexed":              sseFrame(hidden+`,"output_index":0}`) + withID,
		"hidden by id":                sseFrame(hidden+"}") + withID,
		"hidden after text":           withID + sseFrame(hidden+"}"),
		"tool by position":            sseFrame(tool+`,"output_index":0}`) + testDelta,
		"tool by id":                  sseFrame(tool+`,"item_id":"hidden"}`) + withID,
		"same id different index":     sseFrame(hidden+`,"output_index":0}`) + sseFrame(delta+`,"output_index":1,"item_id":"hidden"}`),
		"empty progress after output": testDelta + sseFrame(`{"type":"response.in_progress","response":{"output":[]}}`),
		"empty added item after text": testDelta + sseFrame(strings.Replace(started, `"output_index":1`, `"output_index":0`, 1)),
		"nested user role in text":    sseFrame(delta + `,"response":{"role":"user"}}`),
		"contested delta field":       sseFrame(delta + `,"text":"FINAL_ANSWER: 29"}`),
		"created after output":        testDelta + sseFrame(`{"type":"response.created","response":{"output":[]}}`),
		"duplicate creation":          strings.Repeat(sseFrame(`{"type":"response.created","response":{"id":"r"}}`), 2) + testDelta,
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(wire+testDone, "text/event-stream")
			if got.ErrorCode == "" || got.Output != "" {
				t.Fatalf("unconfirmed visible text %+v", got)
			}
		})
	}
	for name, wire := range map[string]string{
		"accounted hidden item":                sseFrame(hidden+`,"output_index":0}`) + second + testDone,
		"unindexed hidden with unrelated id":   sseFrame(hidden+"}") + sseFrame(delta+`,"item_id":"m"}`) + testDone,
		"ignored metadata with no coordinates": sseFrame(tool+"}") + testDelta + testDone,
		"confirmed generic part":               sseFrame(strings.Replace(generic, `"part":`, `"role":"assistant","part":`, 1)) + testDone,
		"parent agrees":                        sseFrame(`{"type":"response.output_text.done","text":"FINAL_ANSWER: 21","item":`+assistantItem+"}") + testDone,
		"numbered stream repeated completion":  sseFrame(prefix+`,"sequence_number":2}`) + sseFrame(suffix+`,"sequence_number":3}`) + strings.Repeat(sseFrame(`{"type":"response.completed","sequence_number":4}`), 2),
		"numbered hidden event":                sseFrame(prefix+`,"sequence_number":0}`) + sseFrame(tool+`,"sequence_number":1}`) + sseFrame(suffix+`,"sequence_number":2}`) + testDone,
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(wire, "text/event-stream")
			if got != (Observation{Output: answerLine}) {
				t.Fatalf("complete answer lost %+v", got)
			}
		})
	}
}

func TestReadResponseRejectsInvalidCompletionMetadata(t *testing.T) {
	for name, metadata := range map[string]string{
		"non-assistant role":        `"role":"user"`,
		"nested non-assistant role": `"response":{"role":"user"}`,
		"null role":                 `"role":null`,
		"empty type":                `"response":{"type":""}`,
		"conflicting nested type":   `"response":{"type":"response.failed","status":"completed"}`,
		"null model":                `"response":{"model":null}`,
		"null effort":               `"reasoning":{"effort":null}`,
		"null response id":          `"response_id":null`,
		"empty response id":         `"id":""`,
	} {
		t.Run(name, func(t *testing.T) {
			got := readTestResponse(testDelta+sseFrame(`{"type":"response.completed",`+metadata+"}"), "text/event-stream")
			if got.ErrorCode == "" || got.Output != "" {
				t.Fatalf("invalid completion accepted %+v", got)
			}
		})
	}
}

func TestReadResponseUsageSafeForJSONNumbers(t *testing.T) {
	for _, huge := range []string{"9007199254740992", "9223372036854775807", "9223372036854775808", "99999999999999999999999999999999999999999"} {
		body := `{"usage":{"input_tokens":` + huge + `,"output_tokens":9007199254740991,"output_tokens_details":{"reasoning_tokens":0}},` + completedResponse[1:]
		got := readTestResponse(body, "application/json")
		if got.ErrorCode != "" || got.Output != answerLine || got.InputTokens != nil || got.OutputTokens == nil || *got.OutputTokens != 9007199254740991 || got.ReasoningTokens == nil || *got.ReasoningTokens != 0 {
			t.Fatalf("one imprecise counter must be unknown, got %+v", got)
		}
	}
	const started = `{"type":"response.created","response":{"model":"gpt-5.4","usage":{"output_tokens":8}}}`
	const completion = `{"type":"response.completed","response":{"model":null,"usage":{"input_tokens":0,"output_tokens":9007199254740992,"output_tokens_details":{"reasoning_tokens":9223372036854775808}}}}`
	got := readTestResponse(sseFrame(started)+testDelta+sseFrame(completion), "text/event-stream")
	if got.ErrorCode != "model_mismatch" || got.Model != "" || got.Output != "" || got.InputTokens == nil || *got.InputTokens != 0 || got.OutputTokens != nil || got.ReasoningTokens != nil {
		t.Fatalf("null echo and out-of-range usage must clear stale observations: %+v", got)
	}
}
