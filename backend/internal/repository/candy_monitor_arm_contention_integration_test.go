//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorArmContention(t *testing.T) {
	for _, scenario := range []string{"released", "advisory", "still busy", "legacy", "disabled", "revoked", "changed", "expired", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			mode := "continuous"
			if scenario == "legacy" {
				mode = "legacy"
			}
			ctx := t.Context()
			f, j := newCandyHeartbeatFixture(t, mode)
			writer := candyGuardTestTx(t, f.db)
			if scenario == "advisory" {
				// Unlike NOWAIT, an advisory lock miss leaves the transaction
				// usable. Both kinds of contention must release the site lock.
				_, err := writer.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('scoped_admin_account:' || $1::text, 0))", f.account)
				require.NoError(t, err)
			} else {
				_, err := writer.ExecContext(ctx, "SELECT id FROM accounts WHERE id=$1 FOR UPDATE", f.account)
				require.NoError(t, err)
			}
			precheck := func(checkCtx context.Context, retry bool) error {
				t.Helper()
				tx := candyGuardTestTx(t, f.db)
				site, err := monitorSettingsTx(ctx, tx, true)
				require.NoError(t, err)
				job, err := loadCandyMonitorJob(ctx, tx, j.ID, true)
				require.NoError(t, err)
				err = beforeCandyArm(checkCtx, tx, job, site, retry)
				if err == errCandyArmRolledBack {
					require.ErrorIs(t, tx.Rollback(), sql.ErrTxDone)
				} else {
					require.NoError(t, tx.Rollback())
				}
				f.continuousQuery("SELECT state='reserved' FROM candy_monitor_reservations WHERE run_id=$1 AND number=1", j.ID)
				return err
			}
			first := precheck(ctx, false)
			if scenario == "legacy" {
				require.ErrorIs(t, first, errCandyMembershipBusy)
				return
			}
			require.ErrorIs(t, first, errCandyArmRolledBack)
			if scenario == "still busy" {
				require.ErrorIs(t, precheck(ctx, true), errCandyMembershipBusy)
				return
			}
			require.NoError(t, writer.Rollback())
			switch scenario {
			case "released", "advisory":
				f.exec("UPDATE accounts SET updated_at=clock_timestamp(),last_used_at=clock_timestamp() WHERE id=$1", f.account)
				require.NoError(t, precheck(ctx, true))
				return
			case "disabled":
				f.exec("UPDATE candy_monitor_settings SET enabled=false")
			case "revoked":
				f.exec("DELETE FROM settings WHERE id=$1", j.AdminID)
			case "changed":
				f.exec("UPDATE accounts SET schedulable=false WHERE id=$1", f.account)
			case "expired":
				f.exec("UPDATE candy_monitor_runs SET latest_start=scheduled_for WHERE id=$1", j.ID)
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				require.ErrorIs(t, precheck(cancelled, true), context.Canceled)
				return
			}
			require.ErrorIs(t, precheck(ctx, true), candy.ErrCancelled)
		})
	}
}
