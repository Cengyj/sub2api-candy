package candy

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
)

const maxOutputEntries = 4096

// Cap metadata before allocating a large slice of empty objects. Missing
// output is nil, an explicit empty array is non-nil, null is never an array.
type responseList[T any] []T

func (l *responseList[T]) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() != '[' {
		return errors.New("expected array of output entries")
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	entries := make(responseList[T], 0)
	var zero T
	for d.PeekKind() != ']' {
		if len(entries) >= maxOutputEntries || d.PeekKind() != '{' {
			return errors.New("invalid output entry")
		}
		entries = append(entries, zero)
		if err := json.UnmarshalDecode(d, &entries[len(entries)-1]); err != nil {
			return err
		}
	}
	*l = entries
	_, err := d.ReadToken()
	return err
}

type responseItem struct {
	ID      responseName               `json:"id"`
	Type    string                     `json:"type"`
	Role    responseName               `json:"role"`
	Status  responseField[string]      `json:"status"`
	Content responseList[responsePart] `json:"content"`
}

type responsePart struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
}

// Output positions are protocol indices, not arrival order. Sparse maps avoid
// allocating up to a client-supplied index. Also bound metadata for empty parts.
type responseOutput struct {
	items  map[uint32]*outputItem
	ids    map[responseName]uint32
	hidden map[responseName]string
	parts  int
	size   int
	frozen bool
}

type outputItem struct {
	id, role  responseName
	kind      string
	confirmed bool
	parts     map[uint32]*outputPart
	closed    bool
}

type outputPart struct {
	kind         string
	text         strings.Builder
	seen, closed bool
}

// Bind both directions. An item cannot change ID, position, kind or role.
// A typed output_text delta is an assistant message unless other metadata
// contradicts that interpretation, in which case the entire turn fails.
func (o *responseOutput) bind(index uint32, id responseName, kind string, role responseName) *outputItem {
	if index >= maxOutputEntries || kind == "" || len(id) > 256 {
		return nil
	}
	if hidden, ok := o.hidden[id]; ok && hidden != kind {
		return nil
	}
	if i, ok := o.ids[id]; ok && index != i {
		return nil
	}
	if o.items == nil {
		o.items = make(map[uint32]*outputItem)
		o.ids = make(map[responseName]uint32)
	}
	item := o.items[index]
	if item == nil {
		if o.frozen || len(o.items) >= maxOutputEntries {
			return nil
		}
		item = &outputItem{kind: kind, role: role}
		o.items[index] = item
	}
	if item.kind != kind || item.role != role || (id != "" && item.id != "" && id != item.id) {
		return nil
	}
	if id != "" && item.id == "" {
		item.id = id
		o.ids[id] = index
	}
	return item
}

// Hidden events without item coordinates carry no ownership evidence. A
// known position or ID, however, cannot be reused for an assistant message.
func (o *responseOutput) hiddenEvent(e *responseEvent) string {
	name, ok := strings.CutPrefix(string(e.Type), "response.")
	if !ok {
		return ""
	}
	kind, _, _ := strings.Cut(name, ".")
	switch {
	case kind == "reasoning" || strings.HasPrefix(kind, "reasoning_"):
		kind = "reasoning"
	case strings.HasSuffix(kind, "_call_arguments"):
		kind = strings.TrimSuffix(kind, "_arguments")
	case kind == "custom_tool_call_input":
		kind = "custom_tool_call"
	case kind == "code_interpreter_call_code":
		kind = "code_interpreter_call"
	case strings.HasSuffix(kind, "_call"):
	default:
		return ""
	}
	id := e.ItemID
	if e.Item != nil && e.Item.ID != "" {
		if id != "" && id != e.Item.ID {
			return "invalid_response"
		}
		id = e.Item.ID
	}
	if e.OutputIndex.present {
		if o.bind(e.OutputIndex.value, id, kind, "") == nil {
			return "invalid_response"
		}
	} else if id != "" {
		if idx, bound := o.ids[id]; bound {
			if o.bind(idx, id, kind, "") == nil {
				return "invalid_response"
			}
			return ""
		}
		if o.hidden == nil {
			o.hidden = make(map[responseName]string)
		}
		if known, exists := o.hidden[id]; (exists && known != kind) || (!exists && len(o.hidden) >= maxOutputEntries) || len(id) > 256 {
			return "invalid_response"
		}
		o.hidden[id] = kind
	}
	return ""
}

