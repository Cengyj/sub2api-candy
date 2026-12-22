-- The nullable origin lives on the report itself. Expiring a monitor job
-- must never turn an automatic report into a manually executable one.
ALTER TABLE candy_evaluation_reports ADD COLUMN IF NOT EXISTS monitor_run_id BIGINT CHECK (monitor_run_id > 0);
CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_evaluation_monitor_run
    ON candy_evaluation_reports (monitor_run_id) WHERE monitor_run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_candy_evaluation_history_manual
    ON candy_evaluation_reports (account_id,admin_id,created_at DESC,id DESC) WHERE monitor_run_id IS NULL;

-- The singleton also serializes short scheduling and authorization decisions.
-- No lock or transaction is held during a provider or Redis call.
CREATE TABLE IF NOT EXISTS candy_monitor_settings (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    allow_removal BOOLEAN NOT NULL DEFAULT FALSE,
    allow_auto_restore BOOLEAN NOT NULL DEFAULT FALSE,
    daily_budget INTEGER NOT NULL DEFAULT 80 CHECK (daily_budget BETWEEN 1 AND 10000),
    account_budget INTEGER NOT NULL DEFAULT 8 CHECK (account_budget BETWEEN 1 AND 100),
    concurrency INTEGER NOT NULL DEFAULT 2 CHECK (concurrency BETWEEN 1 AND 8),
    CHECK (enabled OR NOT allow_removal),
    CHECK (allow_removal OR NOT allow_auto_restore)
);
INSERT INTO candy_monitor_settings(singleton) VALUES(TRUE) ON CONFLICT DO NOTHING;

