//go:build integration

package repository

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service/candy"
	"github.com/stretchr/testify/require"
)

func newContinuousRotationFixture(t *testing.T, kind string) (*continuousControlFixture, map[string]any) {
	t.Helper()
	f := newContinuousControlFixture(t, kind, "standard", false, false)
	credentials := map[string]any{
		"chatgpt_account_id": "unit-tenant", "chatgpt_user_id": "unit-user",
		"access_token": "unit-a", "refresh_token": "unit-b", "id_token": "unit-c",
		"_token_version": int64(1), "expires_at": "2037-03-01T00:00:00Z",
		"plan_type": "plus", "subscription_expires_at": "2037-03-31T00:00:00Z",
		"model_mapping": map[string]string{"model": "upstream"},
	}
	raw, err := json.Marshal(credentials)
	require.NoError(t, err)
	f.exec(`UPDATE accounts SET type='oauth', credentials=$2::jsonb WHERE id=$1`, f.job.AccountID, raw)
	f.exec(`UPDATE candy_monitor_targets SET account_generation=(SELECT generation FROM candy_monitor_membership_versions
		WHERE kind='account' AND object_id=$1) WHERE account_id=$1`, f.job.AccountID)
	f.activate()
	f.exec(`UPDATE candy_monitor_targets SET evidence='{"streak":2}',streak=2 WHERE action_id=$1`, f.job.ActionID)
	f.exec(`UPDATE candy_monitor_actions SET streak=2 WHERE id=$1`, f.job.ActionID)
	return f, credentials
}

// Use the real refresh CAS and its atomic outbox insert. The same connection
// is then reused to verify neither successful nor skipped writes leave a mark.
func (f *continuousControlFixture) rotate(current, replacement map[string]any, want bool) {
	f.t.Helper()
	repo := newAccountRepositoryWithSQL(nil, f.tx, nil)
	applied, err := repo.UpdateOpenAIOAuthCredentialsIfUnchanged(f.t.Context(), f.job.AccountID, current, nil, replacement)
	require.NoError(f.t, err)
	require.Equal(f.t, want, applied)
	f.check(`SELECT COALESCE(current_setting('sub2api.candy_refresh_account',TRUE),'')=''`)
}

func (f *continuousControlFixture) requireMaintenanceReset() {
	f.t.Helper()
	require.NoError(f.t, reconcileContinuousControls(f.t.Context(), f.tx))
	f.check(`SELECT x.state='removed' AND NOT t.manual_override AND t.account_generation=v.generation
		AND x.account_generation=v.generation AND x.streak=0 AND t.streak=0 AND t.evidence IS NULL
		AND t.decision='none' AND x.decision='none' AND t.next_due=NOW()+interval '120 seconds'
		FROM candy_monitor_actions x JOIN candy_monitor_targets t ON t.action_id=x.id
		JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
		WHERE x.id=$1`, f.job.ActionID)
}

func TestCandyContinuousControlMaintenance(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind, func(t *testing.T) {
			f, original := newContinuousRotationFixture(t, kind)
			first := maps.Clone(original)
			first["access_token"], first["expires_at"] = "unit-rotated", "2037-03-02T00:00:00Z"
			f.rotate(original, first, true)
			second := maps.Clone(first)
			second["refresh_token"], second["id_token"], second["_token_version"] = "new-unit-b", "new-unit-c", int64(2)
			f.rotate(first, second, true)
			f.exec(`UPDATE accounts SET extra=extra||'{"model_rate_limits":{"model":{"rate_limit_reset_at":"2037-03-02T00:00:00Z"}}}'::jsonb,
				updated_at=NOW() WHERE id=$1`, f.job.AccountID)
			f.check(`SELECT v.generation=x.account_generation+3 AND m.generation=v.generation
				FROM candy_monitor_actions x JOIN candy_monitor_control_maintenance m ON m.action_id=x.id
				JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
				WHERE x.id=$1`, f.job.ActionID)
			require.ErrorIs(t, f.apply(), candy.ErrConflict, "an old proof must not survive maintenance")
			f.requireMaintenanceReset()
			f.exec(`UPDATE accounts SET extra=extra-'model_rate_limits' WHERE id=$1`, f.job.AccountID)
			f.requireMaintenanceReset()
			f.restore()
		})
	}
}

