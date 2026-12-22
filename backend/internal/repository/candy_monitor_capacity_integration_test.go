//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCandyMonitorCapacitySnapshot(t *testing.T) {
	ctx := t.Context()
	plan := candyFixture(t)
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	insertID := func(q string, args ...any) int64 {
		t.Helper()
		var id int64
		require.NoError(t, tx.QueryRowContext(ctx, q, args...).Scan(&id))
		return id
	}
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	makeGroup := func() int64 {
		return insertID("INSERT INTO groups (name,platform) VALUES ($1,'openai') RETURNING id", uuid.NewString())
	}
	source, retained, other := makeGroup(), makeGroup(), makeGroup()
	id := plan.AccountID
	exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2),($1,$3)", id, source, retained)
	exec("UPDATE accounts SET credentials=jsonb_build_object('api_key',$2::text) WHERE id=$1", id, uuid.NewString())
	read := func() service.CandyMonitorCapacitySnapshot {
		t.Helper()
		s, err := scanCandyMonitorCapacity(tx.QueryRowContext(ctx, candyCapacitySQL, source, pq.Array([]int64{id})))
		require.NoError(t, err)
		return s
	}
	exec(`INSERT INTO settings(key,value,updated_at) VALUES ('ops_monitoring_enabled','false',now())
        ON CONFLICT (key) DO UPDATE SET value='false',updated_at=now()`)
	initial := read()
	require.True(t, initial.DependenciesClear && initial.Dedicated && initial.RecentHealthy)
	require.False(t, initial.HistoryComplete)
	require.True(t, initial.OtherGroupsIdle)
	require.Contains(t, initial.AccountGenerations, id)
	require.Contains(t, initial.GroupGenerations, source)
	require.Contains(t, initial.GroupGenerations, retained)
	require.NotContains(t, initial.GroupGenerations, other)
	exec("UPDATE account_groups SET priority=priority+1 WHERE account_id=$1 AND group_id=$2", id, source)
	changed := read()
	require.Greater(t, changed.AccountGenerations[id], initial.AccountGenerations[id])
	require.Greater(t, changed.GroupGenerations[source], initial.GroupGenerations[source])
	exec("UPDATE groups SET fallback_group_id=$2 WHERE id=$1", other, source)
	require.False(t, read().DependenciesClear)
	exec("UPDATE groups SET fallback_group_id=NULL WHERE id=$1", other)
	sibling := insertID(`INSERT INTO accounts(name,platform,type,credentials)
        SELECT $1,platform,type,credentials FROM accounts WHERE id=$2 RETURNING id`, uuid.NewString(), id)
	require.False(t, read().DependenciesClear)
	exec("DELETE FROM accounts WHERE id=$1", sibling)
	require.True(t, read().DependenciesClear)

	// A business key on H prevents declaring the target dedicated in G.
	key := insertID(`INSERT INTO api_keys (user_id,key,name,group_id) VALUES ($1,$2,'test',$3) RETURNING id`, plan.AdminID, uuid.NewString(), retained)
	require.False(t, read().Dedicated)
	require.False(t, read().OtherGroupsIdle)
	exec(`INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,model,request_id,created_at,duration_ms)
        SELECT $1,$2,$3,$4,'gpt-5.4',$5::text||n,now()-n*interval '24 hours',1200
        FROM generate_series(0,6) AS n`, plan.AdminID, key, id, retained, uuid.NewString())
	exec(`INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,model,request_id,created_at,duration_ms)
        VALUES ($1,$2,$3,$4,'gpt-5.4',$5,now()-interval '1 second',1200)`, plan.AdminID, key, id, retained, uuid.NewString())
	historical := read()
	require.False(t, historical.Dedicated)
	require.True(t, historical.HistoryComplete)
	require.Equal(t, 2, historical.PeakSlots)
	require.False(t, historical.RecentHealthy)
	exec("UPDATE settings SET value='true' WHERE key='ops_monitoring_enabled'")
	exec(`INSERT INTO ops_job_heartbeats(job_name,last_run_at,last_success_at)
        VALUES('ops_metrics_collector',now(),now())
        ON CONFLICT(job_name) DO UPDATE SET last_run_at=now(),last_success_at=now(),last_error_at=NULL`)
	metricID := insertID(`INSERT INTO ops_system_metrics(created_at,success_count,db_ok,redis_ok,concurrency_queue_depth,duration_p95_ms)
        VALUES(date_trunc('minute',now()),2,true,true,0,1200) RETURNING id`)
	require.True(t, read().RecentHealthy)

	// Never reinterpret a stopped collector, missing duration, lost queue
	// sample or currently slow group as a healthy empty error log.
	for _, change := range []struct {
		sql  string
		args []any
	}{
		{"UPDATE settings SET value='false' WHERE key='ops_monitoring_enabled'", nil},
		{"DELETE FROM settings WHERE key='ops_monitoring_enabled'", nil},
		{"UPDATE ops_job_heartbeats SET last_error_at=now() WHERE job_name='ops_metrics_collector'", nil},
		{"UPDATE ops_job_heartbeats SET last_run_at=now()-interval '10 minutes',last_success_at=now()-interval '10 minutes' WHERE job_name='ops_metrics_collector'", nil},
		{"DELETE FROM ops_job_heartbeats WHERE job_name='ops_metrics_collector'", nil},
		{"UPDATE ops_system_metrics SET success_count=0 WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET duration_p95_ms=NULL WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET created_at=now()-interval '10 minutes' WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET ttft_p95_ms=9000 WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET concurrency_queue_depth=NULL WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET redis_ok=false WHERE id=$1", []any{metricID}},
		{"UPDATE ops_system_metrics SET db_ok=false WHERE id=$1", []any{metricID}},
		{"UPDATE usage_logs SET duration_ms=2600 WHERE account_id=$1 AND created_at>=now()-interval '15 minutes'", []any{id}},
		{"UPDATE usage_logs SET stream=true WHERE account_id=$1", []any{id}},
	} {
		exec("SAVEPOINT capacity_health")
		exec(change.sql, change.args...)
		require.False(t, read().RecentHealthy, change.sql)
		exec("ROLLBACK TO SAVEPOINT capacity_health")
		exec("RELEASE SAVEPOINT capacity_health")
	}
	exec("UPDATE usage_logs SET stream=true,first_token_ms=200 WHERE account_id=$1", id)
	require.True(t, read().RecentHealthy)
	exec("UPDATE usage_logs SET first_token_ms=500 WHERE account_id=$1 AND created_at>=now()-interval '15 minutes'", id)
	require.False(t, read().RecentHealthy)
	exec("UPDATE usage_logs SET first_token_ms=200 WHERE account_id=$1", id)
	require.True(t, read().RecentHealthy)
	exec(`INSERT INTO ops_error_logs(account_id,group_id,error_phase,error_type,status_code,created_at)
        VALUES ($1,$2,'upstream','upstream_error',429,now())`, id, source)
	require.False(t, read().RecentHealthy)
}

