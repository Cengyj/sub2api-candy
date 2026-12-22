-- Optional structured diagnostics only. Older reports keep SQL NULL.
ALTER TABLE candy_evaluation_rounds
    ADD COLUMN IF NOT EXISTS rate_limit JSONB;
