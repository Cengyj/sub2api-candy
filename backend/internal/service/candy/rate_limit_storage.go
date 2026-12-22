package candy

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// SetRateLimit binds an optional diagnosis to an observed upstream refusal.
// Keep the original error and counters even when no detail can be verified.
func (r *Round) SetRateLimit(detail *RateLimit) {
	r.RateLimit = nil
	if r.Status == "failed" && r.Called && !r.DispatchUncertain && r.ErrorCode == "rate_limited" && detail.Valid() {
		r.RateLimit = detail
	}
}

// DecodeRateLimit is shared by the report and monitor readers. A damaged
// optional field must never make an otherwise readable report unavailable.
func DecodeRateLimit(data []byte) *RateLimit {
	// The longest supported payload has two windows and four UTC timestamps.
	if len(data) > 1024 || jsontext.Value(data).Kind() != '{' {
		return nil
	}
	var detail RateLimit
	if json.Unmarshal(data, &detail, json.RejectUnknownMembers(true)) != nil || !detail.Valid() {
		return nil
	}
	// JSONB changes whitespace and field order. Compare canonical objects to
	// reject explicit nulls and noncanonical timestamps lost during decoding.
	encoded, err := json.Marshal(&detail)
	stored, expected := jsontext.Value(data).Clone(), jsontext.Value(encoded)
	if err != nil || stored.Canonicalize() != nil || expected.Canonicalize() != nil || !bytes.Equal(stored, expected) {
		return nil
	}
	return &detail
}
