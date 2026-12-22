//go:build integration

package repository

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorDispatchPool(t *testing.T) {
	f := newCandyWorkerFixture(t)
	job := f.claim()
	// Account and group IDs may overlap. Deliberately give membership
	// generations and configuration generations different values.
	f.exec(`UPDATE candy_monitor_membership_versions SET config_generation=8;
		INSERT INTO candy_monitor_membership_versions(kind,object_id,generation,config_generation)
		VALUES ('account',11,0,9), ('group',11,4,6);
		CREATE TABLE attempts (id serial, attempt text);
		CREATE FUNCTION note_init() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO attempts(attempt) VALUES (NEW.kind || NEW.object_id || ':' || current_setting('lock_timeout'));
			IF NEW.object_id=13 THEN NEW.generation:=3; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER note_init BEFORE INSERT ON candy_monitor_membership_versions
			FOR EACH ROW EXECUTE FUNCTION note_init()`)
	legacy := func() service.CandyMonitorCapacityResult {
		c := f.check().Capacity
		c.AccountIDs, c.GroupIDs = []int64{11, f.account}, []int64{11, workerGroup}
		c.AccountGenerations[11], c.GroupGenerations[11] = 0, 4
		return c
	}
	check := func(t *testing.T, tx *sql.Tx, j service.CandyMonitorJob, c service.CandyMonitorCapacityResult, held bool, want string) {
		t.Helper()
		why, err := checkCandyDispatchPool(t.Context(), tx, j, c, held)
		require.NoError(t, err)
		require.Equal(t, want, why)
	}
	t.Run("existing versions and held pool", func(t *testing.T) {
		tx := candyGuardTestTx(t, f.db)
		c := f.check().Capacity
		check(t, tx, job, c, true, "")
		check(t, tx, job, legacy(), true, "membership_changed")
		check(t, tx, job, legacy(), false, "")
		c.CheckedAt = f.now().Add(-time.Minute)
		check(t, tx, job, c, true, "capacity_unverified")
		c = legacy()
		c.GroupGenerations[11] = 6
		check(t, tx, job, c, false, "membership_changed")
		c = legacy()
		c.AccountIDs = []int64{f.account, 11}
		check(t, tx, job, c, false, "capacity_unverified")
		var count int
		require.NoError(t, tx.QueryRowContext(t.Context(), "SELECT count(*) FROM attempts").Scan(&count))
		require.Zero(t, count)
	})
	t.Run("continuous replay without prior membership locks", func(t *testing.T) {
		tx := candyGuardTestTx(t, f.db)
		j, c := job, f.check().Capacity
		j.Config.IntervalSeconds, j.Config.TargetGroupID = 120, 11
		check(t, tx, j, c, false, "capacity_unverified")
		c.GroupIDs = []int64{11, workerGroup}
		c.GroupGenerations = map[int64]int64{11: 6, workerGroup: 8}
		check(t, tx, j, c, false, "")
		c.GroupGenerations[11] = 4
		check(t, tx, j, c, false, "membership_changed")
		j.GroupID, j.Config.TargetGroupID, c.GroupIDs, c.GroupGenerations = 0, 0, nil, nil
		check(t, tx, j, c, false, "")
		c.AccountGenerations[j.AccountID] = 8
		check(t, tx, j, c, false, "membership_changed")
	})
	t.Run("only missing rows initialized in order and reread", func(t *testing.T) {
		tx := candyGuardTestTx(t, f.db)
		_, err := tx.ExecContext(t.Context(), "SET LOCAL lock_timeout='35ms'")
		require.NoError(t, err)
		c := legacy()
		c.AccountIDs = []int64{10, 11, 12, f.account}
		c.AccountGenerations[10], c.AccountGenerations[12] = 0, 0
		c.GroupIDs = []int64{10, 11, 12, workerGroup}
		c.GroupGenerations[10], c.GroupGenerations[12] = 0, 0
		check(t, tx, job, c, false, "")
		check(t, tx, job, c, false, "")
		var attempts string
		err = tx.QueryRowContext(t.Context(), "SELECT string_agg(attempt,',' ORDER BY id) FROM attempts").Scan(&attempts)
		require.NoError(t, err)
		require.Equal(t, "account10:35ms,account12:35ms,group10:35ms,group12:35ms", attempts)
		c = legacy()
		c.AccountIDs, c.AccountGenerations[13] = []int64{11, 13, f.account}, 0
		check(t, tx, job, c, false, "membership_changed")
	})
	t.Run("shared version locks and account priority", func(t *testing.T) {
		tx, peer := candyGuardTestTx(t, f.db), candyGuardTestTx(t, f.db)
		c := legacy()
		check(t, tx, job, c, false, "")
		// A second reader is compatible, but no writer can change any member.
		check(t, peer, job, c, false, "")
		for _, kind := range []string{"account", "group"} {
			requireCandyMembershipRejection(t, peer, "55P03",
				"SELECT 1 FROM candy_monitor_membership_versions WHERE kind=$1 AND object_id=11 FOR UPDATE NOWAIT", kind)
		}
		require.NoError(t, tx.Rollback())
		_, err := peer.ExecContext(t.Context(), "SELECT 1 FROM candy_monitor_membership_versions WHERE kind='group' AND object_id=11 FOR UPDATE")
		require.NoError(t, err)
		tx = candyGuardTestTx(t, f.db)
		c.AccountGenerations[11]++
		check(t, tx, job, c, false, "membership_changed")
		_, err = checkCandyDispatchPool(t.Context(), tx, job, legacy(), false)
		require.ErrorIs(t, candyMembershipError(err), candy.ErrConflict)
	})
}
