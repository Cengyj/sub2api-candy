//go:build unit || integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorReadCustomRecoveryProgress(t *testing.T) {
	for _, mode := range []string{"after_2_passes", "after_4_passes", "after_100_passes"} {
		t.Run(mode, func(t *testing.T) {
			j := continuousEvidenceJob(1, "pause", 1, true)
			j.Config.RecoveryMode = mode
			r := continuousReportFor(j, true)
			e, valid, reason := advanceContinuous(continuousChain{}, j, 1, 2, r.UpdatedAt, r)
			require.True(t, valid)
			require.Equal(t, "collecting", reason)
			data, err := json.Marshal(monitorReadProof{
				Continuous: e, AdminID: j.AdminID, Origin: j.Origin, FinishedAt: r.UpdatedAt, RunID: j.ID,
				ReportID: j.ReportID, ScheduledFor: j.ScheduledFor, FirstScheduledFor: j.ScheduledFor,
				Decision: e.Decision, Streak: e.Streak, Sequence: j.Sequence, Config: j.Config, Version: j.Version,
				Mode: j.RunMode, Upstream: j.UpstreamModel, AccountGen: 1, GroupGen: 2,
				ActionID: j.ActionID, RemovedAt: j.ScheduledFor.Add(-time.Second),
			})
			require.NoError(t, err)
			until := e.ExpiresAt.Add(time.Hour)
			action := candy.MonitorAction{
				ID: j.ActionID, PolicyID: j.PolicyID, AccountID: j.AccountID, GroupID: j.GroupID,
				ControlKind: j.Config.FailureAction, RecoveryMode: mode, State: "removed", Sync: "synced",
				Decision: e.Decision, Streak: e.Streak, RetestUntil: &until, AutoRestoreUntil: &until,
			}
			got := action
			reviewMonitorRetest(&got, data, r.UpdatedAt, true)
			require.Equal(t, 1, got.Streak)
			require.Equal(t, &e.ExpiresAt, got.StreakExpiresAt)
			require.False(t, got.CanRestore)

			// A live result may no longer be counted after a grant expires,
			// or when the action and this immutable revision disagree.
			for _, mismatch := range []string{"", "manual", "three_passes", "after_5_passes", "after_02_passes"} {
				got = action
				got.RecoveryMode = mismatch
				reviewMonitorRetest(&got, data, r.UpdatedAt, true)
				require.Zero(t, got.Streak, mismatch)
				require.Nil(t, got.StreakExpiresAt, mismatch)
			}
			got = action
			reviewMonitorRetest(&got, data, e.ExpiresAt, true)
			require.Zero(t, got.Streak)
			require.Nil(t, got.StreakExpiresAt)
			got = action
			got.AutoRestoreUntil = &r.UpdatedAt
			reviewMonitorRetest(&got, data, r.UpdatedAt, true)
			require.Zero(t, got.Streak)
			require.Nil(t, got.StreakExpiresAt)
		})
	}
}
