-- An old connection can outlive a policy, an action, or a replica lease.
-- Keep every account ever enrolled for automatic control and the exact
-- endpoints of past moves. Merely observing an account adds no row.
CREATE TABLE IF NOT EXISTS candy_monitor_control_accounts (
    account_id BIGINT PRIMARY KEY CHECK (account_id > 0),
    move_ids BIGINT[] NOT NULL DEFAULT '{}',
    affected BIGINT[] NOT NULL DEFAULT '{}',
    revision BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS candy_monitor_control_epoch (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    version BIGINT NOT NULL DEFAULT 0
);
INSERT INTO candy_monitor_control_epoch DEFAULT VALUES ON CONFLICT DO NOTHING;
ALTER TABLE candy_monitor_guard_instances
    ADD COLUMN IF NOT EXISTS control_ids BIGINT[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS control_epoch BIGINT NOT NULL DEFAULT 0;

-- Account admission takes effect on commit. Rebuilding Redis is independent
-- of admission, the outbox watermark and the lifetime of the control policy.
CREATE TABLE IF NOT EXISTS candy_monitor_control_sync (
    account_id BIGINT PRIMARY KEY CHECK (account_id>0),
    action_id BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    affected BIGINT[] NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    due_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempts INTEGER NOT NULL DEFAULT 0,
    lease_owner TEXT,
    lease_until TIMESTAMPTZ,
    last_failure TEXT NOT NULL DEFAULT '',
    confirmed_at TIMESTAMPTZ,
    CHECK (0=ANY(affected) AND 0<=ALL(affected)),
    CHECK ((lease_owner IS NULL)=(lease_until IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_candy_control_sync_due
    ON candy_monitor_control_sync(due_at,account_id) WHERE confirmed_at IS NULL;

-- A transactional counter orders changes by commit, even when several
-- policies enroll accounts at once. A duplicate enrollment is a no-op.
CREATE OR REPLACE FUNCTION candy_monitor_control_changed()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    UPDATE candy_monitor_control_epoch SET version=version+1
     WHERE singleton RETURNING version INTO NEW.revision;
    RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS candy_monitor_control_enrolled ON candy_monitor_control_accounts;
CREATE TRIGGER candy_monitor_control_enrolled
    AFTER INSERT ON candy_monitor_control_accounts
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_control_changed();
DROP TRIGGER IF EXISTS candy_monitor_control_modified ON candy_monitor_control_accounts;
CREATE TRIGGER candy_monitor_control_modified
    BEFORE UPDATE ON candy_monitor_control_accounts
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_control_changed();

-- Catalog invalidation covers the ungrouped/shared pool (0) and every
-- relevant group. Binding checks apply only to past move endpoints.
CREATE OR REPLACE FUNCTION candy_monitor_record_control_action()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    groups_changed BIGINT[];
    next_revision BIGINT;
BEGIN
    IF TG_OP='UPDATE' AND NEW.state=OLD.state THEN
        RETURN NULL;
    END IF;
    INSERT INTO candy_monitor_control_accounts(account_id) VALUES(NEW.account_id)
        ON CONFLICT DO NOTHING;
    groups_changed := ARRAY(
        SELECT gid FROM unnest(NEW.retained_group_ids ||
                               ARRAY[0::bigint,NEW.group_id,NEW.target_group_id]) AS u(gid) WHERE gid>=0
        UNION SELECT group_id FROM account_groups WHERE account_id=NEW.account_id
        ORDER BY 1
    );
    UPDATE candy_monitor_control_accounts AS c SET
        move_ids=CASE WHEN NEW.control_kind='move' THEN ARRAY(
            SELECT DISTINCT gid FROM unnest(c.move_ids || ARRAY[NEW.group_id,NEW.target_group_id]) AS u(gid)
             WHERE gid>0 ORDER BY gid
        ) ELSE c.move_ids END,
        affected=ARRAY(SELECT DISTINCT gid FROM unnest(c.affected || groups_changed) AS u(gid) ORDER BY gid)
    WHERE c.account_id=NEW.account_id RETURNING revision INTO next_revision;

    -- A restore or takeover can overtake a leased repair. Do not lose
    -- still-dirty groups, and never accept the prior revision's result.
    INSERT INTO candy_monitor_control_sync AS s(account_id,action_id,revision,affected)
        VALUES(NEW.account_id,NEW.id,next_revision,groups_changed)
        ON CONFLICT(account_id) DO UPDATE SET
            action_id=EXCLUDED.action_id,revision=EXCLUDED.revision,
            affected=CASE WHEN s.confirmed_at IS NULL THEN ARRAY(
                SELECT DISTINCT gid FROM unnest(s.affected || EXCLUDED.affected) AS u(gid) ORDER BY gid
            ) ELSE EXCLUDED.affected END,
            started_at=clock_timestamp(),due_at=clock_timestamp(),attempts=0,
            lease_owner=NULL,lease_until=NULL,last_failure='',confirmed_at=NULL;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS candy_monitor_record_control ON candy_monitor_actions;
CREATE TRIGGER candy_monitor_record_control
    AFTER INSERT OR UPDATE OF state ON candy_monitor_actions
    FOR EACH ROW WHEN (NEW.control_kind IN ('pause','move'))
    EXECUTE FUNCTION candy_monitor_record_control_action();

-- Also pick up an earlier deployment whose repair queue did not yet exist.
INSERT INTO candy_monitor_control_sync(account_id,action_id,revision,affected)
    SELECT c.account_id,x.id,c.revision,c.affected
    FROM candy_monitor_control_accounts c
    CROSS JOIN LATERAL (
        SELECT id FROM candy_monitor_actions
         WHERE account_id=c.account_id AND control_kind IN ('pause','move')
         ORDER BY id DESC LIMIT 1
    ) x
    WHERE c.revision>0 AND 0=ANY(c.affected)
    ON CONFLICT DO NOTHING;
