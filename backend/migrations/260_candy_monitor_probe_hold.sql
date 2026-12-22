-- If an enabled replica loses Redis it cannot retract its old readiness
-- lease there. Record a short, independent stop for automatic work. Never
-- clear it on process restart or from another replica's successful heartbeat.
CREATE TABLE IF NOT EXISTS candy_monitor_probe_hold (
    singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    blocked_until TIMESTAMPTZ NOT NULL
);
