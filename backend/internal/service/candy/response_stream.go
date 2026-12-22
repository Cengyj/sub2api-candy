package candy

import (
	"bufio"
	"bytes"
	"io"
	"unicode/utf8"
)

// Only an SSE field at the start of the first non-empty line is evidence of
// a stream. Peek within the existing buffer so neither fragmented headers
// nor JSON strings containing "data:" can change the framing.
func hasStreamPrefix(reader *bufio.Reader) (bool, error) {
	const width = len("event:")
	for offset := 0; offset+width <= reader.Size(); offset++ {
		prefix, err := reader.Peek(offset + width)
		if err != nil && err != io.EOF {
			return false, err
		}
		if len(prefix) <= offset {
			return false, nil
		}
		prefix = prefix[offset:]
		if prefix[0] == '\r' || prefix[0] == '\n' {
			continue
		}
		return prefix[0] == ':' || bytes.HasPrefix(prefix, []byte("event:")) ||
			bytes.HasPrefix(prefix, []byte("data:")) || bytes.HasPrefix(prefix, []byte("id:")) ||
			bytes.HasPrefix(prefix, []byte("retry:")), nil
	}
	return false, nil
}

// Bound the whole wire stream (including blank lines), the raw lines and
// each event. Count comments and every internal CRLF/LF byte, excluding
// the line endings that separate frames so a single line can fill the cap.
func (r *responseReader) readStream(body io.Reader, infer bool) string {
	input := &io.LimitedReader{R: body, N: maxStreamBytes + 1}
	reader := bufio.NewReader(input)
	if infer {
		stream, err := hasStreamPrefix(reader)
		if err != nil {
			return readErrorCode(err)
		}
		if !stream {
			// Count any prefetched bytes against the smaller JSON budget.
			input.N -= maxStreamBytes - maxFrameBytes
			return r.readJSON(reader)
		}
	}
	var event responseEvent
	var partial []byte
	var data bytes.Buffer
	var name string
	var frameBytes int
	var seen, sentinel bool
	var pending *RateLimit
	for {
		raw, err := reader.ReadSlice('\n')
		if input.N == 0 || len(partial)+len(raw) > maxFrameBytes+2 {
			return "truncated"
		}
		if err == bufio.ErrBufferFull && len(raw) != reader.Size() {
			// A short read with this error came from the underlying reader,
			// not ReadSlice's long-line handling. Retrying could spin forever.
			return readErrorCode(err)
		}
		if err == bufio.ErrBufferFull || len(partial) != 0 {
			// Most lines fit the small reader. Allocate at most one extra
			// line (including CRLF) on demand, reusing it across long frames.
			if partial == nil {
				partial = make([]byte, 0, maxFrameBytes+2)
			}
			partial = append(partial, raw...)
			if err == bufio.ErrBufferFull {
				continue
			}
			raw, partial = partial, partial[:0]
		}
		if err == io.EOF {
			if len(raw) > maxFrameBytes {
				return "truncated"
			}
			if len(raw) != 0 || frameBytes != 0 {
				return "incomplete_stream"
			}
			break
		}
		if err != nil {
			return readErrorCode(err)
		}

		line := bytes.TrimSuffix(raw[:len(raw)-1], []byte("\r"))
		if len(line) == 0 {
			if data.Len() != 0 {
				seen = true
				switch {
				case sentinel:
					return "invalid_response"
				case bytes.Equal(bytes.Trim(data.Bytes(), " \t\r\n"), []byte("[DONE]")):
					if (!r.completed && pending == nil) || (name != "" && name != "message") {
						return "incomplete_stream"
					}
					sentinel = true
				case pending != nil:
					// A second event cannot amend or confirm an error, even
					// if the previous event carried the same response ID.
					return "invalid_response"
				default:
					// Reuse the decoded envelope on hot delta streams. Clear it
					// before decoding to prevent JSON's object merge semantics.
					event = responseEvent{}
					if code := r.event(name, data.Bytes(), &event); code != "" {
						limit := r.result.RateLimit
						if code != "rate_limited" || limit == nil || (limit.ResetAt == nil && limit.RetryAt == nil) {
							return code
						}
						// Timing can defer future calls. Publish it only at a
						// clean EOF, never on a broken or contradictory stream.
						pending, r.result.RateLimit = limit, nil
					}
				}
			} else if name != "" && name != "ping" {
				return "invalid_response"
			}
			name, frameBytes = "", 0
			data.Reset()
			continue
		}
		if frameBytes+len(line) > maxFrameBytes {
			return "truncated"
		}
		frameBytes += len(raw)
		if !utf8.Valid(line) || bytes.ContainsAny(line, "\x00\r") {
			return "invalid_response"
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			if name != "" {
				return "invalid_response"
			}
			name = string(value)
		case "data":
			_, _ = data.Write(value)
			_ = data.WriteByte('\n')
		case "", "id", "retry":
			// SSE comments and transport metadata do not carry output.
		default:
			// Without an explicit stream media type, never silently skip
			// arbitrary lines such as a second, conflicting JSON document.
			if infer || pending != nil {
				return "invalid_response"
			}
		}
	}
	if !seen {
		return "empty_response"
	}
	if pending != nil {
		r.result.RateLimit = pending
		return "rate_limited"
	}
	if !r.completed {
		return "incomplete_stream"
	}
	return ""
}