func TestCandyContinuousControlMaintenanceSubscriptionRenewal(t *testing.T) {
	for _, kind := range []string{"pause", "move"} {
		t.Run(kind, func(t *testing.T) {
			f, original := newContinuousRotationFixture(t, kind)
			renewed := maps.Clone(original)
			renewed["subscription_expires_at"] = "2037-04-30T00:00:00Z"
			renewed["access_token"], renewed["_token_version"] = "unit-renewed", int64(2)
			f.rotate(original, renewed, true)
			require.ErrorIs(t, f.apply(), candy.ErrConflict, "a renewal cannot reuse the preceding proof")
			f.requireMaintenanceReset()
			f.restore()
		})
	}
}

func TestCandyContinuousControlMaintenanceDefersInflight(t *testing.T) {
	f := newContinuousControlFixture(t, "move", "standard", false, false)
	f.activate()
	j := f.job
	f.exec(`INSERT INTO candy_monitor_runs(admin_id,policy_id,policy_name,version,account_id,group_id,action_id,
		sequence,origin,scheduled_for,window_end,latest_start,retry_at,status)
		VALUES($1,$2,'test',1,$3,$4,$5,3,'retest',NOW(),NOW()+interval '120 seconds',NOW(),NOW(),'pending')`,
		j.AdminID, j.PolicyID, j.AccountID, j.GroupID, j.ActionID)
	f.exec(`UPDATE accounts SET extra=extra||'{"model_rate_limits":{"model":{}}}'::jsonb WHERE id=$1`, j.AccountID)
	require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
	f.check(`SELECT x.state='removed' AND t.account_generation=x.account_generation
		AND t.account_generation<v.generation AND NOT t.manual_override
		FROM candy_monitor_actions x JOIN candy_monitor_targets t ON t.action_id=x.id
		JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
		WHERE x.id=$1`, j.ActionID)
	f.exec("UPDATE candy_monitor_runs SET status='cancelled' WHERE action_id=$1", j.ActionID)
	f.requireMaintenanceReset()
	f.restore()
}

