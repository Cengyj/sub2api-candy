-- A disconnected process must be able to distinguish "never protected"
-- from "a newer process may have removed this binding". Keep the small,
-- monotone set apart from the frequently written heartbeat table. There
-- is intentionally no foreign key or TTL: an old socket can outlive both.
CREATE TABLE IF NOT EXISTS candy_monitor_guard_history (
    group_id BIGINT PRIMARY KEY CHECK (group_id > 0)
);

CREATE OR REPLACE FUNCTION candy_monitor_remember_protected_groups()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO candy_monitor_guard_history(group_id)
        SELECT DISTINCT gid FROM unnest(NEW.group_ids) AS u(gid)
        ORDER BY gid ON CONFLICT DO NOTHING;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS candy_monitor_remember_groups ON candy_monitor_guard_instances;
CREATE TRIGGER candy_monitor_remember_groups
    AFTER INSERT OR UPDATE OF group_ids ON candy_monitor_guard_instances
    FOR EACH ROW WHEN (cardinality(NEW.group_ids)>0)
    EXECUTE FUNCTION candy_monitor_remember_protected_groups();

-- Include an interrupted deployment and already resolved actions on upgrade.
INSERT INTO candy_monitor_guard_history(group_id)
    SELECT unnest(group_ids) FROM candy_monitor_guard_instances
    UNION SELECT group_id FROM candy_monitor_membership_guards
    UNION SELECT group_id FROM candy_monitor_guard_sync
    UNION SELECT group_id FROM candy_monitor_actions
    ORDER BY 1 ON CONFLICT DO NOTHING;
