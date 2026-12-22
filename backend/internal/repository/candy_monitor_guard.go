package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

type candyMonitorGuardStore struct {
	db         *sql.DB
	admissions chan struct{}
}

func NewCandyMonitorGuardStore(db *sql.DB) service.CandyMonitorGuardStore {
	// Leave capacity for normal queries if the driver stops responding.
	slots := 32
	if n := db.Stats().MaxOpenConnections; n > 0 {
		slots = max(1, n/2)
	}
	return &candyMonitorGuardStore{db: db, admissions: make(chan struct{}, slots)}
}

type candyAdmissionResult struct {
	allowed bool
	err     error
}

// lib/pq can wait for a stalled server even after cancellation. Bound the
// caller's wait across Begin, Scan, Commit and cleanup. Only a read may run
// here. Never retain the original request or publish a late admission.
func (s *candyMonitorGuardStore) admission(ctx context.Context, read func(context.Context, *sql.Conn) (bool, error)) (bool, error) {
	wait, stop := context.WithTimeout(ctx, 750*time.Millisecond)
	defer stop()
	select {
	case s.admissions <- struct{}{}:
	case <-wait.Done():
		return false, wait.Err()
	}
	if err := wait.Err(); err != nil {
		<-s.admissions
		return false, err
	}

	query, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan candyAdmissionResult, 1)
	go func() {
		out := candyAdmissionResult{err: candy.ErrConflict}
		defer func() {
			if recover() != nil {
				out = candyAdmissionResult{err: candy.ErrConflict}
			}
			// Only the driver returning frees a worker, never a caller timeout.
			<-s.admissions
			done <- out
		}()
		// Conn.Close waits for database/sql's asynchronous rollback too.
		conn, err := s.db.Conn(query)
		if err != nil {
			out.err = err
			return
		}
		defer func() { _ = conn.Close() }()
		out.allowed, out.err = read(query, conn)
	}()
	select {
	case <-wait.Done():
		return false, wait.Err()
	case out := <-done:
		if err := wait.Err(); err != nil {
			return false, err
		}
		// Like the registration lease, reject stale results after host
		// sleep even on systems where the monotonic clock pauses.
		if end, ok := wait.Deadline(); ok {
			now := time.Now()
			if !now.Before(end) || now.UnixNano() >= end.UnixNano() {
				return false, context.DeadlineExceeded
			}
		}
		return out.allowed, out.err
	}
}

// A v8 worker could dispatch a locally gated target. Require identical
// dispatch and evidence rules across the active fleet.
const candyGuardProtocol = "candy-admission-v9"

// Serialize fleet changes against the final eligibility check for a mutation.
// This application lock never spans a provider, Redis or network operation.
func lockCandyGuardFleet(ctx context.Context, tx *sql.Tx, shared bool) error {
	stmt := `SELECT pg_advisory_xact_lock(hashtextextended('candy_monitor_guard_instances',0))`
	if shared {
		stmt = `SELECT pg_advisory_xact_lock_shared(hashtextextended('candy_monitor_guard_instances',0))`
	}
	_, err := tx.ExecContext(ctx, stmt)
	return err
}