func TestCandyContinuousControlMaintenanceCannotMaskEdits(t *testing.T) {
	for _, edit := range []string{
		"manual token", "missed CAS", "unchanged CAS", "tenant", "user", "model", "routing", "ABA", "repeat pause", "mixed limits",
		"manual subscription", "account expiry", "plan change", "removed subscription", "privacy",
	} {
		t.Run(edit, func(t *testing.T) {
			f, original := newContinuousRotationFixture(t, "pause")
			changed := maps.Clone(original)
			changed["access_token"] = "unit-rotated"
			switch edit {
			case "manual token", "missed CAS", "unchanged CAS":
				if edit == "missed CAS" {
					f.rotate(changed, original, false)
				}
				if edit == "unchanged CAS" {
					f.rotate(original, original, true)
				}
				f.exec(`UPDATE accounts SET credentials=credentials||'{"access_token":"unit-rotated"}'::jsonb WHERE id=$1`, f.job.AccountID)
			case "ABA", "repeat pause":
				f.rotate(original, changed, true)
				if edit == "ABA" {
					f.exec("UPDATE accounts SET priority=priority+1 WHERE id=$1", f.job.AccountID)
					f.exec("UPDATE accounts SET priority=priority-1 WHERE id=$1", f.job.AccountID)
				} else {
					f.exec("UPDATE accounts SET schedulable=FALSE WHERE id=$1", f.job.AccountID)
				}
			case "mixed limits":
				f.exec(`UPDATE accounts SET extra=extra||'{"model_rate_limits":{},"privacy_mode":"training_off"}'::jsonb WHERE id=$1`, f.job.AccountID)
				changed = original
			case "manual subscription":
				changed = maps.Clone(original)
				changed["subscription_expires_at"] = "2037-04-30T00:00:00Z"
				f.exec(`UPDATE accounts SET credentials=credentials||'{"subscription_expires_at":"2037-04-30T00:00:00Z"}'::jsonb WHERE id=$1`, f.job.AccountID)
			case "account expiry":
				f.exec(`UPDATE accounts SET expires_at=NOW()+interval '1 month' WHERE id=$1`, f.job.AccountID)
				changed = original
			case "plan change":
				changed["plan_type"], changed["subscription_expires_at"] = "pro", "2037-04-30T00:00:00Z"
				f.rotate(original, changed, true)
			case "removed subscription":
				delete(changed, "subscription_expires_at")
				f.rotate(original, changed, true)
			case "privacy":
				// UpdateExtra is shared with manual edits. Privacy also
				// controls eligibility in groups requiring training opt-out.
				f.rotate(original, changed, true)
				f.exec(`UPDATE accounts SET extra=extra||'{"privacy_mode":"training_off"}'::jsonb WHERE id=$1`, f.job.AccountID)
			default:
				key := map[string]string{"tenant": "chatgpt_account_id", "user": "chatgpt_user_id", "model": "model_mapping", "routing": "base_url"}[edit]
				changed[key] = "different"
				f.rotate(original, changed, true)
			}
			// A subsequent legitimate refresh and cooldown do not bridge an
			// earlier unmarked generation, even if all values were restored.
			last := maps.Clone(changed)
			last["access_token"] = "unit-last"
			f.rotate(changed, last, true)
			f.exec(`UPDATE accounts SET extra=extra||'{"model_rate_limits":{"x":{}}}'::jsonb WHERE id=$1`, f.job.AccountID)
			require.NoError(t, reconcileContinuousControls(t.Context(), f.tx))
			f.check(`SELECT x.state='taken_over' AND t.manual_override AND t.action_id IS NULL
				AND t.next_due IS NULL AND NOT a.schedulable
				FROM candy_monitor_actions x JOIN candy_monitor_targets t USING(policy_id,account_id)
				JOIN accounts a ON a.id=x.account_id WHERE x.id=$1`, f.job.ActionID)
			require.ErrorIs(t, f.apply(), candy.ErrConflict)
		})
	}
}

func TestCandyContinuousControlMaintenanceOutboxFailureRollsBack(t *testing.T) {
	f, original := newContinuousRotationFixture(t, "pause")
	replacement := maps.Clone(original)
	replacement["access_token"] = "unit-new"
	f.exec("SAVEPOINT failed_refresh")
	f.exec(`CREATE TEMP TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING DEFAULTS,
		CHECK(false)) ON COMMIT DROP`)
	repo := newAccountRepositoryWithSQL(nil, f.tx, nil)
	applied, err := repo.UpdateOpenAIOAuthCredentialsIfUnchanged(t.Context(), f.job.AccountID, original, nil, replacement)
	require.Error(t, err)
	require.False(t, applied)
	f.exec("ROLLBACK TO SAVEPOINT failed_refresh")
	f.check(`SELECT COALESCE(current_setting('sub2api.candy_refresh_account',TRUE),'')=''
		AND x.account_generation=v.generation AND NOT EXISTS (SELECT 1 FROM candy_monitor_control_maintenance m
			WHERE m.action_id=x.id) FROM candy_monitor_actions x
		JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
		WHERE x.id=$1`, f.job.ActionID)
	// The original snapshot must still match after the failed attempt.
	f.rotate(original, replacement, true)
	f.requireMaintenanceReset()
	f.restore()
}
