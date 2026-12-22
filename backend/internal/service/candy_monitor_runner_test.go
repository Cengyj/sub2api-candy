//go:build unit

package service

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

type scopedCandySlots struct {
	*evaluationSlots
	limit int
}

func (s *scopedCandySlots) AcquireCandyMonitorSlot(_ context.Context, id int64, limit int) (*AcquireResult, error) {
	s.limit = limit
	s.calls.Add(1)
	return &AcquireResult{Acquired: id == 13 && limit >= 2, ReleaseFunc: func() { s.releases.Add(1) }}, nil
}

type scopedMonitorStore struct {
	*evaluationStore
	armed, called, finished bool
}

func (s *scopedMonitorStore) ArmDispatch(ctx context.Context, key candy.Key, n int) error {
	c := CandyMonitorDispatchCapacity(ctx)
	s.armed = candy.MonitorRunID(ctx) == 7 && CandyMonitorToken(ctx) == "worker" && c.Allowed && c.UpstreamModel == "gpt-5.5"
	return s.evaluationStore.ArmDispatch(ctx, key, n)
}
func (s *scopedMonitorStore) MarkCalled(ctx context.Context, key candy.Key, n int) error {
	s.called = ctx.Err() == nil && candy.MonitorRunID(ctx) == 7 && CandyMonitorToken(ctx) == "worker"
	return s.evaluationStore.MarkCalled(ctx, key, n)
}
func (s *scopedMonitorStore) Finish(ctx context.Context, key candy.Key, round candy.Round) (*candy.Report, error) {
	s.finished = ctx.Err() == nil && candy.MonitorRunID(ctx) == 7 && CandyMonitorToken(ctx) == "worker"
	return s.evaluationStore.Finish(ctx, key, round)
}

func TestCandyMonitorRoundRequiresPermitAndCheckedSpareSlot(t *testing.T) {
	for _, scenario := range []string{"normal", "missing_token", "missing_held_check", "capacity_lost", "revoked_after_arm", "ordinary_slot_only", "invalid_run", "late_cancel", "watcher"} {
		t.Run(scenario, func(t *testing.T) {
			f := newEvaluationFixture(t)
			slots := &scopedCandySlots{evaluationSlots: f.slots}
			db := &scopedMonitorStore{evaluationStore: f.db}
			f.s.store, f.s.slots = db, slots
			low := 2
			f.accounts.account.LoadFactor = &low
			ctx, cancel := context.WithCancel(candy.WithMonitorRun(t.Context(), 7))
			defer cancel()
			var permitted atomic.Bool
			permitted.Store(true)
			permit := monitorPermit{token: "worker", ready: func(context.Context) bool { return permitted.Load() }, held: func(context.Context) CandyMonitorCapacityResult {
				return CandyMonitorCapacityResult{Allowed: scenario != "capacity_lost", UpstreamModel: "gpt-5.5"}
			}}
			switch scenario {
			case "missing_token":
				permit.token = ""
			case "missing_held_check":
				permit.held = nil
			case "revoked_after_arm":
				f.db.afterArm = func() { permitted.Store(false) }
			case "ordinary_slot_only":
				f.s.slots = f.slots
			case "invalid_run":
				ctx = candy.WithMonitorRun(ctx, 0)
			case "late_cancel":
				f.reply = func(context.Context, string) candy.Observation {
					cancel()
					return candy.Observation{Output: "FINAL_ANSWER: 21"}
				}
			case "watcher":
				f.reply = func(ctx context.Context, _ string) candy.Observation {
					permitted.Store(false)
					<-ctx.Done()
					return candy.Observation{ErrorCode: "interrupted"}
				}
			}
			out, err := f.s.RunRound(context.WithValue(ctx, monitorPermitKey{}, permit), f.key, 1)
			require.NoError(t, err)
			require.Len(t, out.Rounds, 1)
			if scenario != "invalid_run" && scenario != "missing_token" {
				require.True(t, db.finished)
			}
			switch scenario {
			case "normal", "late_cancel", "watcher":
				require.True(t, db.armed)
				require.True(t, db.called)
				require.EqualValues(t, 1, f.calls.Load())
				require.EqualValues(t, 1, f.slots.releases.Load())
				if scenario == "normal" {
					require.Equal(t, "correct", out.Rounds[0].Status)
				} else {
					require.Equal(t, "failed", out.Rounds[0].Status)
				}
			default:
				require.Zero(t, f.calls.Load())
				require.Equal(t, "failed", out.Rounds[0].Status)
			}
			if scenario == "ordinary_slot_only" || scenario == "missing_token" || scenario == "invalid_run" {
				require.Zero(t, slots.calls.Load())
			} else {
				require.Equal(t, 2, slots.limit)
				require.EqualValues(t, 1, slots.releases.Load())
			}
		})
	}
}

type monitorResponseFixture struct {
	CandyMonitorStore
	replay        bool
	writes, reads int
}

func (f *monitorResponseFixture) Replay(context.Context, int64, candy.MonitorCommand) (int64, bool, error) {
	return 35, f.replay, nil
}
func (f *monitorResponseFixture) Apply(context.Context, int64, candy.MonitorCommand, CandyMonitorPlan) (int64, error) {
	f.writes++
	f.replay = true
	return 0, candy.ErrUnavailable
}
func (f *monitorResponseFixture) Read(_ context.Context, _ int64, cmd candy.MonitorCommand) (any, error) {
	f.reads++
	if cmd.Op == "action" {
		return nil, candy.ErrNotFound
	}
	return &candy.MonitorPolicy{ID: cmd.ID}, nil
}
func TestCandyMonitorCommittedOperationReadback(t *testing.T) {
	f := &monitorResponseFixture{}
	s := &CandyMonitorService{store: f}
	cmd := candy.MonitorCommand{Op: "pause", ID: 35, OperationID: "one"}
	for range 2 {
		got, err := s.Execute(t.Context(), 12, cmd)
		require.NoError(t, err)
		require.EqualValues(t, 35, got.(*candy.MonitorPolicy).ID)
	}
	require.Equal(t, 1, f.writes)
	require.Equal(t, 2, f.reads)
	cmd.Op = "take-over"
	got, err := s.Execute(t.Context(), 12, cmd)
	require.NoError(t, err)
	require.Equal(t, &candy.MonitorAction{ID: 35, State: "taken_over", Decision: "none"}, got)
	_, err = s.Execute(candy.WithMonitorRun(t.Context(), 77), 12, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
	_, err = s.Execute(t.Context(), 0, cmd)
	require.ErrorIs(t, err, candy.ErrNotFound)
}