func TestCandyMonitorCapacitySnapshotOAuthQuotaDrift(t *testing.T) {
	f := newCandyActionFixture(t)
	ctx := t.Context()
	a, g, replacement := f.initial.AccountID, f.initial.GroupID, f.ids[1]
	f.exec(`UPDATE accounts SET type='oauth', extra='{"codex_5h_used_percent":10}'::jsonb WHERE id=$1`, replacement)
	snapshot := func() service.CandyMonitorCapacitySnapshot {
		t.Helper()
		s, err := scanCandyMonitorCapacity(f.tx.QueryRowContext(ctx, candyCapacitySQL, g, pq.Array(f.ids)))
		require.NoError(t, err)
		return s
	}
	pre := snapshot()
	require.NotEmpty(t, pre.OAuthRowVersions[replacement])
	require.NotContains(t, pre.OAuthRowVersions, a)
	check := f.check()
	check.Capacity.OAuthRowVersions = pre.OAuthRowVersions
	require.NoError(t, lockCandyActionCapacity(ctx, f.tx, check, a, g, "gpt-5.4", true))
	f.exec(`UPDATE accounts SET extra='{"codex_5h_used_percent":100}'::jsonb WHERE id=$1`, replacement)
	post := snapshot()
	require.Equal(t, pre.AccountGenerations, post.AccountGenerations)
	require.NotEqual(t, pre.OAuthRowVersions, post.OAuthRowVersions)
	require.ErrorIs(t, lockCandyActionCapacity(ctx, f.tx, check, a, g, "gpt-5.4", true), candy.ErrConflict)
}