type partStage int

const (
	partAdded partStage = iota
	partDelta
	partDone
)

// A done event, item or complete snapshot supplies the entire segment. Compare
// to the delta builder without copying its prefix or counting the text twice.
func (o *responseOutput) mergePart(item *outputItem, index uint32, part responsePart, stage partStage) string {
	if item == nil || index >= maxOutputEntries || part.Type == "" {
		return "invalid_response"
	}
	if item.parts == nil {
		item.parts = make(map[uint32]*outputPart)
	}
	p := item.parts[index]
	if p == nil {
		if item.closed || o.frozen || o.parts >= maxOutputEntries {
			return "invalid_response"
		}
		p = &outputPart{kind: part.Type}
		item.parts[index] = p
		o.parts++
	}
	if p.kind != part.Type || ((p.closed || item.closed) && stage != partDone) {
		return "invalid_response"
	}
	if part.Type != "output_text" {
		return ""
	}
	if stage == partAdded {
		if p.seen || (part.Text != nil && *part.Text != "") {
			return "invalid_response"
		}
		return ""
	}
	if part.Text == nil || (stage == partDone && *part.Text == "") || (o.frozen && !p.seen) {
		return "invalid_response"
	}
	if stage == partDone && p.seen {
		if p.text.String() != *part.Text {
			return "invalid_response"
		}
	} else {
		if o.size+len(*part.Text) > maxOutputBytes {
			return "truncated"
		}
		o.size += len(*part.Text)
		_, _ = p.text.WriteString(*part.Text)
	}
	p.seen, p.closed = true, stage == partDone
	return ""
}

func (o *responseOutput) mergeItem(index uint32, wire *responseItem, done bool) string {
	item := o.bind(index, wire.ID, wire.Type, wire.Role)
	if item == nil {
		return "invalid_response"
	}
	if item.kind != "message" || item.role != "assistant" {
		return ""
	}
	item.confirmed = true
	stage := partAdded
	if done {
		stage = partDone
		if wire.Status.present && wire.Status.value != "completed" {
			return "truncated"
		}
	} else if item.closed || len(wire.Content) < len(item.parts) || (wire.Status.present && wire.Status.value != "in_progress") {
		return "invalid_response"
	}
	for i, part := range wire.Content {
		if code := o.mergePart(item, uint32(i), part, stage); code != "" {
			return code
		}
	}
	if done {
		if len(item.parts) != len(wire.Content) {
			return "invalid_response" // A previous segment vanished from the item.
		}
		item.closed = true
	}
	return ""
}

