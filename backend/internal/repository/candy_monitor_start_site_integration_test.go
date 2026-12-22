//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func legacyStartSitePreview(t *testing.T, f *candyWorkerFixture) candy.MonitorCommand {
	t.Helper()
	snap, err := f.second.Snapshot(t.Context(), workerGroup, f.plan.Config.AccountIDs, f.policy)
	require.NoError(t, err)
	require.False(t, snap.Site.Enabled)
	f.plan.Start, f.plan.SiteVersion, f.plan.Checks = true, snap.Site.Version, snap.Checks
	cmd := f.preview("enable")
	cmd.StartSiteVersion = snap.Site.Version
	return cmd
}

func TestCandyMonitorStartSiteLegacyOnlyAndReplay(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.activate()
	other := f.policy
	f.policy = 0
	f.activate()
	stop := candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()}
	f.apply(stop)
	cmd := legacyStartSitePreview(t, f)
	require.Equal(t, f.policy, f.apply(cmd))
	f.continuousQuery(`SELECT enabled AND version=$1 AND NOT allow_removal AND NOT allow_auto_restore
		AND daily_budget=2 AND account_budget=2 AND concurrency=1 FROM candy_monitor_settings`, cmd.StartSiteVersion+1)
	f.continuousQuery(`SELECT p.state='enabled' AND p.version=$2 AND p.removal_until IS NULL
		AND p.expires_at>NOW() AND t.next_due IS NOT NULL AND t.action_id IS NULL
		FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id WHERE p.id=$1`,
		f.policy, cmd.Version+1)
	f.continuousQuery(`SELECT p.state='paused' AND p.removal_until IS NULL AND t.next_due IS NULL
		FROM candy_monitor_policies p JOIN candy_monitor_targets t ON t.policy_id=p.id WHERE p.id=$1`, other)
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_membership_guards")
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_runs")
	stop.OperationID = uuid.NewString()
	f.apply(stop)
	// A lost response retried after another stop only returns the first ID.
	require.Equal(t, f.policy, f.apply(cmd))
	f.continuousQuery("SELECT NOT enabled AND version=$1 FROM candy_monitor_settings", cmd.StartSiteVersion+2)
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_policies WHERE state='enabled'")
	noConsent := cmd
	noConsent.StartSiteVersion = 0
	_, _, err := f.second.Replay(ctx, workerOwner, noConsent)
	require.ErrorIs(t, err, candy.ErrConflict)
}

func TestCandyMonitorStartSiteLegacyConsent(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.policy = f.apply(f.preview("save-policy"))
	f.plan.Start = true
	alreadyEnabled := f.preview("enable")
	alreadyEnabled.StartSiteVersion = f.plan.SiteVersion
	_, err := f.first.Apply(ctx, workerOwner, alreadyEnabled, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.continuousQuery("SELECT state='draft' FROM candy_monitor_policies")
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	cmd := legacyStartSitePreview(t, f)
	grant := f.plan
	f.plan.Start = false
	plain := f.preview("enable")
	legacy := f.plan
	require.NotEqual(t, monitorPreviewDigest(legacy), monitorPreviewDigest(grant))
	c := legacy.Checks[0]
	require.Equal(t, monitorDigest(legacy.PolicyID, legacy.Version, legacy.Config, []string{legacy.Config.Model},
		[][3]int64{{c.AccountID, c.AccountGeneration, c.GroupGeneration}}, legacy.Mode, legacy.SiteVersion,
		int64(0), int64(0), service.AdminComplianceVersion), monitorPreviewDigest(legacy))
	_, err = f.first.Apply(ctx, workerOwner, plain, legacy)
	require.ErrorIs(t, err, candy.ErrConflict)
	forged := cmd
	forged.PreviewID = plain.PreviewID
	_, err = f.second.Apply(ctx, workerOwner, forged, legacy)
	require.ErrorIs(t, err, candy.ErrConflict)
	_, err = f.second.Apply(ctx, workerOwner, forged, grant)
	require.ErrorIs(t, err, candy.ErrConflict)
	forged = cmd
	forged.StartSiteVersion = 0
	_, err = f.first.Apply(ctx, workerOwner, forged, grant)
	require.ErrorIs(t, err, candy.ErrConflict)
	forged.StartSiteVersion = cmd.StartSiteVersion + 1
	_, err = f.first.Apply(ctx, workerOwner, forged, grant)
	require.ErrorIs(t, err, candy.ErrConflict)
	forged = cmd
	forged.Op = "arm-removal"
	_, err = f.first.Apply(ctx, workerOwner, forged, grant)
	require.ErrorIs(t, err, candy.ErrInvalid)
	_, err = f.first.Apply(ctx, workerOther, cmd, grant)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.continuousQuery("SELECT NOT enabled AND version=$1 FROM candy_monitor_settings", cmd.StartSiteVersion)
	// The target is a draft. The next stop advances only the site version.
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	_, err = f.second.Apply(ctx, workerOwner, cmd, grant)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.continuousQuery("SELECT NOT enabled AND version=$1 FROM candy_monitor_settings", cmd.StartSiteVersion+1)
	f.continuousQuery("SELECT state='draft' AND version=$1 FROM candy_monitor_policies", cmd.Version)
}

func TestCandyMonitorStartSiteRejectsContinuous(t *testing.T) {
	f := newCandyWorkerFixture(t)
	cfg := continuousEvidenceJob(1, "none", 3, false).Config
	f.policy = f.apply(f.continuousPreview(cfg, false))
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	cmd := legacyStartSitePreview(t, f)
	_, err := f.first.Apply(t.Context(), workerOwner, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.continuousQuery("SELECT NOT enabled AND version=$1 FROM candy_monitor_settings", cmd.StartSiteVersion)
	f.continuousQuery("SELECT state='draft' AND version=$1 FROM candy_monitor_policies", cmd.Version)
}

func TestCandyMonitorStartSiteLegacyRollback(t *testing.T) {
	ctx, f := t.Context(), newCandyWorkerFixture(t)
	f.activate()
	f.apply(candy.MonitorCommand{Op: "emergency-stop", OperationID: uuid.NewString()})
	cmd := legacyStartSitePreview(t, f)
	noBudget, preview := f.plan, *f.plan.Preview
	preview.Estimated7d = 0
	noBudget.Preview = &preview
	_, err := f.first.Apply(ctx, workerOwner, cmd, noBudget)
	require.ErrorIs(t, err, candy.ErrConflict)
	// This check fails inside activateMonitorPolicy after the site write.
	f.exec("DELETE FROM account_groups WHERE account_id=$1", f.account)
	_, err = f.second.Apply(ctx, workerOwner, cmd, f.plan)
	require.ErrorIs(t, err, candy.ErrConflict)
	f.continuousQuery("SELECT NOT enabled AND version=$1 FROM candy_monitor_settings", cmd.StartSiteVersion)
	f.continuousQuery("SELECT state='paused' AND version=$1 FROM candy_monitor_policies", cmd.Version)
	f.continuousQuery("SELECT count(*)=1 FROM candy_monitor_previews WHERE id=$1", cmd.PreviewID)
	f.continuousQuery("SELECT count(*)=0 FROM candy_monitor_operations WHERE operation_id=$1", cmd.OperationID)
	f.continuousQuery("SELECT count(*)=1 FROM candy_monitor_events WHERE kind='update-settings'")
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.account, workerGroup)
	fresh := legacyStartSitePreview(t, f)
	require.Equal(t, f.policy, f.apply(fresh))
}
