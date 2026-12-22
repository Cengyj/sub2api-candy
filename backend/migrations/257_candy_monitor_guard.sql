-- A row describes a process start, not a hostname. Only live rows count.
CREATE TABLE IF NOT EXISTS candy_monitor_guard_instances (
    instance_id TEXT PRIMARY KEY,
    protocol TEXT NOT NULL,
    run_mode TEXT NOT NULL DEFAULT 'standard' CHECK (run_mode IN ('standard','simple_shared','simple_isolated')),
    group_ids BIGINT[] NOT NULL,
    replicas INTEGER NOT NULL CHECK (replicas BETWEEN 0 AND 256),
    attested BOOLEAN NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    CHECK (run_mode='standard' OR cardinality(group_ids)=0)
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_guard_expiry
    ON candy_monitor_guard_instances (expires_at);

-- A restore replaces the removal's generation. Independent of action.version:
-- authorization/retest edits never make old acknowledgements current again.
CREATE TABLE IF NOT EXISTS candy_monitor_guard_sync (
    action_id BIGINT PRIMARY KEY REFERENCES candy_monitor_actions(id) ON DELETE CASCADE,
    revision BIGSERIAL UNIQUE NOT NULL,
    account_id BIGINT NOT NULL,
    group_id BIGINT NOT NULL,
    affected BIGINT[] NOT NULL,
    account_generation BIGINT NOT NULL,
    group_generation BIGINT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    due_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempts INTEGER NOT NULL DEFAULT 0,
    last_failure TEXT NOT NULL DEFAULT '',
    lease_owner TEXT,
    lease_until TIMESTAMPTZ,
    snapshot_at TIMESTAMPTZ,
    synced_at TIMESTAMPTZ,
    CHECK (cardinality(affected) BETWEEN 1 AND 256 AND group_id=ANY(affected) AND 0<ALL(affected)),
    CHECK ((lease_owner IS NULL) = (lease_until IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_guard_due
    ON candy_monitor_guard_sync (due_at,action_id) WHERE synced_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_guard_group
    ON candy_monitor_guard_sync (group_id) WHERE synced_at IS NULL;

CREATE TABLE IF NOT EXISTS candy_monitor_guard_acks (
    action_id BIGINT NOT NULL REFERENCES candy_monitor_guard_sync(action_id) ON DELETE CASCADE,
    instance_id TEXT NOT NULL REFERENCES candy_monitor_guard_instances(instance_id) ON DELETE CASCADE,
    revision BIGINT NOT NULL,
    confirmed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (action_id, instance_id)
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_guard_ack_instance
    ON candy_monitor_guard_acks (instance_id);
