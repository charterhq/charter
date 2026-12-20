-- Run journal of the Charter core: one row per run, the full run record.
CREATE TABLE IF NOT EXISTS charter_runs
(
    run_id       UUID,
    agent        LowCardinality(String),
    version      LowCardinality(String),
    scenario     LowCardinality(String),
    connection   LowCardinality(String),
    status       LowCardinality(String),
    received_at  DateTime64(3, 'UTC'),
    finished_at  DateTime64(3, 'UTC'),
    input_tokens   UInt32,
    output_tokens  UInt32,
    cost         Float64,
    record       String
)
ENGINE = ReplacingMergeTree(finished_at)
PARTITION BY toYYYYMM(received_at)
ORDER BY (agent, received_at, run_id)
TTL toDateTime(received_at) + INTERVAL 1 YEAR;

-- The journal of an installation of several organizations (spec 022): the organization of a run first in
-- the key of sorting, which cannot change in a table, so the core writes only here, and charter_runs stays
-- with what it holds for the operator.
CREATE TABLE IF NOT EXISTS charter_runs_v2
(
    org_id       UUID,
    run_id       UUID,
    agent        LowCardinality(String),
    version      LowCardinality(String),
    scenario     LowCardinality(String),
    connection   LowCardinality(String),
    status       LowCardinality(String),
    received_at  DateTime64(3, 'UTC'),
    finished_at  DateTime64(3, 'UTC'),
    input_tokens   UInt32,
    output_tokens  UInt32,
    cost         Float64,
    record       String
)
ENGINE = ReplacingMergeTree(finished_at)
PARTITION BY toYYYYMM(received_at)
ORDER BY (org_id, agent, received_at, run_id)
TTL toDateTime(received_at) + INTERVAL 1 YEAR;
