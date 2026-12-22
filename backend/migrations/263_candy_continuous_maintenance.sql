-- One cursor per controlled account. No credential, provider response or
-- account snapshot is copied here. Migration 256 still versions every edit.
CREATE TABLE IF NOT EXISTS candy_monitor_control_maintenance (
    account_id BIGINT PRIMARY KEY,
    action_id BIGINT NOT NULL,
    generation BIGINT NOT NULL
);

-- These AFTER triggers sort after trg_candy_monitor_account_config. The
-- version row is already locked by that trigger. Never take a lock on a
-- monitor action, target or policy from a background account writer.
CREATE OR REPLACE FUNCTION candy_monitor_control_maintained()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner_action BIGINT;
    next_generation BIGINT;
    refresh_keys CONSTANT TEXT[] := ARRAY[
        'access_token','refresh_token','id_token','expires_at','expires_in','_token_version',
        'subscription_expires_at'
    ];
BEGIN
    IF TG_ARGV[0]='rotation' THEN
        IF current_setting('sub2api.candy_refresh_account',TRUE) IS DISTINCT FROM NEW.id::text THEN
            RETURN NULL;
        END IF;
        -- Consume on a matched but identical CAS too. No following manual
        -- update in the same transaction can borrow this signal.
        PERFORM set_config('sub2api.candy_refresh_account','',TRUE);
        IF OLD.credentials IS NOT DISTINCT FROM NEW.credentials THEN
            RETURN NULL;
        END IF;
    END IF;

    -- Extend only a continuous chain rooted at the exact controlled
    -- generation. A skipped generation, even an edit followed by its
    -- inverse, permanently breaks that chain for the current action.
    SELECT x.id,v.generation INTO owner_action,next_generation
      FROM candy_monitor_actions x
      JOIN candy_monitor_membership_versions v ON v.kind='account' AND v.object_id=x.account_id
      LEFT JOIN candy_monitor_control_maintenance m ON m.account_id=x.account_id AND m.action_id=x.id
     WHERE x.account_id=NEW.id AND x.state='removed' AND x.control_kind IN ('pause','move')
       AND (v.generation=x.account_generation+1 OR v.generation=m.generation+1);
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;

    IF TG_ARGV[0]='rotation' THEN
        -- The same tenant is required by the OpenAI test path. Preserve
        -- every identity, mapping, plan tier, auth mode and routing field.
        -- The refresh service may supply a new subscription date. It
        -- never clears it or edits the account's scheduling expiry.
        IF jsonb_typeof(NEW.credentials->'chatgpt_account_id') IS DISTINCT FROM 'string'
           OR btrim(NEW.credentials->>'chatgpt_account_id')=''
           OR jsonb_typeof(NEW.credentials->'access_token') IS DISTINCT FROM 'string'
           OR btrim(NEW.credentials->>'access_token')=''
           OR jsonb_typeof(NEW.credentials->'refresh_token') IS DISTINCT FROM 'string'
           OR btrim(NEW.credentials->>'refresh_token')=''
           OR (OLD.credentials->'subscription_expires_at' IS DISTINCT FROM NEW.credentials->'subscription_expires_at'
               AND (jsonb_typeof(NEW.credentials->'subscription_expires_at') IS DISTINCT FROM 'string'
                    OR btrim(NEW.credentials->>'subscription_expires_at')=''))
           OR (OLD.credentials - refresh_keys) IS DISTINCT FROM (NEW.credentials - refresh_keys)
           OR (to_jsonb(OLD) - 'updated_at' - 'credentials') IS DISTINCT FROM
              (to_jsonb(NEW) - 'updated_at' - 'credentials') THEN
            RETURN NULL;
        END IF;
    ELSE
        -- Setting, replacing or clearing only the model cooldown map is
        -- runtime bookkeeping. A simultaneous configuration edit is not.
        IF jsonb_typeof(OLD.extra) IS DISTINCT FROM 'object'
           OR jsonb_typeof(NEW.extra) IS DISTINCT FROM 'object'
           OR (OLD.extra - 'model_rate_limits') IS DISTINCT FROM (NEW.extra - 'model_rate_limits')
           OR (to_jsonb(OLD) - 'updated_at' - 'extra') IS DISTINCT FROM
              (to_jsonb(NEW) - 'updated_at' - 'extra') THEN
            RETURN NULL;
        END IF;
    END IF;

    INSERT INTO candy_monitor_control_maintenance(account_id,action_id,generation)
    VALUES(NEW.id,owner_action,next_generation)
    ON CONFLICT(account_id) DO UPDATE SET action_id=EXCLUDED.action_id,generation=EXCLUDED.generation;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_candy_monitor_control_rotation ON accounts;
CREATE TRIGGER trg_candy_monitor_control_rotation
    AFTER UPDATE OF credentials ON accounts
    FOR EACH ROW WHEN (NEW.platform='openai' AND NEW.type='oauth')
    EXECUTE FUNCTION candy_monitor_control_maintained('rotation');

DROP TRIGGER IF EXISTS trg_candy_monitor_control_limits ON accounts;
CREATE TRIGGER trg_candy_monitor_control_limits
    AFTER UPDATE OF extra ON accounts
    FOR EACH ROW WHEN (NEW.platform='openai' AND
                       OLD.extra->'model_rate_limits' IS DISTINCT FROM NEW.extra->'model_rate_limits')
    EXECUTE FUNCTION candy_monitor_control_maintained('limits');