func (r *responseReader) event(name string, data []byte, e *responseEvent) string {
	if !decodeResponse(data, e) {
		return "invalid_response"
	}
	if e.Type == "" && (name == "" || name == "message") && (e.Error != nil || e.Response.value.Error != nil || e.bareErrorCode()) {
		// A data-only error can terminate a stream, never complete it.
		e.Type = "error"
	} else if e.Type == "" {
		e.Type = responseName(name)
	}
	if e.Type == "" || (name != "" && name != "message" && responseName(name) != e.Type) {
		return "invalid_response"
	}
	if code := r.observe(e); code != "" {
		return code
	}
	if e.Sequence.present {
		// OpenAI numbers every event in order. A duplicate final event may
		// reuse its number, but never splice text across a missing event.
		next, previous := e.Sequence.value, r.sequence.value
		duplicate := r.completed && (e.Type == "response.completed" || e.Type == "response.done") && next == previous
		if r.sequence.present && !duplicate && (next <= previous || next-previous != 1) {
			return "incomplete_stream"
		}
		r.sequence = e.Sequence
	}
	if role := e.Response.value.Role; role != "" && role != "assistant" {
		return "invalid_response"
	}
	if code := r.failure(e, "sse", data); code != "" {
		return code
	}
	switch e.Type {
	case "response.created":
		if r.created || len(r.output.items) != 0 || len(r.output.hidden) != 0 {
			return "invalid_response"
		}
		r.created = true
	case "response.completed", "response.done":
		return r.complete(e)
	}
	if r.completed {
		return "invalid_response"
	}
	// Creation/in-progress snapshots can identify hidden output items
	// before the first delta. Respect that evidence when assigning roles.
	for _, fields := range []*responseFields{&e.responseFields, &e.Response.value} {
		if fields.Output != nil && len(fields.Output) < len(r.output.items) {
			return "invalid_response"
		}
		for i := range fields.Output {
			if code := r.output.mergeItem(uint32(i), &fields.Output[i], false); code != "" {
				return code
			}
		}
	}
	switch e.Type {
	case "response.output_text.delta", "response.output_text.done",
		"response.output_item.added", "response.output_item.done",
		"response.content_part.added", "response.content_part.done":
		return r.output.event(e)
	}
	return r.output.hiddenEvent(e)
}

func (r *responseReader) complete(e *responseEvent) string {
	if e.Item != nil || e.Part != nil || e.Delta.present || e.Text.value != nil {
		return "invalid_response"
	}
	var confirmed bool
	for _, fields := range []*responseFields{&e.responseFields, &e.Response.value} {
		if fields.Role != "" && fields.Role != "assistant" {
			return "invalid_response"
		}
		if fields.Status.present {
			if fields.Status.value != "completed" {
				return "incomplete_stream"
			}
			confirmed = true
		}
		if fields.Output != nil {
			if code := r.output.snapshot(fields.Output); code != "" {
				return code
			}
		}
	}
	// "done" alone is ambiguous. "response.completed" explicitly confirms
	// success even if a compatible server omits its redundant status field.
	if !confirmed && e.Type != "response.completed" {
		return "incomplete_stream"
	}
	r.completed, r.output.frozen = true, true
	return ""
}
