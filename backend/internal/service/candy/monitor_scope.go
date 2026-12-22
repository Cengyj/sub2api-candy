package candy

import "context"

type monitorRunKey struct{}

// WithMonitorRun scopes an internal operation to exactly one automatic report.
// It is not a dispatch credential: a new dispatch must also validate the live
// monitor authorization and budget inside the reservation transaction.
func WithMonitorRun(ctx context.Context, id int64) context.Context {
	if id <= 0 {
		// A malformed internal run must never fall back to the manual API.
		id = -1
	}
	return context.WithValue(ctx, monitorRunKey{}, id)
}

// MonitorRunID returns 0 for the default manual scope and -1 for an invalid run.
func MonitorRunID(ctx context.Context) int64 {
	id, _ := ctx.Value(monitorRunKey{}).(int64)
	return id
}

// ManualSummary contains only the current administrator's manual counters.
// A valid mathematical denominator is not automatic monitoring evidence.
type ManualSummary struct {
	LastAttempt *Report `json:"last_attempt"`
	LastValid   *Report `json:"last_valid"`
}
