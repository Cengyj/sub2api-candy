//go:build unit

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyLimitPhaseAndScope(t *testing.T) {
	due := time.Date(2026, 12, 22, 9, 20, 15, 345678000, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		steps  int
	}{
		{-time.Second, 0}, {0, 0}, {time.Microsecond, 1}, {120 * time.Second, 1},
		{120*time.Second + time.Microsecond, 2}, {7 * 24 * time.Hour, 5040},
	} {
		require.Equal(t, due.Add(time.Duration(tc.steps)*120*time.Second), candyLimitTick(due, due.Add(tc.offset), 120))
	}
	for _, retest := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			change func(*service.CandyMonitorJob, *candy.Report, *candy.MonitorResult)
		}{
			{"valid", nil},
			{"peer owner", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) { r.AdminID++ }},
			{"other report", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) { r.ID = "" }},
			{"mapping", func(j *service.CandyMonitorJob, _ *candy.Report, _ *candy.MonitorResult) { j.UpstreamModel = "other" }},
			{"mismatched echo", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) {
				r.Rounds[0].Model = "untrusted"
			}},
			{"effort", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) { r.Rounds[0].Effort = "max" }},
			{"cancelled", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) { r.Status = "cancelled" }},
			{"once", func(j *service.CandyMonitorJob, _ *candy.Report, _ *candy.MonitorResult) { j.Origin = "once" }},
			{"uncertain", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) {
				r.Rounds[0].DispatchUncertain = true
			}},
			{"local rejection", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) { r.Rounds[0].Called = false }},
			{"unknown", func(_ *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) {
				r.Rounds[0].RateLimit.Kind = "unknown"
			}},
			{"invalid stats", func(_ *service.CandyMonitorJob, _ *candy.Report, m *candy.MonitorResult) { m.Incorrect = 1 }},
			{"not rate", func(_ *service.CandyMonitorJob, _ *candy.Report, m *candy.MonitorResult) { m.Reason = "timeout" }},
			{"before next", func(j *service.CandyMonitorJob, r *candy.Report, _ *candy.MonitorResult) {
				at := j.ScheduledFor.Add(time.Minute)
				r.Rounds[0].RateLimit.ResetAt = &at
			}},
		} {
			j := continuousEvidenceJob(1, "pause", 2, retest)
			r := continuousReportFor(j, false)
			until := j.ScheduledFor.Add(5 * time.Minute)
			q := &r.Rounds[0]
			q.Status, q.Answer, q.Output, q.ErrorCode = "failed", nil, "", "rate_limited"
			q.SetRateLimit(&candy.RateLimit{Kind: "requests", Source: "http_429", ResetAt: &until})
			r.Summarize()
			result := monitorResult(r)
			result.RunID, result.Status, result.Reason = j.ID, "failed", "rate_limited"
			attachMonitorLimit(result, r)
			require.NotNil(t, result.RateLimit)
			if tc.change != nil {
				tc.change(&j, r, result)
			}
			at := continuousLimitUntil(j, r, result, r.UpdatedAt)
			if tc.change == nil {
				require.Equal(t, &until, at)
			} else {
				require.Nil(t, at, tc.name)
			}
		}
	}
}

func TestCandyLimitReadOnlyProjection(t *testing.T) {
	r := candy.MonitorResult{RunID: 6, ReportID: "example", Status: "failed", Reason: "rate_limited",
		Calls: 1, Planned: 1, Failed: 1, RateLimit: &candy.RateLimit{Kind: "quota", Source: "sse"}}
	body, err := json.Marshal(r)
	require.NoError(t, err)
	for _, tc := range []struct {
		id             int64
		report, reason string
		accepted       bool
	}{
		{6, "example", "rate_limited", true}, {6, "different", "rate_limited", false}, {7, "example", "rate_limited", false},
		{6, "", "rate_limited", false}, {6, "example", "timeout", false},
	} {
		res, err := scanMonitorResult(body, tc.id, tc.report, tc.reason)
		require.NoError(t, err)
		require.Equal(t, tc.accepted, res.RateLimit != nil)
	}
	for _, extra := range []string{`{"kind":"rate","source":"sse","trace":"private"}`, `"private"`, `{"kind":"window","windows":[{}]}`} {
		invalid := []byte(`{"status":"failed","reason":"rate_limited","calls":1,"planned":1,"failed":1,"run_id":6,"report_id":"example","rate_limit":` + extra + `}`)
		res, err := scanMonitorResult(invalid, 6, "example", "rate_limited")
		require.NoError(t, err)
		require.Nil(t, res.RateLimit)
		require.Equal(t, 1, res.Failed)
	}
}
