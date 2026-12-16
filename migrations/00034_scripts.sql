-- +goose Up
-- Pools of script runners: which agents a pool takes calls of. Owned like the MCP servers: the
-- integrations file (file) or, later, the UI. The name is the name of the token of the pool.
CREATE TABLE script_pools (
    name       text PRIMARY KEY,
    owner      text NOT NULL CHECK (owner IN ('file', 'ui')),
    agents     text[],                         -- NULL is "*": the agents of the service account
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- HTTP endpoints a script reads through the core: the core puts the key, the script never sees it.
CREATE TABLE http_endpoints (
    name       text PRIMARY KEY,
    owner      text NOT NULL CHECK (owner IN ('file', 'ui')),
    url        text NOT NULL,
    auth       jsonb NOT NULL,
    prefixes   text[] NOT NULL CHECK (cardinality(prefixes) > 0),
    agents     text[],
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Calls of package scripts: the caller writes one with everything the runner needs, a replica of the
-- core with a free runner takes it, writes the result and the caller reads and deletes it.
CREATE TABLE script_calls (
    id           uuid PRIMARY KEY,
    run_id       uuid,                          -- NULL for an evaluation; no foreign key: a run may go first
    agent        text NOT NULL,
    version      text NOT NULL,
    function     text NOT NULL,
    runtime      text NOT NULL,
    pools        text[] NOT NULL,
    bundle       jsonb NOT NULL,
    args         jsonb NOT NULL,
    state        text NOT NULL CHECK (state IN ('queued', 'running', 'done', 'failed', 'expired')),
    queued_until timestamptz NOT NULL,
    pool         text,
    instance     text,
    core         text,
    claimed_at   timestamptz,
    deadline     timestamptz,
    result       jsonb,
    error        text,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX script_calls_queued ON script_calls (runtime, created_at) WHERE state = 'queued';
CREATE INDEX script_calls_agent_running ON script_calls (agent) WHERE state = 'running';
CREATE INDEX script_calls_deadline ON script_calls (deadline) WHERE state = 'running';
CREATE INDEX script_calls_instance ON script_calls (instance) WHERE state = 'running';

-- Runners: a row lives while the runner is connected and a minute after (it connects again after every
-- call), state away between connections.
CREATE TABLE script_runners (
    instance text PRIMARY KEY,
    pool     text NOT NULL,
    runtimes text[] NOT NULL,
    version  text NOT NULL,
    egress   text NOT NULL,
    core     text NOT NULL,
    state    text NOT NULL CHECK (state IN ('idle', 'busy', 'away')),
    seen_at  timestamptz NOT NULL DEFAULT now()
);

-- When a call of each agent was last taken: the agent served longest ago goes first.
CREATE TABLE script_fair (
    agent     text PRIMARY KEY,
    served_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE script_fair;
DROP TABLE script_runners;
DROP TABLE script_calls;
DROP TABLE http_endpoints;
DROP TABLE script_pools;
