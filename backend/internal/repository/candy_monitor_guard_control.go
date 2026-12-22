package repository

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/lib/pq"
)

// A nil array means both this process and its committed registration have
// the same filter. A rejected heartbeat can advance only the local epoch,
// so neither epoch on its own is enough to suppress publication.
func publishCandyControls(ctx context.Context, tx *sql.Tx, instance service.CandyGuardInstance) (int64, pq.Int64Array, bool, error) {
	var epoch int64
	var ids, affected pq.Int64Array
	var due bool
	err := tx.QueryRowContext(ctx, `
        SELECT version,
               CASE WHEN version=$2 AND EXISTS (
                   SELECT 1 FROM candy_monitor_guard_instances i
                    WHERE instance_id=$1 AND i.control_epoch=e.version
               ) THEN NULL ELSE ARRAY(
                   SELECT account_id FROM candy_monitor_control_accounts ORDER BY account_id
               ) END,
               CASE WHEN version<>$2 THEN ARRAY(
                   SELECT DISTINCT unnest(affected) FROM candy_monitor_control_accounts
                    WHERE revision>$2 ORDER BY 1
               ) END,
               CASE WHEN version>0 THEN EXISTS (
                   SELECT 1 FROM candy_monitor_control_sync WHERE confirmed_at IS NULL
                      AND due_at<=statement_timestamp()
                      AND (lease_until IS NULL OR lease_until<=statement_timestamp())
               ) ELSE FALSE END
          FROM candy_monitor_control_epoch e WHERE singleton`, instance.ID, instance.ControlEpoch).
		Scan(&epoch, &ids, &affected, &due)
	if err != nil {
		return 0, nil, false, err
	}
	if instance.PublishControls == nil {
		if epoch != 0 || len(ids) != 0 {
			return 0, nil, false, candy.ErrConflict
		}
	} else if ids != nil && !instance.PublishControls(epoch, ids, affected) {
		return 0, nil, false, candy.ErrConflict
	}
	return epoch, ids, due, nil
}

// Both applying and undoing a control require every live replica to have
// published the account locally. Static guarded groups are independent.
func RequireCandyControlTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	if tx == nil || accountID <= 0 {
		return candy.ErrConflict
	}
	if err := lockCandyGuardFleet(ctx, tx, true); err != nil {
		return err
	}
	var ready bool
	err := tx.QueryRowContext(ctx, candyCompatibleFleet+`
        SELECT EXISTS (SELECT 1 FROM compatible)
           AND EXISTS (SELECT 1 FROM candy_monitor_control_accounts WHERE account_id=$3)
           AND NOT EXISTS (SELECT 1 FROM live WHERE ($3=ANY(control_ids)) IS NOT TRUE)`,
		service.RequestIDPrefix(), candyGuardProtocol, accountID).Scan(&ready)
	if err != nil {
		return err
	}
	if !ready {
		return candy.ErrConflict
	}
	return nil
}

func (s *candyMonitorGuardStore) AdmitControlAccount(ctx context.Context, groupID, accountID int64, stale bool) error {
	allowed, err := s.admission(ctx, func(ctx context.Context, conn *sql.Conn) (bool, error) {
		if stale {
			// Keep this read independent of heartbeat and action tables. A
			// stalled renewal must not block unrelated accounts or groups.
			var controlled, guarded bool
			err := conn.QueryRowContext(ctx, `
                SELECT EXISTS (SELECT 1 FROM candy_monitor_control_accounts WHERE account_id=$1),
                       EXISTS (SELECT 1 FROM candy_monitor_guard_history WHERE group_id=$2)`,
				accountID, groupID).Scan(&controlled, &guarded)
			if err != nil || guarded || !controlled {
				return err == nil && !guarded, err
			}
		}
		err := checkCandyControlAccount(ctx, conn, groupID, accountID, stale)
		return err == nil, err
	})
	if !allowed && err == nil {
		return candy.ErrConflict
	}
	return err
}

// A pause applies across all groups, including the shared and ungrouped
// pools. Group-isolated routing always checks historical move endpoints.
// Lock the account before fetching move_ids in a new READ COMMITTED snapshot.
// Otherwise a reader waiting for the first move could miss both endpoints.
func checkCandyControlAccount(ctx context.Context, conn *sql.Conn, groupID, accountID int64, stale bool) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	account := service.Account{Status: service.StatusActive, Schedulable: true, Platform: service.PlatformOpenAI}
	var extra []byte
	err = tx.QueryRowContext(ctx, `
        SELECT a.type,a.extra FROM accounts a
         WHERE a.id=$1 AND a.deleted_at IS NULL AND a.status='active' AND a.schedulable
           AND a.platform='openai'
           AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>clock_timestamp())
           AND (a.overload_until IS NULL OR a.overload_until<=clock_timestamp())
           AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at<=clock_timestamp())
           AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until<=clock_timestamp())
         FOR SHARE OF a`, accountID).Scan(&account.Type, &extra)
	if err != nil {
		return err
	}
	if (len(extra) > 0 && json.Unmarshal(extra, &account.Extra) != nil) || !account.IsSchedulable() {
		return candy.ErrConflict
	}
	if groupID > 0 {
		endpoint, err := candyControlBindingRequired(ctx, tx, accountID, groupID, stale)
		if err != nil {
			return err
		}
		if endpoint {
			var privacy bool
			err = tx.QueryRowContext(ctx, `
                SELECT g.require_privacy_set FROM account_groups b JOIN groups g ON g.id=b.group_id
                 WHERE b.account_id=$1 AND g.id=$2 AND g.deleted_at IS NULL
                   AND g.status='active' AND g.platform='openai'
                   AND (NOT g.require_oauth_only OR $3<>'apikey')
                 FOR SHARE OF g,b`, accountID, groupID, account.Type).Scan(&privacy)
			if err != nil {
				return err
			}
			if privacy && !account.IsPrivacySet() {
				return candy.ErrConflict
			}
		}
	}
	return tx.Commit()
}

func candyControlBindingRequired(ctx context.Context, tx *sql.Tx, accountID, groupID int64, stale bool) (bool, error) {
	var required bool
	if stale {
		// A disconnected process cannot assume its shared-pool configuration
		// is still current. Keep this path independent of heartbeat locks.
		err := tx.QueryRowContext(ctx, `
            SELECT $2=ANY(move_ids) FROM candy_monitor_control_accounts WHERE account_id=$1`,
			accountID, groupID).Scan(&required)
		return required, err
	}
	// A restored or relinquished move no longer restricts a shared pool.
	// An open move still protects both of its endpoints after a mode switch.
	// Only the live local registration can opt in to this exception.
	err := tx.QueryRowContext(ctx, `
        SELECT $2=ANY(c.move_ids) AND (
            NOT EXISTS (
                SELECT 1 FROM candy_monitor_guard_instances i
                 WHERE i.instance_id=$3 AND i.protocol=$4 AND i.run_mode='simple_shared'
                   AND i.expires_at>clock_timestamp() AND c.account_id=ANY(i.control_ids)
            ) OR EXISTS (
                SELECT 1 FROM candy_monitor_actions x
                 WHERE x.account_id=c.account_id AND x.control_kind='move'
                   AND x.state IN ('removed','conflict')
                   AND (x.group_id=$2 OR x.target_group_id=$2)
            )
        ) FROM candy_monitor_control_accounts c WHERE c.account_id=$1`,
		accountID, groupID, service.RequestIDPrefix(), candyGuardProtocol).Scan(&required)
	return required, err
}
