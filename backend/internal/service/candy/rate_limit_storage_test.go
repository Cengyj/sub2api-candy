//go:build unit

package candy

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDecodeRateLimit(t *testing.T) {
	// JSONB reorders object keys. Old reports must still show these times
	// after the reset, without changing the input buffer.
	const stored = `{"retry_at":"2024-01-01T01:00:05Z", "source": "http_429", "kind":"window",
		"windows":[{"minutes":300,"reset_at":"2024-01-01T02:00:00Z"},
		{"reset_at":"2024-01-03T00:00:00Z","minutes":10080}], "reset_at":"2024-01-03T00:00:00Z"}`
	raw := []byte(stored)
	got := DecodeRateLimit(raw)
	require.Equal(t, stored, string(raw))
	require.NotNil(t, got)
	require.Len(t, got.Windows, 2)
	require.Equal(t, got.Windows[1].ResetAt, got.ResetAt)
	require.NotNil(t, got.RetryAt)
	require.Equal(t, time.Date(2024, 1, 1, 1, 0, 5, 0, time.UTC), *got.RetryAt)
	for _, malformed := range []string{
		"", "null", "{}", "[]", `"rate"`,
		`{"source":"sse","kind":"unexpected"}`,
		`{"source":"sse","kind":"rate","kind":"quota"}`,
		`{"source":"http_429","kind":"rate","message":"private"}`,
		`{"source":"json","kind":"rate","retry_at":null}`,
		`{"source":"json","kind":"rate","windows":null}`,
		`{"source":"json","kind":"usage","reset_at":"2024-01-01T00:00:00.000Z"}`,
		`{"source":"sse","kind":"requests","reset_at":"2024-01-01T00:00:00+00:00"}`,
		`{"source":"json","kind":"rate","retry_at":"invalid"}`,
		`{"source":"http_429","kind":"window","windows":[{"minutes":300,"raw":"private"}]}`,
		`{"source":"json","kind":"rate"}` + strings.Repeat(" ", 1024),
	} {
		require.Nil(t, DecodeRateLimit([]byte(malformed)), malformed)
	}
}
