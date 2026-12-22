package repository

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Called only while holding the site row. Never grant work based on the
// mutable read model returned to the panel, nor on a Redis hint alone.
func monitorEligible(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings) (string, error) {
	if !site.Enabled || !j.Config.AcceptUnknownCost {
		return "disabled", nil
	}
	if j.UpstreamModel == "" || j.Config.GroupID != j.GroupID ||
		(j.Config.Continuous() && !validContinuousSample(j)) || (!j.Config.Continuous() && !slices.Contains(j.Config.AccountIDs, j.AccountID)) {
		return "config_changed", nil
	}
	if site.AsOf.Before(j.ScheduledFor) || !site.AsOf.Before(j.WindowEnd) {
		return "window_closed", nil
	}
	if err := monitorAuthorize(ctx, tx, j.AdminID); err != nil {
		if errors.Is(err, candy.ErrNotFound) {
			return "authorization_revoked", nil
		}
		return "", err
	}
	valid, err := monitorCurrentGrant(ctx, tx, j.PolicyID)
	if err != nil {
		return "", err
	}
	if !valid {
		return "authorization_revoked", nil
	}
	if err = RequireCandyMonitorFleetTx(ctx, tx); err != nil {
		if errors.Is(err, candy.ErrConflict) {
			return "fleet_unconfirmed", nil
		}
		return "", err
	}
	var accountGen, groupGen int64
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT t.account_generation,t.group_generation,
 p.state='enabled' AND p.expires_at>$7 AND (p.removal_until IS NULL OR p.removal_until>$7) AND
 p.version=$3 AND p.admin_id=$4 AND p.group_id=$5 AND COALESCE(t.action_id,0)=$6
 AND p.run_mode=$8 AND t.upstream_model=$9 AND (t.sequence=$10 OR $11::text='once')
 FROM candy_monitor_policies p JOIN candy_monitor_targets t ON p.id=t.policy_id
 WHERE p.id=$1 AND t.account_id=$2 FOR UPDATE OF p,t`, j.PolicyID, j.AccountID, j.Version, j.AdminID, j.GroupID, j.ActionID, site.AsOf, j.RunMode, j.UpstreamModel, j.Sequence, j.Origin).Scan(&accountGen, &groupGen, &current)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !current {
		return "config_changed", nil
	}
	if err != nil {
		return "", err
	}
	if j.Config.Continuous() {
		return continuousEligible(ctx, tx, j)
	}
	if j.ActionID != 0 {
		if j.Origin != "retest" || j.RunMode != "standard" {
			return "config_changed", nil
		}
		err = tx.QueryRowContext(ctx, `SELECT state='removed' AND sync='synced' AND COALESCE(retest_until>$6,false)
 AND account_generation=$7 AND group_generation=$8 FROM candy_monitor_actions
 WHERE id=$1 AND policy_id=$2 AND admin_id=$3 AND account_id=$4 AND group_id=$5 FOR UPDATE`,
			j.ActionID, j.PolicyID, j.AdminID, j.AccountID, j.GroupID, site.AsOf, accountGen, groupGen).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !current {
			return "authorization_expired", nil
		}
		if err != nil {
			return "", err
		}
	} else if j.Origin == "retest" {
		return "invalid_scope", nil
	}
	state, err := lockCandyMembership(ctx, tx, j.AccountID, j.GroupID)
	if errors.Is(err, service.ErrAccountNotFound) || errors.Is(err, service.ErrGroupNotFound) {
		return "membership_changed", nil
	}
	if err != nil {
		return "", err
	}
	if accountGen != state.AccountGeneration || groupGen != state.GroupGeneration || j.GroupID > 0 && state.Bound != (j.ActionID == 0) {
		return "membership_changed", nil
	}
	return "", nil
}

func monitorRoom(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, s candy.MonitorSettings, c service.CandyMonitorCapacityResult) (string, time.Time, error) {
	if j.Config.Continuous() {
		return continuousRoom(ctx, tx, j, s)
	}
	var site, account, policy, workers int
	var busy bool
	var earliest sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE account_id=$1),count(*) FILTER(WHERE policy_id=$2),MIN(release_at),
 (SELECT count(*) FROM candy_monitor_runs WHERE lease_until IS NOT NULL),
 EXISTS(SELECT 1 FROM candy_monitor_runs WHERE lease_until IS NOT NULL AND (account_id=$1 OR account_id=ANY($4::bigint[]) OR capacity_accounts && $4::bigint[] OR capacity_groups && $5::bigint[]))
 FROM candy_monitor_reservations WHERE NOT continuous AND release_at>$3`, j.AccountID, j.PolicyID, s.AsOf, pq.Array(c.AccountIDs), pq.Array(c.GroupIDs)).Scan(&site, &account, &policy, &earliest, &workers, &busy)
	if err != nil {
		return "", time.Time{}, err
	}
	if busy {
		return "overlap_skipped", time.Time{}, nil
	}
	n := j.Config.Rounds
	if n > s.DailyBudget || n > s.AccountBudget || n > j.Config.DailyBudget {
		return "budget_exhausted", time.Time{}, nil
	}
	if site+n > s.DailyBudget || account+n > s.AccountBudget || policy+n > j.Config.DailyBudget {
		return "budget_exhausted", earliest.Time, nil
	}
	if workers >= s.Concurrency {
		return "cluster_busy", s.AsOf.Add(2 * time.Second), nil
	}
	return "", time.Time{}, nil
}

