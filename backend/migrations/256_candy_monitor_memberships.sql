-- Version rows are created lazily. Missing means generation 0. No FK to the
-- live tables: deleting an object must not erase its tombstone or history.
CREATE TABLE IF NOT EXISTS candy_monitor_membership_versions (
    kind          TEXT NOT NULL CHECK (kind IN ('account', 'group')),
    object_id     BIGINT NOT NULL,
    generation    BIGINT NOT NULL DEFAULT 0 CHECK (generation >= 0),
    guarded       BOOLEAN NOT NULL DEFAULT FALSE,
    active_count  INTEGER NOT NULL DEFAULT 0 CHECK (active_count IN (0, 1)),
    edit_xid      BIGINT,
    created_xid   BIGINT,
    PRIMARY KEY (kind, object_id),
    CHECK (active_count = 0 OR guarded)
);

-- One live disposition per account and per source group. The controlling
-- policy keeps this row through removal and retesting, until takeover or
-- closure. permit_xid authorizes one exact statement in the caller's tx.
CREATE TABLE IF NOT EXISTS candy_monitor_membership_guards (
    account_id          BIGINT PRIMARY KEY,
    group_id            BIGINT NOT NULL UNIQUE,
    owner_id            BIGINT NOT NULL CHECK (owner_id > 0),
    account_generation  BIGINT NOT NULL,
    group_generation    BIGINT NOT NULL,
    priority            INTEGER NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL,
    phase               TEXT NOT NULL DEFAULT 'armed' CHECK (phase IN ('armed','removed','restored')),
    permit_xid          BIGINT
);

-- Authorization and revocation both invalidate older forms. Never clear
-- guarded: a form opened before authorization must fail after revocation.
CREATE OR REPLACE FUNCTION candy_monitor_guard_changed()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    enabling BOOLEAN := TG_OP = 'INSERT';
    target_account BIGINT := CASE WHEN enabling THEN NEW.account_id ELSE OLD.account_id END;
    target_group BIGINT := CASE WHEN enabling THEN NEW.group_id ELSE OLD.group_id END;
BEGIN
    UPDATE candy_monitor_membership_versions
       SET generation = generation + 1, guarded = TRUE,
           active_count = enabling::int, edit_xid = NULL, created_xid = NULL
     WHERE kind = 'account' AND object_id = target_account
       AND active_count <> enabling::int
       AND (NOT enabling OR generation + 1 = NEW.account_generation);
    IF NOT FOUND THEN
        RAISE EXCEPTION USING ERRCODE = 'CM002', MESSAGE = 'stale account membership version';
    END IF;
    UPDATE candy_monitor_membership_versions
       SET generation = generation + 1, guarded = TRUE,
           active_count = enabling::int, edit_xid = NULL, created_xid = NULL
     WHERE kind = 'group' AND object_id = target_group
       AND active_count <> enabling::int
       AND (NOT enabling OR generation + 1 = NEW.group_generation);
    IF NOT FOUND THEN
        RAISE EXCEPTION USING ERRCODE = 'CM002', MESSAGE = 'stale group membership version';
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_candy_monitor_guard_changed ON candy_monitor_membership_guards;
CREATE TRIGGER trg_candy_monitor_guard_changed
    AFTER INSERT OR DELETE ON candy_monitor_membership_guards
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_guard_changed();

-- The returned row is the result of the write, even when a concurrent
-- authorization committed while this statement waited for the version row.
CREATE OR REPLACE FUNCTION candy_monitor_bump_membership(object_kind TEXT, target_id BIGINT)
RETURNS candy_monitor_membership_versions LANGUAGE sql AS $$
    INSERT INTO candy_monitor_membership_versions AS v (kind, object_id, generation)
    VALUES ($1, $2, 1)
    ON CONFLICT (kind, object_id) DO UPDATE SET generation = v.generation + 1
    RETURNING *;
$$;

-- Runtime counters and quota samples change on normal traffic. Everything
-- else, including new routing or capability keys, remains versioned.
CREATE OR REPLACE FUNCTION candy_monitor_config_extra(value JSONB)
RETURNS JSONB LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof($1) = 'object' THEN $1 - ARRAY[
        'quota_used','quota_daily_used','quota_weekly_used',
        'quota_daily_start','quota_weekly_start','quota_daily_reset_at','quota_weekly_reset_at',
        'session_window_utilization','passive_usage_7d_reset','passive_usage_7d_utilization',
        'passive_usage_7d_oi_reset','passive_usage_7d_oi_utilization','passive_usage_sampled_at',
        'codex_usage_updated_at','codex_credits_snapshot','codex_referral_snapshot',
        'codex_reset_credit_snapshot','codex_primary_over_secondary_percent',
        'codex_primary_used_percent','codex_primary_reset_after_seconds','codex_primary_window_minutes',
        'codex_secondary_used_percent','codex_secondary_reset_after_seconds','codex_secondary_window_minutes',
        'codex_5h_reset_after_seconds','codex_5h_reset_at','codex_5h_used_percent','codex_5h_window_minutes',
        'codex_7d_reset_after_seconds','codex_7d_reset_at','codex_7d_used_percent','codex_7d_window_minutes',
        'upstream_billing_probe','grok_billing_snapshot','ollama_cloud_usage_snapshot',
        'openai_compact_checked_at','openai_compact_last_status','openai_compact_last_error'
    ]::text[] ELSE $1 END;