func (s *candyMonitorGuardStore) RegisterGuard(ctx context.Context, instance service.CandyGuardInstance) error {
	if instance.RunMode == "" {
		instance.RunMode = "standard"
	}
	if instance.ID == "" || instance.GroupIDs == nil {
		return candy.ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockCandyGuardFleet(ctx, tx, false); err != nil {
		return err
	}
	epoch, ids, due, err := publishCandyControls(ctx, tx, instance)
	if err != nil {
		return err
	}
	// A changed environment cannot silently drop an open disposition or a
	// pending reconciliation. In particular an empty configuration cannot
	// start up and accept traffic for an already protected deployment.
	err = candyChanged(tx.ExecContext(ctx, `
        INSERT INTO candy_monitor_guard_instances
            (instance_id,protocol,group_ids,replicas,attested,run_mode,expires_at,control_epoch,control_ids)
        SELECT $1,$2,$3::bigint[],$4,$5,$6,clock_timestamp()+interval '15 seconds',$7,COALESCE($8::bigint[],'{}')
        WHERE NOT EXISTS (
            SELECT 1 FROM candy_monitor_membership_guards WHERE NOT (group_id=ANY($3::bigint[]))
            UNION ALL
            SELECT 1 FROM candy_monitor_guard_sync WHERE synced_at IS NULL AND NOT (group_id=ANY($3::bigint[]))
            UNION ALL
            SELECT 1 FROM candy_monitor_actions WHERE state IN ('removed','conflict')
                AND control_kind='' AND NOT (group_id=ANY($3::bigint[]))
        )
        ON CONFLICT(instance_id) DO UPDATE SET expires_at=EXCLUDED.expires_at,
            control_epoch=EXCLUDED.control_epoch,control_ids=COALESCE($8::bigint[],candy_monitor_guard_instances.control_ids)
        WHERE candy_monitor_guard_instances.protocol=EXCLUDED.protocol
          AND candy_monitor_guard_instances.group_ids=EXCLUDED.group_ids
          AND candy_monitor_guard_instances.run_mode=EXCLUDED.run_mode
          AND candy_monitor_guard_instances.replicas=EXCLUDED.replicas
          AND candy_monitor_guard_instances.attested=EXCLUDED.attested`,
		instance.ID, candyGuardProtocol, pq.Array(instance.GroupIDs), instance.Replicas, instance.Attested, instance.RunMode, epoch, ids))
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_guard_instances WHERE instance_id IN
        (SELECT instance_id FROM candy_monitor_guard_instances
         WHERE expires_at<clock_timestamp()-interval '1 day' ORDER BY expires_at LIMIT 8)`); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if due && instance.ControlSyncDue != nil {
		instance.ControlSyncDue()
	}
	return nil
}

func (s *candyMonitorGuardStore) RemoveGuard(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = lockCandyGuardFleet(ctx, tx, false); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM candy_monitor_guard_instances WHERE instance_id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

type candyGuardQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Automatic observations require compatible processes even without a
// protected group. Check the precise simple-mode pool configuration as well
// as the immutable group list, lease, protocol, replica count and attestation.
const candyCompatibleFleet = `
    WITH live AS MATERIALIZED (
        SELECT * FROM candy_monitor_guard_instances WHERE expires_at>statement_timestamp()
    ), compatible AS (
        SELECT me.* FROM live me
        WHERE me.instance_id=$1 AND me.protocol=$2 AND me.attested
          AND me.replicas>0 AND (SELECT count(*) FROM live)=me.replicas
          AND NOT EXISTS (
               SELECT 1 FROM live i
                WHERE NOT i.attested OR i.protocol<>me.protocol
                   OR i.run_mode<>me.run_mode OR i.replicas<>me.replicas
                   OR i.group_ids<>me.group_ids
          )
    ) `

func candyMonitorFleetReady(ctx context.Context, q candyGuardQuerier) (bool, error) {
	var ready bool
	err := q.QueryRowContext(ctx, candyCompatibleFleet+`SELECT EXISTS (SELECT 1 FROM compatible)`,
		service.RequestIDPrefix(), candyGuardProtocol).Scan(&ready)
	return ready, err
}

func (s *candyMonitorGuardStore) FleetReady(ctx context.Context) (bool, error) {
	return candyMonitorFleetReady(ctx, s.db)
}

func RequireCandyMonitorFleetTx(ctx context.Context, tx *sql.Tx) error {
	if tx == nil {
		return candy.ErrConflict
	}
	if err := lockCandyGuardFleet(ctx, tx, true); err != nil {
		return err
	}
	ok, err := candyMonitorFleetReady(ctx, tx)
	if err != nil {
		return err
	}
	if !ok {
		return candy.ErrConflict
	}
	return nil
}

// For a mutation (revision=0), require no outstanding sync in the source
// group. For a completion, every live process must have observed this exact
// revision. The process making the decision must itself have a fresh lease.
func candyGuardFleetReady(ctx context.Context, q candyGuardQuerier, id string, groupID, actionID, revision int64) (bool, error) {
	var ready bool
	err := q.QueryRowContext(ctx, candyCompatibleFleet+`
        SELECT EXISTS (
            SELECT 1 FROM compatible me
            WHERE me.run_mode='standard' AND cardinality(me.group_ids)>0
              AND ($3::bigint=0 OR $3=ANY(me.group_ids))
              AND ($5::bigint=0 OR NOT EXISTS (
                  SELECT 1 FROM live i WHERE NOT EXISTS (
                      SELECT 1 FROM candy_monitor_guard_acks a
                      WHERE a.instance_id=i.instance_id AND a.action_id=$4 AND a.revision=$5
                  )
              ))
              AND ($5>0 OR $3=0 OR NOT EXISTS (
                  SELECT 1 FROM candy_monitor_guard_sync WHERE group_id=$3 AND synced_at IS NULL
              ))
        )`, id, candyGuardProtocol, groupID, actionID, revision).Scan(&ready)
	return ready, err
}

func (s *candyMonitorGuardStore) GuardReady(ctx context.Context, groupID int64) (bool, error) {
	return candyGuardFleetReady(ctx, s.db, service.RequestIDPrefix(), groupID, 0, 0)
}

func RequireCandyMonitorGuardTx(ctx context.Context, tx *sql.Tx, groupID int64) error {
	if tx == nil || groupID <= 0 {
		return candy.ErrConflict
	}
	if err := lockCandyGuardFleet(ctx, tx, true); err != nil {
		return err
	}
	ok, err := candyGuardFleetReady(ctx, tx, service.RequestIDPrefix(), groupID, 0, 0)
	if err != nil {
		return err
	}
	if !ok {
		return candy.ErrConflict
	}
	return nil
}

// An expired or rejected replica cannot trust its old group list. Migration
// 258 backfills every previously protected group from all four sources. New
// markers commit with registration before any guarded mutation can proceed.
// Read only this durable history so a lock blocking renewal cannot also
// block unrelated groups. The primary read is this attempt's admission.
func (s *candyMonitorGuardStore) UnmanagedGuardAllowed(ctx context.Context, groupID int64) (bool, error) {
	return s.admission(ctx, func(ctx context.Context, conn *sql.Conn) (bool, error) {
		var allowed bool
		err := conn.QueryRowContext(ctx, `
        SELECT NOT EXISTS (
            SELECT 1 FROM candy_monitor_guard_history WHERE group_id=$1
        )`, groupID).Scan(&allowed)
		return allowed, err
	})
}

// FOR SHARE orders the final admission against the precise DELETE/INSERT and
// normal account/group edits. No permission survives for a retry or next turn.
// The current binding and current eligibility are authoritative for users.
// A priority edit or a credential refresh invalidates a monitor decision, but
// armed does not mean removed. changeCandyMembership enforces the generation
// and the exact original fields independently in the mutation transaction.
func (s *candyMonitorGuardStore) AdmitGuardedAccount(ctx context.Context, groupID, accountID int64) error {
	allowed, err := s.admission(ctx, func(ctx context.Context, conn *sql.Conn) (bool, error) {
		err := checkGuardedAccount(ctx, conn, groupID, accountID)
		return err == nil, err
	})
	if !allowed && err == nil {
		return candy.ErrConflict
	}
	return err
}

func checkGuardedAccount(ctx context.Context, conn *sql.Conn, groupID, accountID int64) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	account := service.Account{Status: service.StatusActive, Schedulable: true, Platform: service.PlatformOpenAI}
	var extra []byte
	var privacy bool
	err = tx.QueryRowContext(ctx, `
        SELECT a.type,a.extra,g.require_privacy_set
          FROM accounts a
          JOIN account_groups b ON b.account_id=a.id
          JOIN groups g ON g.id=b.group_id
         WHERE a.id=$1 AND g.id=$2 AND a.deleted_at IS NULL AND g.deleted_at IS NULL
           AND a.status='active' AND g.status='active' AND a.schedulable
           AND a.platform='openai' AND g.platform='openai'
           AND (NOT g.require_oauth_only OR a.type<>'apikey')
           AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>clock_timestamp())
           AND (a.overload_until IS NULL OR a.overload_until<=clock_timestamp())
           AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at<=clock_timestamp())
           AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until<=clock_timestamp())
           AND EXISTS (
               SELECT 1 FROM candy_monitor_guard_instances i
                WHERE i.instance_id=$3 AND i.protocol=$4 AND $2=ANY(i.group_ids) AND i.expires_at>clock_timestamp()
           )
         FOR SHARE OF a,g,b`, accountID, groupID, service.RequestIDPrefix(), candyGuardProtocol).Scan(&account.Type, &extra, &privacy)
	if err != nil {
		return err
	}
	if len(extra) > 0 && json.Unmarshal(extra, &account.Extra) != nil {
		return candy.ErrConflict
	}
	if !account.IsSchedulable() || (privacy && !account.IsPrivacySet()) {
		return candy.ErrConflict
	}
	return tx.Commit()
}
