-- The first draft accepted direct models only. Pin the actual model even if
-- the account mapping changes later, without changing the 253 checksum.
ALTER TABLE candy_evaluation_reports
    ADD COLUMN IF NOT EXISTS upstream_model VARCHAR(128);
UPDATE candy_evaluation_reports SET upstream_model = model WHERE upstream_model IS NULL;
ALTER TABLE candy_evaluation_reports ALTER COLUMN upstream_model SET NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'candy_evaluation_rounds'::regclass
          AND attname = 'dispatch_uncertain' AND NOT attisdropped
    ) THEN
        ALTER TABLE candy_evaluation_rounds
            ADD COLUMN dispatch_uncertain BOOLEAN NOT NULL DEFAULT FALSE,
            ADD CONSTRAINT candy_round_dispatch_exclusive CHECK (NOT (called AND dispatch_uncertain)),
            ADD CONSTRAINT candy_round_observations_nonnegative CHECK (
                elapsed_ms >= 0 AND input_tokens >= 0 AND output_tokens >= 0 AND reasoning_tokens >= 0
            ),
            ADD CONSTRAINT candy_round_answer_int64 CHECK (
                answer IS NULL OR (answer ~ '^(0|[1-9][0-9]*)$' AND answer::numeric <= 9223372036854775807)
            );

        -- In 253 the "called" bit was written before dispatch. Only convert
        -- legacy in-flight markers, never confirmed calls from the new writer.
        UPDATE candy_evaluation_rounds SET dispatch_uncertain = TRUE, called = FALSE
            WHERE status = 'running' AND called;
    END IF;
END $$;

CREATE INDEX IF NOT EXISTS idx_candy_evaluation_expiry
    ON candy_evaluation_reports (lease_until) WHERE status IN ('running', 'cancelling');