func TestCandyMonitorCapacityBusinessTelemetryUnderLock(t *testing.T) {
	f := newCandyActionFixture(t)
	ctx := t.Context()
	a, g := f.initial.AccountID, f.initial.GroupID
	var key int64
	require.NoError(t, f.tx.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name,group_id)
        VALUES ($1,$2,'business-fixture',$3) RETURNING id`, f.owner, uuid.NewString(), g).Scan(&key))
	for offset, id := range f.ids {
		f.exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,group_id,model,request_id,created_at,duration_ms)
                SELECT $1,$2,$3,$4,'gpt-5.4',$5::text||n,
                       now()-n*interval '24 hours'-$6::int*interval '5 seconds',1200
                FROM generate_series(0,6) AS n`, f.owner, key, id, g, uuid.NewString(), offset+1)
	}
	f.exec(`INSERT INTO settings(key,value,updated_at) VALUES ('ops_monitoring_enabled','true',now())
        ON CONFLICT (key) DO UPDATE SET value='true',updated_at=now()`)
	f.exec(`INSERT INTO ops_job_heartbeats(job_name,last_run_at,last_success_at)
        VALUES('ops_metrics_collector',now(),now())
        ON CONFLICT(job_name) DO UPDATE SET last_run_at=now(),last_success_at=now(),last_error_at=NULL`)
	f.exec(`INSERT INTO ops_system_metrics(created_at,success_count,db_ok,redis_ok,concurrency_queue_depth,duration_p95_ms)
        VALUES(date_trunc('minute',now()),3,true,true,0,1200)`)
	check := f.check()
	check.Capacity.RequiredSlots = 2
	lock := func() error { return lockCandyActionCapacity(ctx, f.tx, check, a, g, "gpt-5.4", true) }
	require.ErrorIs(t, lock(), candy.ErrConflict)
	check.Capacity.OpsEnabled = true
	require.NoError(t, lock())

	// A new business key on H between retest preflight and authorization
	// prevents a probe. Restoring the exact binding consumes no probe slot.
	f.exec("SAVEPOINT other_group")
	_, err := changeCandyMembership(ctx, f.tx, f.initial, f.policy, false)
	require.NoError(t, err)
	retest := f.check()
	retest.Capacity.OpsEnabled = true
	retest.Capacity.RequireOtherGroupsIdle = true
	detached := func() error { return lockCandyActionCapacity(ctx, f.tx, retest, a, g, "gpt-5.4", false) }
	require.NoError(t, detached())
	f.exec(`INSERT INTO api_keys(user_id,key,name,group_id) VALUES ($1,$2,'retained',$3)`,
		f.owner, uuid.NewString(), f.initial.GroupIDs[1])
	require.ErrorIs(t, detached(), candy.ErrConflict)
	retest.Capacity.RequireOtherGroupsIdle = false
	require.NoError(t, detached())
	f.exec("ROLLBACK TO SAVEPOINT other_group")
	f.exec("RELEASE SAVEPOINT other_group")

	f.exec(`UPDATE settings SET value='false' WHERE key='ops_monitoring_enabled'`)
	require.ErrorIs(t, lock(), candy.ErrConflict)
	f.exec(`UPDATE settings SET value='true' WHERE key='ops_monitoring_enabled'`)
	f.exec(`UPDATE usage_logs SET duration_ms=2600 WHERE account_id=$1 AND created_at>=now()-interval '15 minutes'`, a)
	require.ErrorIs(t, lock(), candy.ErrConflict)
}