func (r *candyMonitorRepository) Claim(ctx context.Context, want service.CandyMonitorJob, c service.CandyMonitorCheck, why string) (*service.CandyMonitorJob, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	j, err := loadCandyMonitorJob(ctx, tx, want.ID, true)
	if err != nil {
		return nil, err
	}
	var pending bool
	err = tx.QueryRowContext(ctx, `SELECT status='pending' AND retry_at<=$2 FROM candy_monitor_runs WHERE id=$1`, j.ID, site.AsOf).Scan(&pending)
	if err != nil || !pending {
		return nil, err
	}
	if j.Reason != "" && j.Reason != "budget_exhausted" && j.Reason != "cluster_busy" {
		why = j.Reason
	}
	if site.AsOf.After(j.LatestStart) {
		if j.Reason != "" {
			why = j.Reason
		} else {
			why = "window_closed"
		}
	}
	if why == "" && (want.Version != j.Version || want.AdminID != j.AdminID || want.AccountID != j.AccountID || c.RunMode != j.RunMode || c.AccountID != j.AccountID || !c.Capacity.Allowed || c.Capacity.UpstreamModel == "" || !j.Config.Continuous() && c.Capacity.UpstreamModel != j.UpstreamModel || site.AsOf.Sub(c.Capacity.CheckedAt) > 3*time.Second || c.Capacity.CheckedAt.Sub(site.AsOf) > time.Second) {
		why = "capacity_unverified"
	}
	if why == "" {
		why, err = monitorEligible(ctx, tx, j, site)
		if err != nil {
			return nil, err
		}
	}
	if why == "" && j.Config.Continuous() {
		if err = bindContinuousModel(ctx, tx, &j, c.Capacity.UpstreamModel); err != nil {
			return nil, err
		}
	}
	if why == "" {
		why, err = checkCandyDispatchPool(ctx, tx, j, c.Capacity, false)
		if err != nil {
			return nil, err
		}
	}
	var retry time.Time
	if why == "" {
		why, retry, err = monitorRoom(ctx, tx, j, site, c.Capacity)
	} else if why == "account_busy" && j.Config.Continuous() && !site.AsOf.After(j.LatestStart) {
		// A denied precheck can only defer or skip the run, never grant it.
		why, retry, err = continuousBlockedAttempt(ctx, tx, j, site)
	}
	if err != nil {
		return nil, err
	}
	if !retry.IsZero() && retry.After(site.AsOf) && !retry.After(j.LatestStart) {
		// Reservations can be released early. Bound the sleep without holding any
		// worker, account, or quota reservation on behalf of the pending job.
		next := minTime(retry, site.AsOf.Add(30*time.Second))
		if _, err = tx.ExecContext(ctx, `UPDATE candy_monitor_runs SET retry_at=$2,reason=$3 WHERE id=$1`, j.ID, next, why); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if why == "" {
		if err = expireCandyLeases(ctx, tx, "r.account_id=$1", j.AccountID); err != nil {
			return nil, err
		}
		j.Token, j.ReportID = uuid.NewString(), uuid.NewString()
		var created int64
		result, e := tx.ExecContext(ctx, `INSERT INTO candy_evaluation_reports(id,account_id,admin_id,model,upstream_model,effort,mode,planned,status,lease_until,monitor_run_id)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,'running',`+candyLease+`,$9 WHERE clock_timestamp()<=$10
 ON CONFLICT DO NOTHING`, j.ReportID, j.AccountID, j.AdminID, j.Config.Model, j.UpstreamModel, j.Config.Effort, j.Config.Mode, j.Config.Rounds, j.ID, j.LatestStart)
		if e != nil {
			return nil, e
		}
		if created, err = result.RowsAffected(); err != nil {
			return nil, err
		}
		if created == 0 {
			j.ReportID, j.Token, why = "", "", "account_busy"
		}
	}
	if why != "" {
		if err = monitorTerminal(ctx, tx, j, site, "skipped", why, nil); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO candy_monitor_reservations(run_id,number,account_id,policy_id,state,release_at,continuous)
 SELECT $1,n,$2,$3,'reserved',$4::timestamptz+interval '24 hours',$6 FROM generate_series(1,$5::int) n`, j.ID, j.AccountID, j.PolicyID, site.AsOf, j.Config.Rounds, j.Config.Continuous()); err != nil {
		return nil, err
	}
	// Inserting a report or its reservations may have waited past the
	// cutoff. Use one clock value for the final admission and the evidence.
	// A lost window rolls back both inserts before any dispatch is possible.
	err = candyChanged(tx.ExecContext(ctx, `WITH started AS MATERIALIZED (SELECT clock_timestamp() AS at)
 UPDATE candy_monitor_runs SET status='running',reason='',token=$2,report_id=$3,capacity_accounts=$4,capacity_groups=COALESCE($5::bigint[],'{}'),
 started_at=started.at,lease_until=started.at+interval '60 seconds' FROM started
 WHERE id=$1 AND status='pending' AND started.at<=latest_start`, j.ID, j.Token, j.ReportID, pq.Array(c.Capacity.AccountIDs), pq.Array(c.Capacity.GroupIDs)))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	j.Reason = ""
	return &j, nil
}

// This private signal is produced only before touching the reservation
// or report, on a nonblocking membership lock conflict and a confirmed
// rollback. Neither a SQLSTATE alone nor a generic conflict is sufficient.
var errCandyArmRolledBack = errors.New("candy dispatch precheck rolled back")

func beforeCandyArm(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, site candy.MonitorSettings, retry bool) error {
	if retry && (!j.Config.Continuous() || site.AsOf.After(j.LatestStart)) {
		return candy.ErrCancelled
	}
	why, err := monitorEligible(ctx, tx, j, site)
	if !retry && j.Config.Continuous() && errors.Is(err, errCandyMembershipBusy) {
		if rollback := tx.Rollback(); rollback != nil {
			return rollback
		}
		return errCandyArmRolledBack
	}
	if err != nil {
		return err
	}
	if why != "" {
		return candy.ErrCancelled
	}
	return nil
}

// The only budget transition that may authorize a network request. The
// report's dispatch flag and this row commit or roll back together.
func armCandyMonitorDispatch(ctx context.Context, tx *sql.Tx, runID int64, key candy.Key, number int, retry bool) error {
	token := service.CandyMonitorToken(ctx)
	if token == "" || number < 1 {
		return candy.ErrConflict
	}
	site, err := monitorSettingsTx(ctx, tx, true)
	if err != nil {
		return err
	}
	j, err := loadCandyMonitorJob(ctx, tx, runID, true)
	if err != nil {
		return err
	}
	if j.Token != token || j.ReportID != key.ID || j.AccountID != key.AccountID || j.AdminID != key.AdminID || number > j.Config.Rounds {
		return candy.ErrConflict
	}
	if err = beforeCandyArm(ctx, tx, j, site, retry); err != nil {
		return err
	}
	capacity := service.CandyMonitorDispatchCapacity(ctx)
	why, err := checkCandyDispatchPool(ctx, tx, j, capacity, true)
	if err != nil {
		return err
	}
	if why != "" {
		return candy.ErrCancelled
	}
	return candyChanged(tx.ExecContext(ctx, `UPDATE candy_monitor_reservations b SET state='uncertain',release_at=clock_timestamp()+interval '24 hours'
 FROM candy_monitor_runs r WHERE b.run_id=$1 AND b.number=$2 AND b.state='reserved' AND b.release_at>clock_timestamp()
 AND `+candyProbesAvailable+`
 AND r.id=b.run_id AND r.token=$3 AND r.status='running' AND r.lease_until>clock_timestamp()
 AND (NOT $4::boolean OR r.latest_start >= clock_timestamp())
 AND r.window_end >= clock_timestamp()+interval '90 seconds'`, runID, number, token, retry))
}

// A non-renewing heartbeat is also the cheap, read-only check used by a live
// call's cancellation watcher. Never resurrect a lost lease.
func (r *candyMonitorRepository) Heartbeat(ctx context.Context, j service.CandyMonitorJob, renew bool) error {
	return r.heartbeat(ctx, j, renew, service.CandyMonitorDispatchCapacity(ctx))
}

func (r *candyMonitorRepository) heartbeat(ctx context.Context, j service.CandyMonitorJob, renew bool, held service.CandyMonitorCapacityResult) error {
	// The job chooses a smaller query, never the authority to use it.
	// Check the live policy kind in both branches, so a stale snapshot
	// cannot replace the continuous membership checks with legacy ones.
	membership := `NOT (p.config ? 'interval_seconds')
 AND t.group_generation=COALESCE((SELECT generation FROM candy_monitor_membership_versions
    WHERE kind='group' AND object_id=p.group_id),0)
 AND (t.action_id IS NULL OR EXISTS(SELECT 1 FROM candy_monitor_actions a WHERE a.id=t.action_id
 AND a.state='removed' AND a.sync='synced' AND a.retest_until>clock_timestamp()))`
	if j.Config.Continuous() {
		membership = `t.sequence=r.sequence AND EXISTS(SELECT 1 FROM accounts a` + continuousSourceBindingJoin + `
       WHERE a.id=t.account_id AND ` + continuousMembershipSQL(j) + `)`
	}
	// settings.value is heterogeneous text. Cast the scalar result of the
	// owner's unique key lookup, never a scan predicate: PostgreSQL can
	// evaluate a predicate on unrelated plain-text settings before a join.
	alive := `r.id=$1 AND r.token=$2 AND r.admin_id=$4 AND r.status='running' AND r.lease_until>clock_timestamp() AND r.window_end>clock_timestamp()
 AND ` + candyProbesAvailable + `
 AND EXISTS(SELECT 1 FROM candy_monitor_settings s WHERE singleton AND enabled)
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=$4 AND u.deleted_at IS NULL AND u.status='active' AND u.role='admin')
 AND EXISTS(SELECT 1 FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id
 WHERE p.id=r.policy_id AND p.admin_id=r.admin_id AND p.version=r.version AND p.state='enabled' AND p.expires_at>clock_timestamp()
 AND p.grant_epoch=COALESCE((SELECT epoch FROM candy_monitor_authority g WHERE g.admin_id=p.admin_id),0) AND p.compliance_version=$3
 AND (p.removal_until IS NULL OR p.removal_until>clock_timestamp())
 AND (SELECT k.value FROM settings k WHERE k.key='admin_compliance_acknowledgement:' || ($4::bigint)::text)::jsonb
     @> jsonb_build_object('version',$3::text,'admin_user_id',$4::bigint)
 AND t.account_id=r.account_id AND t.action_id IS NOT DISTINCT FROM r.action_id
 AND ` + candyAccountGenerationSQL + `
 AND ` + membership + `)`
	args := []any{j.ID, j.Token, service.AdminComplianceVersion, j.AdminID}
	// The last pre-send heartbeat carries the validated dispatch snapshot.
	// Only group configuration changes revoke it. Changes to other group
	// members must not stop this account. Missing rows fail closed here:
	// the dispatch transaction has already initialized and locked them.
	if held.Allowed && j.Config.Continuous() && j.GroupID > 0 {
		if !candyActionIDs(held.GroupIDs, held.GroupGenerations) || !slices.Contains(held.GroupIDs, j.GroupID) ||
			(j.Config.TargetGroupID > 0 && !slices.Contains(held.GroupIDs, j.Config.TargetGroupID)) {
			return candy.ErrCancelled
		}
		versions := make([]int64, len(held.GroupIDs))
		for i, id := range held.GroupIDs {
			versions[i] = held.GroupGenerations[id]
		}
		alive += ` AND ARRAY(SELECT config_generation FROM candy_monitor_membership_versions
			WHERE kind='group' AND object_id=ANY($5::bigint[]) ORDER BY object_id)=$6::bigint[]`
		args = append(args, pq.Array(held.GroupIDs), pq.Array(versions))
	}
	if renew {
		return candyChanged(r.db.ExecContext(ctx, `UPDATE candy_monitor_runs r SET lease_until=clock_timestamp()+interval '60 seconds' WHERE `+alive, args...))
	}
	var ok bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM candy_monitor_runs r WHERE `+alive+`)`, args...).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return candy.ErrCancelled
	}
	return nil
}

