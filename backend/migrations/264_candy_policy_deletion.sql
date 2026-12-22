-- Keep the original policy, revisions and foreign keys for audited runs.
-- A client predating deletion must not be able to re-enable a tombstone.
ALTER TABLE candy_monitor_policies
    ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'candy_monitor_policies'::regclass
                   AND conname = 'candy_monitor_deleted_policy_inactive') THEN
        ALTER TABLE candy_monitor_policies
            ADD CONSTRAINT candy_monitor_deleted_policy_inactive
            CHECK (deleted_at IS NULL OR (state='paused' AND expires_at IS NULL AND removal_until IS NULL));
    END IF;
END;
$$;

-- A pre-upgrade binary can still save a paused policy during a rolling
-- upgrade. It cannot express an intentional removal of these new options.
-- This check is local to policy edits, never in the gateway request path.
CREATE OR REPLACE FUNCTION candy_monitor_check_policy_schema()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.deleted_at IS NOT NULL OR
       (((OLD.config ? 'account_type' AND NOT (NEW.config ? 'account_type')) OR
         (OLD.config ? 'recovery_mode' AND NOT (NEW.config ? 'recovery_mode'))) AND
        current_setting('sub2api.candy_policy_schema', true) IS DISTINCT FROM '2') THEN
        RAISE EXCEPTION 'incompatible candy policy update' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS trg_candy_monitor_policy_schema ON candy_monitor_policies;
CREATE TRIGGER trg_candy_monitor_policy_schema BEFORE UPDATE OF config, deleted_at ON candy_monitor_policies
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_check_policy_schema();

CREATE INDEX IF NOT EXISTS idx_candy_monitor_visible_policy
    ON candy_monitor_policies(admin_id, id DESC) WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_candy_monitor_disposition_revision
    ON candy_monitor_events(action_id, kind)
    WHERE kind IN ('restored', 'taken_over');