-- Owner IDs and original relationships intentionally outlive deleted users,
-- accounts and groups. A reference alone never authorizes access or dispatch.
CREATE TABLE IF NOT EXISTS candy_monitor_policies (
    id BIGSERIAL PRIMARY KEY,
    admin_id BIGINT NOT NULL,
    group_id BIGINT NOT NULL CHECK(group_id>=0),
    name VARCHAR(64) NOT NULL,
    grant_epoch BIGINT NOT NULL DEFAULT 0,
    compliance_version TEXT NOT NULL DEFAULT 'v2026.06.10',
    version BIGINT NOT NULL DEFAULT 1,
    state TEXT NOT NULL CHECK (state IN ('draft','enabled','paused','expired')),
    config JSONB NOT NULL,
    run_mode TEXT NOT NULL,
    expires_at TIMESTAMPTZ,
    removal_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_policies_admin ON candy_monitor_policies(admin_id,id DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_active_policy ON candy_monitor_policies(id) WHERE state='enabled';
CREATE TABLE IF NOT EXISTS candy_monitor_revisions (
    policy_id BIGINT NOT NULL REFERENCES candy_monitor_policies(id),
    version BIGINT NOT NULL,
    config JSONB NOT NULL,
    run_mode TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(policy_id,version)
);

CREATE TABLE IF NOT EXISTS candy_monitor_targets (
    policy_id BIGINT NOT NULL REFERENCES candy_monitor_policies(id),
    account_id BIGINT NOT NULL,
    account_generation BIGINT NOT NULL,
    group_generation BIGINT NOT NULL,
    upstream_model VARCHAR(128) NOT NULL,
    next_due TIMESTAMPTZ,
    sequence BIGINT NOT NULL DEFAULT 0,
    evidence JSONB,
    last_attempt JSONB,
    last_valid JSONB,
    last_sequence BIGINT NOT NULL DEFAULT 0,
    decision TEXT NOT NULL DEFAULT 'none',
    streak INTEGER NOT NULL DEFAULT 0,
    reason VARCHAR(96) NOT NULL DEFAULT '',
    action_id BIGINT,
    PRIMARY KEY (policy_id,account_id)
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_targets_account ON candy_monitor_targets(account_id,policy_id);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_targets_due ON candy_monitor_targets(next_due,policy_id,account_id) WHERE next_due IS NOT NULL;

CREATE TABLE IF NOT EXISTS candy_monitor_runs (
    id BIGSERIAL PRIMARY KEY,
    admin_id BIGINT NOT NULL,
    policy_id BIGINT NOT NULL REFERENCES candy_monitor_policies(id),
    policy_name VARCHAR(64) NOT NULL,
    version BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    group_id BIGINT NOT NULL,
    action_id BIGINT,
    sequence BIGINT NOT NULL,
    capacity_accounts BIGINT[] NOT NULL DEFAULT '{}',
    capacity_groups BIGINT[] NOT NULL DEFAULT '{}',
    origin TEXT NOT NULL CHECK (origin IN ('scheduled','once','retest')),
    scheduled_for TIMESTAMPTZ NOT NULL,
    window_end TIMESTAMPTZ NOT NULL,
    latest_start TIMESTAMPTZ NOT NULL,
    retry_at TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending','running','cancelling','completed','cancelled','skipped','failed','expired')),
    reason VARCHAR(96) NOT NULL DEFAULT '',
    report_id UUID UNIQUE,
    token UUID,
    lease_until TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    result JSONB,
    decision TEXT NOT NULL DEFAULT 'none',
    streak INTEGER NOT NULL DEFAULT 0,
    CHECK ((status IN ('running','cancelling')) = (lease_until IS NOT NULL)),
    CHECK ((status IN ('running','cancelling')) = (token IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_monitor_period
    ON candy_monitor_runs(policy_id,version,account_id,scheduled_for) WHERE origin <> 'once';
CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_monitor_inflight
    ON candy_monitor_runs(account_id) WHERE status IN ('running','cancelling');
CREATE INDEX IF NOT EXISTS idx_candy_monitor_pending ON candy_monitor_runs(retry_at,id) WHERE status='pending';
CREATE INDEX IF NOT EXISTS idx_candy_monitor_leases ON candy_monitor_runs(lease_until,id) WHERE lease_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_runs_admin ON candy_monitor_runs(admin_id,id DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_runs_history ON candy_monitor_runs(policy_id,account_id,id DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_runs_account_time ON candy_monitor_runs(account_id,scheduled_for DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_runs_ended ON candy_monitor_runs(finished_at) WHERE finished_at IS NOT NULL;

-- Each row is one potential provider call. Unknown attempts remain charged.
CREATE TABLE IF NOT EXISTS candy_monitor_reservations (
    run_id BIGINT NOT NULL REFERENCES candy_monitor_runs(id) ON DELETE CASCADE,
    number SMALLINT NOT NULL CHECK(number BETWEEN 1 AND 20),
    account_id BIGINT NOT NULL,
    policy_id BIGINT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('reserved','uncertain','confirmed')),
    release_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY(run_id,number)
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_budget ON candy_monitor_reservations(release_at);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_budget_account ON candy_monitor_reservations(account_id,release_at);

CREATE TABLE IF NOT EXISTS candy_monitor_actions (
    id BIGSERIAL PRIMARY KEY,
    policy_id BIGINT NOT NULL,
    policy_name VARCHAR(64) NOT NULL,
    admin_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    group_id BIGINT NOT NULL,
    account_generation BIGINT NOT NULL,
    group_generation BIGINT NOT NULL,
    version BIGINT NOT NULL DEFAULT 1,
    state TEXT NOT NULL CHECK (state IN ('removed','conflict','taken_over','restored')),
    sync TEXT NOT NULL DEFAULT 'pending' CHECK (sync IN ('pending','snapshot','synced','timeout')),
    reason VARCHAR(96) NOT NULL DEFAULT '',
    original_priority INTEGER NOT NULL,
    original_created_at TIMESTAMPTZ NOT NULL,
    removed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    restored_at TIMESTAMPTZ,
    retest_until TIMESTAMPTZ,
    auto_restore_until TIMESTAMPTZ,
    decision TEXT NOT NULL DEFAULT 'none',
    streak INTEGER NOT NULL DEFAULT 0,
    evidence_run_ids BIGINT[] NOT NULL,
    retained_group_ids BIGINT[] NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_monitor_action_open
    ON candy_monitor_actions(account_id) WHERE state IN ('removed','conflict');
CREATE INDEX IF NOT EXISTS idx_candy_monitor_actions_group ON candy_monitor_actions(group_id,removed_at DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_actions_policy ON candy_monitor_actions(policy_id,account_id);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_actions_admin ON candy_monitor_actions(admin_id,id DESC);

CREATE TABLE IF NOT EXISTS candy_monitor_events (
    id BIGSERIAL PRIMARY KEY,
    admin_id BIGINT NOT NULL,
    policy_id BIGINT,
    account_id BIGINT,
    action_id BIGINT,
    run_id BIGINT,
    kind VARCHAR(64) NOT NULL,
    reason VARCHAR(96) NOT NULL DEFAULT '',
    detail JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_events_action ON candy_monitor_events(action_id,id DESC);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_events_run ON candy_monitor_events(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_candy_monitor_events_created ON candy_monitor_events(created_at);

CREATE TABLE IF NOT EXISTS candy_monitor_operations (
    operation_id UUID PRIMARY KEY,
    admin_id BIGINT NOT NULL,
    digest TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_operations_created ON candy_monitor_operations(created_at);
CREATE TABLE IF NOT EXISTS candy_monitor_previews (
    id UUID PRIMARY KEY,
    admin_id BIGINT NOT NULL,
    digest TEXT NOT NULL,
    grant_epoch BIGINT NOT NULL DEFAULT 0,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_previews_expiry ON candy_monitor_previews(expires_at);

-- A revoke-then-regrant between worker ticks must still invalidate every
-- earlier grant. This ledger has no dependencies on the scheduler locks.
CREATE TABLE IF NOT EXISTS candy_monitor_authority (
    admin_id BIGINT PRIMARY KEY,
    epoch BIGINT NOT NULL CHECK(epoch > 0)
);
CREATE OR REPLACE FUNCTION candy_monitor_revoke_authority() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    actor BIGINT;
    key_suffix TEXT;
BEGIN
    IF TG_TABLE_NAME = 'users' THEN
        IF OLD.role <> 'admin' OR OLD.status <> 'active' OR OLD.deleted_at IS NOT NULL THEN
            RETURN NULL;
        END IF;
        IF TG_OP = 'UPDATE' AND NEW.role = 'admin' AND NEW.status = 'active' AND NEW.deleted_at IS NULL THEN
            RETURN NULL;
        END IF;
        actor := OLD.id;
    ELSE
        IF TG_OP = 'UPDATE' AND NEW.key = OLD.key AND NEW.value IS NOT DISTINCT FROM OLD.value THEN
            RETURN NULL;
        END IF;
        key_suffix := substring(OLD.key FROM '^admin_compliance_acknowledgement:([1-9][0-9]{0,18})$');
        IF key_suffix IS NULL OR key_suffix::numeric > 9223372036854775807 THEN RETURN NULL; END IF;
        actor := key_suffix::bigint;
    END IF;
    INSERT INTO candy_monitor_authority AS m (admin_id,epoch) VALUES(actor,1)
        ON CONFLICT (admin_id) DO UPDATE SET epoch=m.epoch+1;
    RETURN NULL;
END;
$$;
DROP TRIGGER IF EXISTS trg_candy_monitor_admin_revoked ON users;
CREATE TRIGGER trg_candy_monitor_admin_revoked
    AFTER UPDATE OF role,status,deleted_at OR DELETE ON users
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_revoke_authority();
DROP TRIGGER IF EXISTS trg_candy_monitor_ack_revoked ON settings;
CREATE TRIGGER trg_candy_monitor_ack_revoked
    AFTER UPDATE OF key,value OR DELETE ON settings
    FOR EACH ROW WHEN (OLD.key LIKE 'admin_compliance_acknowledgement:%')
    EXECUTE FUNCTION candy_monitor_revoke_authority();
