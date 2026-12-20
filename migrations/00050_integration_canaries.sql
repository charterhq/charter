-- +goose Up
-- Canaries of an integration of an agent (spec 019, S3): the core calls the canaries of the version on
-- the access of the owner and compares the answers with the shapes people confirmed at the publication.
-- Fails in a row past CHARTER_CANARY_FAILS make the integration broken: its functions answer the model
-- that it is broken until a canary passes or a new version is published. A row goes with its access.
CREATE TABLE integration_canaries (
    agent       text NOT NULL,
    integration text NOT NULL,
    version     text NOT NULL,                 -- the version of the agent the baseline was taken on
    baseline    jsonb NOT NULL DEFAULT '{}',   -- {"<function>": {"shape": <schema>, "expect": <schema>}}, no values
    fails       int NOT NULL DEFAULT 0,        -- fails in a row
    broken      boolean NOT NULL DEFAULT false,
    ok          boolean,                       -- the last run; NULL before the first
    problems    jsonb NOT NULL DEFAULT '[]',   -- [{"canary", "reason", "path"?}] without values
    checked_at  timestamptz,
    next_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent, integration),
    FOREIGN KEY (agent, integration) REFERENCES integration_accesses (agent, integration) ON DELETE CASCADE
);

CREATE INDEX integration_canaries_next ON integration_canaries (next_at);

-- +goose Down
DROP TABLE integration_canaries;
