//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

// The deleted policy is no longer readable. Its operation record is the
// only source of identity on a retry, including after a lost commit reply.
type monitorDeletionStore struct {
	CandyMonitorStore
	admin     int64
	cmd       candy.MonitorCommand
	committed bool
	writes    int
	applyErr  error
}

func (s *monitorDeletionStore) Replay(_ context.Context, admin int64, cmd candy.MonitorCommand) (int64, bool, error) {
	if !s.committed {
		return 0, false, nil
	}
	if s.admin != admin || s.cmd.OperationID != cmd.OperationID || s.cmd.Version != cmd.Version {
		return 0, false, candy.ErrConflict
	}
	return s.cmd.ID, true, nil
}

func (s *monitorDeletionStore) Apply(_ context.Context, admin int64, cmd candy.MonitorCommand, _ CandyMonitorPlan) (int64, error) {
	s.writes++
	if s.applyErr != nil {
		return 0, s.applyErr
	}
	s.admin, s.cmd, s.committed = admin, cmd, true
	return cmd.ID, nil
}

func TestCandyMonitorDeleteReplay(t *testing.T) {
	const maxID = 1<<53 - 1
	cmd := candy.MonitorCommand{Op: "delete", ID: 35, OperationID: "delete-one", Version: maxID - 1}
	want := &candy.MonitorDeletion{ID: 35, Version: maxID, Deleted: true}
	store := &monitorDeletionStore{}
	s := &CandyMonitorService{store: store}
	for range 2 {
		got, err := s.Execute(t.Context(), 12, cmd)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	require.Equal(t, cmd, store.cmd)
	require.Equal(t, int64(12), store.admin)
	require.Equal(t, 1, store.writes)
	for _, change := range []func(*candy.MonitorCommand){
		func(c *candy.MonitorCommand) { c.Version-- },
		// Even a replay record returning the wrong object must not confirm deletion.
		func(c *candy.MonitorCommand) { c.ID++ },
	} {
		other := cmd
		change(&other)
		got, err := s.Execute(t.Context(), 12, other)
		require.ErrorIs(t, err, candy.ErrConflict)
		require.Nil(t, got)
	}
	got, err := s.Execute(t.Context(), 13, cmd)
	require.ErrorIs(t, err, candy.ErrConflict)
	require.Nil(t, got)
	require.Equal(t, 1, store.writes)

	// This fixture commits but returns an unavailable error on the initial write.
	lost := &monitorResponseFixture{}
	s.store = lost
	for range 2 {
		got, err = s.Execute(t.Context(), 12, cmd)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	require.Equal(t, 1, lost.writes)
	require.Zero(t, lost.reads)
}

func TestCandyMonitorDeleteRejectsInvalidOrUncommittedOperations(t *testing.T) {
	cmd := candy.MonitorCommand{Op: "delete", ID: 35, OperationID: "delete-one", Version: 2}
	store := &monitorDeletionStore{}
	s := &CandyMonitorService{store: store}
	for _, change := range []func(*candy.MonitorCommand){
		func(c *candy.MonitorCommand) { c.ID = 0 },
		func(c *candy.MonitorCommand) { c.ID = 1 << 53 },
		func(c *candy.MonitorCommand) { c.Version = 0 },
		func(c *candy.MonitorCommand) { c.Version = 1<<53 - 1 },
		func(c *candy.MonitorCommand) { c.OperationID = "" },
		func(c *candy.MonitorCommand) { c.PreviewID = "stale" },
	} {
		bad := cmd
		change(&bad)
		got, err := s.Execute(t.Context(), 12, bad)
		require.ErrorIs(t, err, candy.ErrInvalid, "%+v", bad)
		require.Nil(t, got)
	}
	require.Zero(t, store.writes)
	for _, cause := range []error{candy.ErrPolicyInUse, candy.ErrNotFound, candy.ErrConflict, candy.ErrUnavailable} {
		store.applyErr = cause
		got, err := s.Execute(t.Context(), 12, cmd)
		require.ErrorIs(t, err, cause)
		require.Nil(t, got)
	}
	require.Equal(t, 4, store.writes)
	require.False(t, store.committed)
}
