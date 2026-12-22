//go:build unit

package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// PostgreSQL can be unreachable while the TCP connection remains established.
// Simulate a driver that cannot return until the server handles its cancel.
type candyPausedDB struct {
	started chan context.Context
	resume  chan struct{}
	count   atomic.Int32
}

type candyPausedConn struct {
	*candyPausedDB
}

type candyPausedTx struct{}

func (*candyPausedDB) Driver() driver.Driver { return nil }
func (d *candyPausedDB) Connect(context.Context) (driver.Conn, error) {
	return &candyPausedConn{d}, nil
}
func (*candyPausedConn) Close() error                        { return nil }
func (*candyPausedConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (*candyPausedConn) Begin() (driver.Tx, error)           { return candyPausedTx{}, nil }
func (c *candyPausedConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.count.Add(1)
	c.started <- ctx
	<-c.resume
	return nil, errors.New("test database offline")
}
func (candyPausedTx) Rollback() error { return nil }
func (candyPausedTx) Commit() error   { return nil }

func TestCandyMonitorAdmissionReturnsBeforeDriverRecovers(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(map[bool]string{true: "guarded", false: "unmanaged"}[managed], func(t *testing.T) {
			d := &candyPausedDB{started: make(chan context.Context, 4), resume: make(chan struct{})}
			db := sql.OpenDB(d)
			db.SetMaxOpenConns(2)
			defer func() { require.NoError(t, db.Close()) }()
			resumed := false
			defer func() {
				if !resumed {
					close(d.resume)
				}
			}()
			store := NewCandyMonitorGuardStore(db)
			check := func(ctx context.Context) error {
				if managed {
					return store.AdmitGuardedAccount(ctx, 9, 1)
				}
				ok, err := store.UnmanagedGuardAllowed(ctx, 9)
				if ok {
					return errors.New("unexpected admission")
				}
				return err
			}
			type privateKey struct{}
			parent := context.WithValue(t.Context(), privateKey{}, "private request")
			ctx, cancel := context.WithTimeout(parent, 150*time.Millisecond)
			defer cancel()
			first := make(chan error, 1)
			go func() { first <- check(ctx) }()
			var query context.Context
			select {
			case query = <-d.started:
			case <-time.After(time.Second):
				t.Fatal("database call not observed")
			}
			if managed {
				cancel()
			}
			select {
			case err := <-first:
				require.ErrorIs(t, err, ctx.Err())
			case <-time.After(time.Second):
				t.Fatal("caller waited for the unresponsive driver after cancellation")
			}
			require.Nil(t, query.Value(privateKey{}))
			require.Error(t, query.Err())
			// One outstanding guard read must leave the other database
			// connection available to ordinary work. No delayed admission.
			next, discard := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer discard()
			require.ErrorIs(t, check(next), context.DeadlineExceeded)
			require.EqualValues(t, 1, d.count.Load())
			close(d.resume)
			resumed = true
			require.Eventually(t, func() bool { return db.Stats().InUse == 0 }, time.Second, time.Millisecond)
			require.Error(t, check(t.Context()))
			require.EqualValues(t, 2, d.count.Load())
		})
	}
}

func TestCandyMonitorAdmissionIsolatesLateResults(t *testing.T) {
	d := &candyPausedDB{}
	db := sql.OpenDB(d)
	defer func() { require.NoError(t, db.Close()) }()
	store := NewCandyMonitorGuardStore(db).(*candyMonitorGuardStore)
	require.Positive(t, cap(store.admissions))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	allow := func(context.Context, *sql.Conn) (bool, error) { return true, nil }
	ok, err := store.admission(ctx, func(context.Context, *sql.Conn) (bool, error) {
		cancel()
		return true, nil
	})
	require.False(t, ok)
	require.ErrorIs(t, err, context.Canceled)
	ok, err = store.admission(t.Context(), func(context.Context, *sql.Conn) (bool, error) {
		panic("private driver message")
	})
	require.False(t, ok)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private driver message")
	ok, err = store.admission(t.Context(), func(context.Context, *sql.Conn) (bool, error) {
		runtime.Goexit()
		return true, nil
	})
	require.False(t, ok)
	require.Error(t, err)
	ok, err = store.admission(t.Context(), allow)
	require.NoError(t, err)
	require.True(t, ok)
	require.Zero(t, len(store.admissions))
}
