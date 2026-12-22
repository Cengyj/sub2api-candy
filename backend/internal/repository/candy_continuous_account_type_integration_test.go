//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func TestCandyContinuousAccountTypeScope(t *testing.T) {
	f := newCandyWorkerFixture(t)
	scope := f.first.(service.CandyContinuousPreviewSource)
	f.exec(`INSERT INTO accounts(id,name,platform,type)
		SELECT $1::bigint+i,'new','openai','oauth' FROM generate_series(1,101) i`, f.account)
	f.exec(`INSERT INTO account_groups(account_id,group_id)
		SELECT $1::bigint+i,$2 FROM generate_series(1,101) i`, f.account, workerGroup)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	for _, tc := range []struct {
		kind  string
		count int
		first int64
	}{
		{"oauth", 101, f.account + 1},
		{"apikey", 1, f.account},
		{"", 102, f.account},
	} {
		cfg.AccountType = tc.kind
		cmd := f.continuousPreview(cfg, false)
		if cmd.ID > 0 {
			cmd.PolicySchema = 2
		}
		snap, err := scope.ContinuousScope(t.Context(), workerOwner, cmd)
		require.NoError(t, err)
		require.Equal(t, tc.count, snap.Members)
		require.Len(t, snap.Checks, min(100, tc.count))
		for i, check := range snap.Checks {
			require.Equal(t, tc.first+int64(i), check.AccountID)
		}
		f.policy = f.apply(cmd)
		f.continuousQuery(`SELECT count(*)=$2 AND min(account_id)=$3 FROM candy_monitor_targets WHERE policy_id=$1`,
			f.policy, tc.count, tc.first)
	}
	f.continuousQuery(`SELECT NOT (config ? 'account_type') FROM candy_monitor_policies WHERE id=$1`, f.policy)
	cfg.GroupID, cfg.AccountIDs = 0, []int64{f.account, f.account + 1}
	f.apply(f.continuousPreview(cfg, false))
	f.continuousQuery(`SELECT count(*)=2 FROM candy_monitor_targets WHERE policy_id=$1`, f.policy)
}

func TestCandyContinuousAccountTypeOldClientCannotResetOptions(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	scope := f.first.(service.CandyContinuousPreviewSource)
	cfg := continuousEvidenceJob(1, "pause", 3, false).Config
	cfg.AccountType, cfg.RecoveryMode = "apikey", "manual"
	f.policy = f.apply(f.continuousPreview(cfg, false))
	for _, remove := range []string{"type", "recovery", "both"} {
		draft := cfg
		if remove != "type" {
			draft.RecoveryMode = ""
		}
		if remove != "recovery" {
			draft.AccountType = ""
		}
		cmd := f.continuousPreview(draft, true)
		_, err := scope.ContinuousScope(ctx, workerOwner, cmd)
		require.ErrorIs(t, err, candy.ErrConflict)
		_, err = f.second.Apply(ctx, workerOwner, cmd, f.plan)
		require.ErrorIs(t, err, candy.ErrConflict)
	}
	// Simulate a pre-upgrade backend that never decoded the new options.
	_, err := f.db.ExecContext(ctx, `UPDATE candy_monitor_policies
	    SET config=config-'account_type'-'recovery_mode' WHERE id=$1`, f.policy)
	require.ErrorContains(t, err, "incompatible candy policy update")
	f.continuousQuery(`SELECT config->>'recovery_mode'='manual' AND config->>'account_type'='apikey'
	    AND state='draft' AND version=1 FROM candy_monitor_policies WHERE id=$1`, f.policy)
	cfg.AccountType, cfg.RecoveryMode = "", ""
	cmd := f.continuousPreview(cfg, false)
	cmd.PolicySchema = 2
	_, err = scope.ContinuousScope(ctx, workerOwner, cmd)
	require.NoError(t, err)
	require.Equal(t, f.policy, f.apply(cmd))
	f.continuousQuery(`SELECT NOT(config ? 'account_type') AND NOT(config ? 'recovery_mode')
	    AND state='paused' AND version=2 FROM candy_monitor_policies WHERE id=$1`, f.policy)
}