$$;

CREATE OR REPLACE FUNCTION candy_monitor_config_changed()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    v candy_monitor_membership_versions;
    display_fields TEXT[] := ARRAY['name','description','i18n','sort_order','updated_at'];
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO candy_monitor_membership_versions (kind, object_id, created_xid)
        VALUES (TG_ARGV[0], NEW.id, txid_current())
        ON CONFLICT (kind, object_id) DO NOTHING;
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF TG_ARGV[0] = 'account' THEN
            IF ROW(OLD.id, OLD.deleted_at, OLD.status, OLD.schedulable, OLD.platform, OLD.type,
                   OLD.credentials, OLD.proxy_id, OLD.proxy_fallback_origin_id, OLD.concurrency,
                   OLD.load_factor, OLD.priority, OLD.rate_multiplier, OLD.expires_at,
                   OLD.auto_pause_on_expired, OLD.parent_account_id, OLD.quota_dimension,
                   candy_monitor_config_extra(OLD.extra))
               IS NOT DISTINCT FROM
               ROW(NEW.id, NEW.deleted_at, NEW.status, NEW.schedulable, NEW.platform, NEW.type,
                   NEW.credentials, NEW.proxy_id, NEW.proxy_fallback_origin_id, NEW.concurrency,
                   NEW.load_factor, NEW.priority, NEW.rate_multiplier, NEW.expires_at,
                   NEW.auto_pause_on_expired, NEW.parent_account_id, NEW.quota_dimension,
                   candy_monitor_config_extra(NEW.extra)) THEN
                RETURN NULL;
            END IF;
        ELSIF (to_jsonb(OLD) - display_fields) IS NOT DISTINCT FROM (to_jsonb(NEW) - display_fields) THEN
            RETURN NULL;
        END IF;
    END IF;
    v := candy_monitor_bump_membership(TG_ARGV[0], OLD.id);
    -- Configuration edits (e.g. stopping scheduling) always win. They make
    -- old decisions stale. Destructive edits also require explicit takeover.
    IF TG_OP = 'DELETE' OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at OR OLD.id <> NEW.id THEN
        IF v.active_count <> 0 THEN
            RAISE EXCEPTION USING ERRCODE = 'CM001', MESSAGE = 'membership is protected';
        ELSIF v.guarded AND v.edit_xid IS DISTINCT FROM txid_current() THEN
            RAISE EXCEPTION USING ERRCODE = 'CM002', MESSAGE = 'membership version required';
        END IF;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_candy_monitor_account_config ON accounts;
CREATE TRIGGER trg_candy_monitor_account_config
    AFTER INSERT OR DELETE OR UPDATE OF id, deleted_at, status, schedulable, platform, type,
          credentials, proxy_id, proxy_fallback_origin_id, concurrency, load_factor, priority,
          rate_multiplier, expires_at, auto_pause_on_expired, parent_account_id, quota_dimension, extra
    ON accounts FOR EACH ROW EXECUTE FUNCTION candy_monitor_config_changed('account');

DROP TRIGGER IF EXISTS trg_candy_monitor_group_config ON groups;
CREATE TRIGGER trg_candy_monitor_group_config
    AFTER INSERT OR DELETE OR UPDATE ON groups
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_config_changed('group');

-- Called before changing any other fields in an account edit or whole-group
-- replacement. Even an empty replacement advances the intent generation.
-- Only an explicit fresh version can authorize edits of a guarded endpoint.
CREATE OR REPLACE FUNCTION candy_monitor_prepare_membership_edit(
    object_kind TEXT, target_id BIGINT, expected_generation BIGINT
) RETURNS BIGINT LANGUAGE plpgsql SET lock_timeout = '1500ms' AS $$
DECLARE
    v candy_monitor_membership_versions;
