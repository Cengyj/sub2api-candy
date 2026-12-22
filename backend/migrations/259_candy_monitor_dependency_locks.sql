-- Admission and capacity checks share the live account/group rows. Foreign
-- keys take compatible KEY SHARE locks, so serialize new inbound references
-- separately until the decision transaction commits. Keep unrelated writes,
-- request counters, usage logs and heartbeats off this path.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION candy_monitor_dependency_key(kind text, object_id bigint)
RETURNS bigint LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT hashtextextended('candy_monitor_dependency:' || $1 || ':' || $2::text, 0);
$$;

CREATE OR REPLACE FUNCTION candy_monitor_new_dependency()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    kind text := 'group';
    targets bigint[];
    target bigint;
BEGIN
    IF TG_TABLE_NAME = 'accounts' THEN
        kind := 'account';
        targets := ARRAY[NEW.parent_account_id];
    ELSIF TG_TABLE_NAME = 'groups' THEN
        targets := ARRAY[NEW.fallback_group_id, NEW.fallback_group_id_on_invalid_request];
    ELSE
        targets := ARRAY[NEW.group_id];
    END IF;
    FOREACH target IN ARRAY targets LOOP
        IF target IS NOT NULL AND NOT pg_try_advisory_xact_lock_shared(candy_monitor_dependency_key(kind, target)) THEN
            RAISE EXCEPTION USING ERRCODE = '55P03', MESSAGE = 'capacity decision in progress';
        END IF;
    END LOOP;
    RETURN NEW;
END;
$$;

-- Removing or disabling a dependency only relaxes the conservative check.
-- Restore/enable operations must use the same protocol as fresh inserts.
DROP TRIGGER IF EXISTS candy_monitor_dependency ON api_keys;
CREATE TRIGGER candy_monitor_dependency
    BEFORE INSERT OR UPDATE OF group_id, deleted_at ON api_keys
    FOR EACH ROW WHEN (NEW.group_id IS NOT NULL AND NEW.deleted_at IS NULL)
    EXECUTE FUNCTION candy_monitor_new_dependency();

DROP TRIGGER IF EXISTS candy_monitor_dependency ON channel_groups;
CREATE TRIGGER candy_monitor_dependency
    BEFORE INSERT OR UPDATE OF group_id ON channel_groups
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_new_dependency();

DROP TRIGGER IF EXISTS candy_monitor_dependency ON composite_model_routes;
CREATE TRIGGER candy_monitor_dependency
    BEFORE INSERT OR UPDATE OF group_id, enabled, deleted_at ON composite_model_routes
    FOR EACH ROW WHEN (NEW.enabled AND NEW.deleted_at IS NULL)
    EXECUTE FUNCTION candy_monitor_new_dependency();

DROP TRIGGER IF EXISTS candy_monitor_dependency ON groups;
CREATE TRIGGER candy_monitor_dependency
    BEFORE INSERT OR UPDATE OF fallback_group_id, fallback_group_id_on_invalid_request, deleted_at ON groups
    FOR EACH ROW WHEN (NEW.deleted_at IS NULL AND
                       (NEW.fallback_group_id IS NOT NULL OR NEW.fallback_group_id_on_invalid_request IS NOT NULL))
    EXECUTE FUNCTION candy_monitor_new_dependency();

DROP TRIGGER IF EXISTS candy_monitor_dependency ON accounts;
CREATE TRIGGER candy_monitor_dependency
    BEFORE INSERT OR UPDATE OF parent_account_id, deleted_at ON accounts
    FOR EACH ROW WHEN (NEW.parent_account_id IS NOT NULL AND NEW.deleted_at IS NULL)
    EXECUTE FUNCTION candy_monitor_new_dependency();