func (o *responseOutput) event(e *responseEvent) string {
	index := e.OutputIndex.value
	id := e.ItemID
	if e.Item != nil {
		if e.Item.ID != "" {
			if id != "" && id != e.Item.ID {
				return "invalid_response"
			}
			id = e.Item.ID
		}
		if e.Role != "" && e.Role != e.Item.Role {
			return "invalid_response"
		}
	}
	// Single-item compatible streams can omit indices. Resolve known IDs
	// first, otherwise the implicit first position is the only safe fallback.
	if !e.OutputIndex.present {
		var known bool
		index, known = o.ids[id]
		if !known && (len(o.items) > 1 || (len(o.items) == 1 && o.items[0] == nil)) {
			return "invalid_response"
		}
	}
	if (e.Delta.present && e.Type != "response.output_text.delta") || (e.Text.value != nil && e.Type != "response.output_text.done") {
		return "invalid_response"
	}
	if e.Type == "response.output_item.added" || e.Type == "response.output_item.done" {
		if e.Item == nil || e.Part != nil {
			return "invalid_response"
		}
		e.Item.ID = id
		return o.mergeItem(index, e.Item, e.Type == "response.output_item.done")
	}
	generic := e.Type == "response.content_part.added" || e.Type == "response.content_part.done"
	if generic {
		// A generic part can belong to a known tool, reasoning or user
		// item. Never infer assistant ownership for such a part.
		if known := o.items[index]; known != nil && (known.kind != "message" || known.role != "assistant") {
			if o.bind(index, id, known.kind, known.role) == nil {
				return "invalid_response"
			}
			return ""
		}
	} else if e.Part != nil {
		return "invalid_response" // Text events cannot assert a second content part.
	}
	if (e.Role != "" && e.Role != "assistant") ||
		(e.Item != nil && (e.Item.Type != "message" || e.Item.Role != "assistant")) {
		return "invalid_response"
	}
	if e.Item != nil && e.Item.Status.present && e.Item.Status.value != "completed" && e.Item.Status.value != "in_progress" {
		return "truncated"
	}
	item := o.bind(index, id, "message", "assistant")
	if item == nil {
		return "invalid_response"
	}
	if !generic || e.Role == "assistant" || e.Item != nil {
		item.confirmed = true
	}
	if !e.ContentIndex.present && (len(item.parts) > 1 || (len(item.parts) == 1 && item.parts[0] == nil)) {
		return "invalid_response"
	}
	part := e.ContentIndex.value
	var wire responsePart
	stage := partDone
	switch e.Type {
	case "response.output_text.delta":
		if !e.Delta.present {
			return "invalid_response"
		}
		wire, stage = responsePart{Type: "output_text", Text: &e.Delta.value}, partDelta
	case "response.output_text.done":
		wire = responsePart{Type: "output_text", Text: e.Text.value}
	case "response.content_part.added", "response.content_part.done":
		if e.Part == nil {
			return "invalid_response"
		}
		wire = *e.Part
		if e.Type == "response.content_part.added" {
			stage = partAdded
		}
	default:
		return "invalid_response"
	}
	if code := o.mergePart(item, part, wire, stage); code != "" {
		return code
	}
	// Some compatible events include their parent item. It must describe
	// the same observed segments, never a separate source of fallback text.
	if e.Item != nil && e.Item.Content != nil {
		if len(e.Item.Content) != len(item.parts) {
			return "invalid_response"
		}
		for i, content := range e.Item.Content {
			p := item.parts[uint32(i)]
			if p == nil || p.kind != content.Type || (p.kind == "output_text" && (content.Text == nil || p.text.String() != *content.Text)) {
				return "invalid_response"
			}
		}
	}
	return ""
}

func (o *responseOutput) snapshot(items []responseItem) string {
	for i := range items {
		if code := o.mergeItem(uint32(i), &items[i], true); code != "" {
			return code
		}
	}
	if len(items) != len(o.items) {
		return "invalid_response" // Includes an explicit [] contradicting earlier text.
	}
	o.frozen = true
	return ""
}

func (o *responseOutput) text() (string, string) {
	var out strings.Builder
	out.Grow(o.size)
	// Every zero-based position must be accounted for. Sorting the keys
	// alone would join fragments on either side of a dropped item or part.
	for i := range len(o.items) {
		item := o.items[uint32(i)]
		if item == nil {
			return "", "incomplete_stream"
		}
		if item.kind != "message" || item.role != "assistant" {
			continue
		}
		if !item.confirmed || len(item.parts) == 0 {
			return "", "invalid_response"
		}
		for j := range len(item.parts) {
			part := item.parts[uint32(j)]
			if part == nil {
				return "", "incomplete_stream"
			}
			if part.kind == "output_text" && (!part.seen || part.text.Len() == 0) {
				return "", "incomplete_stream"
			}
			_, _ = out.WriteString(part.text.String())
		}
	}
	return out.String(), ""
}
