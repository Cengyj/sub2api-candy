-- This gate belongs to one policy target, never to an account or the gateway.
-- next_due retains the original local schedule so a downgrade cannot strand it.
ALTER TABLE candy_monitor_targets ADD COLUMN IF NOT EXISTS rate_limit_until TIMESTAMPTZ
    CHECK (rate_limit_until >= TIMESTAMPTZ '2000-01-01 00:00:00+00'
       AND rate_limit_until < TIMESTAMPTZ '2100-01-01 00:00:00+00'
       AND date_trunc('second', rate_limit_until) = rate_limit_until);
CREATE INDEX IF NOT EXISTS idx_candy_monitor_limit_check
    ON candy_monitor_targets(next_due, policy_id, account_id)
    WHERE rate_limit_until IS NOT NULL AND next_due IS NOT NULL;
