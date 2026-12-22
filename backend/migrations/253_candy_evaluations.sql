-- Account-local evaluations never write scheduling, billing or health data.
CREATE TABLE IF NOT EXISTS candy_evaluation_reports (
    id           UUID PRIMARY KEY,
    account_id   BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    admin_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    model        VARCHAR(128) NOT NULL,
    effort       VARCHAR(16) NOT NULL,
    mode         VARCHAR(8) NOT NULL CHECK (mode IN ('fixed', 'random', 'mixed')),
    planned      SMALLINT NOT NULL CHECK (planned BETWEEN 1 AND 20),
    status       VARCHAR(12) NOT NULL CHECK (status IN ('running', 'cancelling', 'completed', 'cancelled', 'expired')),
    lease_until  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((status IN ('running', 'cancelling')) = (lease_until IS NOT NULL))
);

-- A cancellation in flight still owns the account until the sender exits or its lease expires.
CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_evaluation_active_account
    ON candy_evaluation_reports (account_id) WHERE status IN ('running', 'cancelling');
CREATE INDEX IF NOT EXISTS idx_candy_evaluation_history
    ON candy_evaluation_reports (account_id, admin_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_candy_evaluation_retention
    ON candy_evaluation_reports (created_at);
CREATE INDEX IF NOT EXISTS idx_candy_evaluation_admin
    ON candy_evaluation_reports (admin_id);

-- Store only the question, score and bounded observations. No raw requests, headers or error bodies.
CREATE TABLE IF NOT EXISTS candy_evaluation_rounds (
    report_id        UUID NOT NULL REFERENCES candy_evaluation_reports(id) ON DELETE CASCADE,
    number           SMALLINT NOT NULL CHECK (number BETWEEN 1 AND 20),
    kind             VARCHAR(8) NOT NULL CHECK (kind IN ('fixed', 'random')),
    version          VARCHAR(32) NOT NULL,
    numbers          SMALLINT[] NOT NULL,
    prompt           TEXT NOT NULL,
    expected         SMALLINT NOT NULL,
    circles          SMALLINT NOT NULL,
    stars            SMALLINT NOT NULL,
    status           VARCHAR(12) NOT NULL CHECK (status IN ('running', 'correct', 'incorrect', 'ungradable', 'failed', 'cancelled')),
    called           BOOLEAN NOT NULL DEFAULT FALSE,
    answer           VARCHAR(19),
    output           TEXT NOT NULL DEFAULT '' CHECK (octet_length(output) <= 32768),
    error_code       VARCHAR(48) NOT NULL DEFAULT '',
    model            VARCHAR(128) NOT NULL DEFAULT '',
    effort           VARCHAR(16) NOT NULL DEFAULT '',
    elapsed_ms       BIGINT,
    input_tokens     BIGINT,
    output_tokens    BIGINT,
    reasoning_tokens BIGINT,
    PRIMARY KEY (report_id, number),
    CHECK (cardinality(numbers) = 6 AND array_position(numbers, NULL) IS NULL
           AND 3 <= ALL(numbers) AND 14 >= ALL(numbers)),
    CHECK (circles > 0 AND stars > 0 AND expected = circles + stars),
    CHECK (called OR status IN ('running', 'failed', 'cancelled')),
    CHECK ((status IN ('correct', 'incorrect')) = (answer IS NOT NULL)),
    CHECK (answer IS NULL OR answer ~ '^[0-9]+$')
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_candy_evaluation_active_round
    ON candy_evaluation_rounds (report_id) WHERE status = 'running';
