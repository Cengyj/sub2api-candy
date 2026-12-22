-- Keep the bounded, snapshot-based policies intact. Continuous policies
-- carry their own action grant and account for their calls separately.
ALTER TABLE candy_monitor_actions
    ADD COLUMN IF NOT EXISTS control_kind TEXT NOT NULL DEFAULT '' CHECK (control_kind IN ('','pause','move')),
    ADD COLUMN IF NOT EXISTS target_group_id BIGINT NOT NULL DEFAULT 0 CHECK (target_group_id>=0),
    ADD COLUMN IF NOT EXISTS target_added BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS target_priority INTEGER,
    ADD COLUMN IF NOT EXISTS target_created_at TIMESTAMPTZ;
ALTER TABLE candy_monitor_targets
    ADD COLUMN IF NOT EXISTS manual_override BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE candy_monitor_reservations
    ADD COLUMN IF NOT EXISTS continuous BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_candy_monitor_once_admin_account
    ON candy_monitor_runs(admin_id,account_id,id DESC) WHERE origin='once';
CREATE INDEX IF NOT EXISTS idx_candy_monitor_open_target
    ON candy_monitor_runs(policy_id,account_id,version) WHERE status IN ('pending','running','cancelling');
CREATE INDEX IF NOT EXISTS idx_candy_monitor_incomplete_target
    ON candy_monitor_runs(policy_id,account_id,version,sequence DESC,id DESC)
    WHERE origin<>'once' AND status IN ('pending','running','cancelling');
CREATE INDEX IF NOT EXISTS idx_candy_monitor_finished_account
    ON candy_monitor_runs(account_id,finished_at DESC)
    WHERE started_at IS NOT NULL AND origin<>'once' AND finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_legacy_reservations
    ON candy_monitor_reservations(release_at,account_id,policy_id) WHERE NOT continuous;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_control_actions
    ON candy_monitor_actions(policy_id,account_id,account_generation)
    WHERE control_kind<>'' AND state IN ('removed','conflict');

-- An explicit second "stop scheduling" while a patrol owns a pause is
-- a human override too. The ordinary change trigger ignores identical
-- values. Do not count unrelated traffic, or the patrol's own transition.
CREATE OR REPLACE FUNCTION candy_monitor_repeat_pause() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM candy_monitor_actions WHERE account_id=NEW.id
               AND control_kind='pause' AND state='removed') THEN
        PERFORM candy_monitor_bump_membership('account',NEW.id);
    END IF;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS trg_candy_monitor_repeat_pause ON accounts;
CREATE TRIGGER trg_candy_monitor_repeat_pause
    AFTER UPDATE OF schedulable ON accounts
    FOR EACH ROW WHEN (NOT OLD.schedulable AND NOT NEW.schedulable)
    EXECUTE FUNCTION candy_monitor_repeat_pause();

-- Cleanup seeks by (timestamp,id) and retains only the specific evidence
-- required by unresolved controls and currently active streaks.
CREATE INDEX IF NOT EXISTS idx_candy_monitor_prune_runs
    ON candy_monitor_runs(finished_at,id) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_prune_events
    ON candy_monitor_events(created_at,id);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_action_evidence
    ON candy_monitor_actions USING GIN(evidence_run_ids);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_action_hold
    ON candy_monitor_actions(policy_id,account_id) WHERE state IN ('removed','conflict') OR sync<>'synced';
CREATE INDEX IF NOT EXISTS idx_candy_monitor_action_takeover
    ON candy_monitor_events(action_id,created_at) WHERE kind='taken_over';

-- A group configuration change invalidates a preflight. Unrelated members
-- joining the group do not. Keep the legacy all-members generation intact.
ALTER TABLE candy_monitor_membership_versions
    ADD COLUMN IF NOT EXISTS config_generation BIGINT NOT NULL DEFAULT 0;
CREATE OR REPLACE FUNCTION candy_monitor_group_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE display_fields TEXT[] := ARRAY['name','description','i18n','sort_order','updated_at'];
BEGIN
    IF TG_OP='UPDATE' AND (to_jsonb(OLD)-display_fields) IS NOT DISTINCT FROM (to_jsonb(NEW)-display_fields) THEN
        RETURN NULL;
    END IF;
    INSERT INTO candy_monitor_membership_versions AS v (kind,object_id,config_generation)
    VALUES ('group',OLD.id,1)
    ON CONFLICT (kind,object_id) DO UPDATE SET config_generation=v.config_generation+1;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS trg_candy_monitor_group_revision ON groups;
CREATE TRIGGER trg_candy_monitor_group_revision
    AFTER UPDATE OR DELETE ON groups FOR EACH ROW
    EXECUTE FUNCTION candy_monitor_group_revision();