BEGIN
    IF object_kind = 'account' THEN
        IF NOT pg_try_advisory_xact_lock(hashtextextended('scoped_admin_account:' || target_id::text, 0)) THEN
            RAISE EXCEPTION USING ERRCODE = '55P03', MESSAGE = 'account edit in progress';
        END IF;
        PERFORM 1 FROM accounts WHERE id = target_id AND deleted_at IS NULL FOR UPDATE NOWAIT;
    ELSIF object_kind = 'group' THEN
        PERFORM 1 FROM groups WHERE id = target_id AND deleted_at IS NULL FOR UPDATE NOWAIT;
    ELSE
        RAISE EXCEPTION USING ERRCODE = 'CM003', MESSAGE = 'invalid membership kind';
    END IF;
    IF NOT FOUND THEN
        RAISE EXCEPTION USING ERRCODE = 'CM003', MESSAGE = 'missing membership object';
    END IF;
    v := candy_monitor_bump_membership(object_kind, target_id);
    IF v.active_count <> 0 THEN
        RAISE EXCEPTION USING ERRCODE = 'CM001', MESSAGE = 'membership is protected';
    ELSIF (v.guarded OR expected_generation IS NOT NULL)
          AND expected_generation IS DISTINCT FROM v.generation - 1 THEN
        RAISE EXCEPTION USING ERRCODE = 'CM002', MESSAGE = 'stale membership version';
    END IF;
    IF expected_generation IS NOT NULL THEN
        UPDATE candy_monitor_membership_versions SET edit_xid = txid_current()
         WHERE kind = object_kind AND object_id = target_id;
    END IF;
    RETURN v.generation;
END;
$$;

CREATE OR REPLACE FUNCTION candy_monitor_check_membership_edit(
    a candy_monitor_membership_versions, g candy_monitor_membership_versions, adding BOOLEAN
) RETURNS VOID LANGUAGE plpgsql AS $$
BEGIN
    IF a.active_count <> 0 OR g.active_count <> 0 THEN
        RAISE EXCEPTION USING ERRCODE = 'CM001', MESSAGE = 'membership is protected';
    END IF;
    IF (a.guarded OR g.guarded)
       AND a.edit_xid IS DISTINCT FROM txid_current()
       AND g.edit_xid IS DISTINCT FROM txid_current()
       AND NOT (adding AND (a.created_xid IS NOT DISTINCT FROM txid_current()
                         OR g.created_xid IS NOT DISTINCT FROM txid_current())) THEN
        RAISE EXCEPTION USING ERRCODE = 'CM002', MESSAGE = 'membership version required';
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION candy_monitor_membership_changed()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    binding account_groups;
    a candy_monitor_membership_versions;
    g candy_monitor_membership_versions;
BEGIN
    IF TG_OP = 'INSERT' THEN
        binding := NEW;
    ELSE
        binding := OLD;
    END IF;
    a := candy_monitor_bump_membership('account', binding.account_id);
    g := candy_monitor_bump_membership('group', binding.group_id);

    IF a.active_count = 1 AND g.active_count = 1 AND TG_OP IN ('INSERT', 'DELETE') THEN
        -- Consume the exact permission once. No connection/session flag can
        -- authorize a different group, a second row, or a later transaction.
        UPDATE candy_monitor_membership_guards
           SET phase = CASE WHEN TG_OP = 'DELETE' THEN 'removed' ELSE 'restored' END,
               permit_xid = NULL, account_generation = a.generation, group_generation = g.generation
         WHERE account_id = binding.account_id AND group_id = binding.group_id
           AND permit_xid = txid_current()
           AND phase = CASE WHEN TG_OP = 'DELETE' THEN 'armed' ELSE 'removed' END
           AND priority = binding.priority AND created_at = binding.created_at
           AND account_generation = a.generation - 1 AND group_generation = g.generation - 1;
        IF FOUND THEN
            RETURN NULL;
        END IF;
    END IF;
    PERFORM candy_monitor_check_membership_edit(a, g, TG_OP = 'INSERT');
    IF TG_OP = 'UPDATE' AND (OLD.account_id, OLD.group_id) <> (NEW.account_id, NEW.group_id) THEN
        IF OLD.account_id <> NEW.account_id THEN
            a := candy_monitor_bump_membership('account', NEW.account_id);
        END IF;
        IF OLD.group_id <> NEW.group_id THEN
            g := candy_monitor_bump_membership('group', NEW.group_id);
        END IF;
        PERFORM candy_monitor_check_membership_edit(a, g, FALSE);
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_candy_monitor_membership_changed ON account_groups;
CREATE TRIGGER trg_candy_monitor_membership_changed
    AFTER INSERT OR UPDATE OR DELETE ON account_groups
    FOR EACH ROW EXECUTE FUNCTION candy_monitor_membership_changed();