func TestCandyContinuousAccountTypeLiveMembership(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "pause", 3, false).Config
	cfg.AccountType = "oauth"
	f.policy = f.apply(f.continuousPreview(cfg, true))
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_targets")
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_control_accounts")
	member := f.account + 1
	f.exec(`INSERT INTO accounts(id,name,platform,type) VALUES($1,'joined','openai','oauth')`, member)
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", member, workerGroup)
	jobs, err := f.first.Due(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, jobs)
	f.continuousQuery("SELECT count(*)=1 AND min(account_id)=$1 FROM candy_monitor_control_accounts", member)
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, member)
	jobs, err = f.second.Due(ctx, 10)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, member, jobs[0].AccountID)
	j := f.continuousClaim(jobs[0], cfg.Model)
	f.exec("UPDATE accounts SET type=CASE WHEN id=$1 THEN 'apikey' ELSE 'oauth' END", member)
	require.ErrorIs(t, f.first.Heartbeat(ctx, j, false), candy.ErrCancelled)
	jobs, err = f.first.Due(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, jobs)
	f.status(j.ID, "cancelling", "membership_changed")
	f.continuousQuery("SELECT count(*)=1 AND min(account_id)=$1 FROM candy_monitor_targets", f.account)
	// Historical guards are retained. Only the newly matching member runs.
	f.continuousQuery("SELECT count(*)=2 FROM candy_monitor_control_accounts")
	f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint,$2::bigint],
		control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, member, f.account)
	jobs, err = f.second.Due(ctx, 10)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, f.account, jobs[0].AccountID)
}

func TestCandyContinuousAccountTypeBeforeClaim(t *testing.T) {
	ctx := t.Context()
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	cfg.AccountType = "apikey"
	f.policy = f.apply(f.continuousPreview(cfg, true))
	jobs, err := f.first.Due(ctx, 10)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	source := f.first.(service.CandyContinuousCheckSource)
	check, err := source.ContinuousCheck(ctx, jobs[0])
	require.NoError(t, err)
	check.Capacity.Allowed, check.Capacity.UpstreamModel = true, cfg.Model
	f.exec("UPDATE accounts SET type='oauth' WHERE id=$1", f.account)
	// Even a target with the current generation must match the policy type.
	f.exec(`UPDATE candy_monitor_targets t SET account_generation=v.generation
		FROM candy_monitor_membership_versions v WHERE v.kind='account' AND v.object_id=t.account_id`)
	_, err = source.ContinuousCheck(ctx, jobs[0])
	require.ErrorIs(t, err, candy.ErrConflict)
	got, err := f.second.Claim(ctx, jobs[0], check, "")
	require.NoError(t, err)
	require.Nil(t, got)
	f.status(jobs[0].ID, "skipped", "membership_changed")
	f.continuousQuery("SELECT count(*)=0 FROM candy_evaluation_reports")
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_reservations")
}

func TestCandyContinuousAccountTypeOwnedRetest(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			f := newCandyWorkerFixture(t)
			f.exec("CREATE TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL)")
			j := continuousEvidenceJob(1, kind, 1, false)
			j.Config.AccountType = "apikey"
			if kind == "move" {
				f.exec("INSERT INTO groups(id,name,platform) VALUES($1,'destination','openai')", j.Config.TargetGroupID)
			} else {
				j.Config.RecoveryMode = "manual"
			}
			f.policy = f.apply(f.continuousPreview(j.Config, true))
			f.exec(`UPDATE candy_monitor_guard_instances SET control_ids=ARRAY[$1::bigint],
				control_epoch=(SELECT version FROM candy_monitor_control_epoch)`, f.account)
			j.AdminID, j.AccountID, j.PolicyID = workerOwner, f.account, f.policy
			tx, err := f.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			require.NoError(t, applyContinuousControl(ctx, tx, j, []int64{j.ID}, f.now()))
			require.NoError(t, tx.Commit())
			f.apply(f.continuousPreview(j.Config, true))
			f.continuousQuery(`SELECT retest_until>NOW() AND (auto_restore_until IS NULL)=$1 FROM candy_monitor_actions`,
				j.Config.RecoveryMode == "manual")
			jobs, err := f.first.Due(ctx, 10)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			require.Equal(t, "retest", jobs[0].Origin)
			retest := f.continuousClaim(jobs[0], j.Config.Model)
			f.exec("UPDATE accounts SET type='oauth' WHERE id=$1", f.account)
			require.ErrorIs(t, f.second.Heartbeat(ctx, retest, false), candy.ErrCancelled)
			jobs, err = f.second.Due(ctx, 10)
			require.NoError(t, err)
			require.Empty(t, jobs)
			f.continuousQuery("SELECT state='taken_over' AND reason='manual_override' FROM candy_monitor_actions")
			f.exec("UPDATE accounts SET type='apikey' WHERE id=$1", f.account)
			jobs, err = f.first.Due(ctx, 10)
			require.NoError(t, err)
			require.Empty(t, jobs)
			f.continuousQuery("SELECT manual_override AND next_due IS NULL AND action_id IS NULL FROM candy_monitor_targets")
			if kind == "move" {
				f.continuousQuery("SELECT count(*)=1 AND min(group_id)=$1 FROM account_groups WHERE account_id=$2", j.Config.TargetGroupID, f.account)
			} else {
				f.continuousQuery("SELECT NOT schedulable FROM accounts WHERE id=$1", f.account)
			}
		})
	}
}