// Overlapping pools cannot rely on each other for spare capacity. Before
// arming each call, require the same pool and lock all candidate generations
// until the budget and dispatch marker have committed together.
func checkCandyDispatchPool(ctx context.Context, tx *sql.Tx, j service.CandyMonitorJob, c service.CandyMonitorCapacityResult, held bool) (string, error) {
	if !c.Allowed || c.UpstreamModel != j.UpstreamModel || !slices.Contains(c.AccountIDs, j.AccountID) || len(c.AccountIDs) > 64 || len(c.GroupIDs) > 256 || !candyActionIDs(c.AccountIDs, c.AccountGenerations) || len(c.GroupIDs) != 0 && !candyActionIDs(c.GroupIDs, c.GroupGenerations) {
		return "capacity_unverified", nil
	}
	if j.Config.Continuous() {
		groups := make([]int64, 0, 2)
		for _, g := range []int64{j.GroupID, j.Config.TargetGroupID} {
			if g > 0 {
				groups = append(groups, g)
			}
		}
		slices.Sort(groups)
		if len(c.AccountIDs) != 1 || !slices.Equal(groups, c.GroupIDs) {
			return "capacity_unverified", nil
		}
	}
	if held {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT capacity_accounts=$2::bigint[] AND capacity_groups=COALESCE($3::bigint[],'{}') FROM candy_monitor_runs WHERE id=$1`, j.ID, pq.Array(c.AccountIDs), pq.Array(c.GroupIDs)).Scan(&same)
		if err != nil {
			return "", err
		}
		if !same {
			return "membership_changed", nil
		}
	}
	for _, pool := range []struct {
		kind        string
		ids         []int64
		generations map[int64]int64
	}{
		{"account", c.AccountIDs, c.AccountGenerations}, {"group", c.GroupIDs, c.GroupGenerations},
	} {
		if len(pool.ids) == 0 {
			continue
		}
		observed := make([]int64, len(pool.ids))
		for i, id := range pool.ids {
			observed[i] = pool.generations[id]
		}
		// Finish the account pool before touching groups. Within each pool,
		// initialize missing legacy rows before taking any higher-ID locks.
		const missing = `SELECT id FROM unnest($2::bigint[]) AS wanted(id)
			WHERE NOT EXISTS (SELECT 1 FROM candy_monitor_membership_versions
				WHERE kind=$1 AND object_id=wanted.id)`
		var match sql.NullBool
		read := func() error {
			return tx.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS (`+missing+`) THEN NULL ELSE ARRAY(
				SELECT CASE WHEN $4 THEN config_generation ELSE generation END
				FROM candy_monitor_membership_versions WHERE kind=$1 AND object_id=ANY($2::bigint[])
				ORDER BY object_id FOR SHARE NOWAIT)=$3::bigint[] END`, pool.kind, pq.Array(pool.ids),
				pq.Array(observed), j.Config.Continuous() && pool.kind == "group").Scan(&match)
		}
		if err := read(); err != nil {
			return "", err
		}
		if !match.Valid {
			err := withCandyInsertLockTimeout(ctx, tx, func() error {
				_, err := tx.ExecContext(ctx, `INSERT INTO candy_monitor_membership_versions(kind,object_id)
					SELECT $1,id FROM (`+missing+`) absent ORDER BY id ON CONFLICT DO NOTHING`, pool.kind, pq.Array(pool.ids))
				return err
			})
			if err != nil {
				return "", err
			}
			if err = read(); err != nil {
				return "", err
			}
		}
		if !match.Valid || !match.Bool {
			return "membership_changed", nil
		}
	}
	var recent bool
	if err := tx.QueryRowContext(ctx, `SELECT $1::timestamptz BETWEEN clock_timestamp()-interval '3 seconds' AND clock_timestamp()+interval '1 second'`, c.CheckedAt).Scan(&recent); err != nil {
		return "", err
	}
	if !recent {
		return "capacity_unverified", nil
	}
	return "", nil
}
