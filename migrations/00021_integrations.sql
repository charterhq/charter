-- +goose Up
-- The registry of integrations (spec 005, S1): MCP servers, secrets as references bound to an origin,
-- access of agents to functions with side effects, started calls of the model loop and the status of
-- servers and secrets by replica. Values of secrets never live here.
CREATE TABLE integrations_state (
    id                boolean PRIMARY KEY DEFAULT true CHECK (id), -- one row
    source_id         text,                                        -- metadata.id of the file, NULL before the first apply
    revision          text NOT NULL DEFAULT '',                    -- sha256 of the objects the file owns
    generation        bigint NOT NULL DEFAULT 0,                   -- any write of the registry
    values_generation bigint NOT NULL DEFAULT 0,                   -- writes and deletes of db values
    applied_by        text,
    applied_at        timestamptz
);
INSERT INTO integrations_state DEFAULT VALUES;

CREATE TABLE mcp_servers (
    name             text PRIMARY KEY,
    owner            text NOT NULL CHECK (owner IN ('file', 'ui')),
    url              text NOT NULL,
    origin           text NOT NULL,                 -- scheme://host:port, the port always named
    gateway          boolean NOT NULL DEFAULT false, -- refs: "*"
    refs             text[] NOT NULL DEFAULT '{}',   -- empty for the gateway
    separator        text NOT NULL DEFAULT '-' CHECK (separator IN ('-', '_', '.', '/')),
    auth             jsonb NOT NULL,                 -- {type, header, scheme, secret, fallback}
    read             jsonb NOT NULL DEFAULT '{}',    -- {ref: [function…]}
    agents           text[],                         -- NULL is "*"
    call_timeout_ms  int NOT NULL DEFAULT 120000,
    max_result_bytes int NOT NULL DEFAULT 65536,
    list_ttl_s       int NOT NULL DEFAULT 300,
    updated_by       text NOT NULL,
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX mcp_servers_one_gateway ON mcp_servers (gateway) WHERE gateway;

CREATE TABLE integration_secrets (
    name          text PRIMARY KEY,
    owner         text NOT NULL CHECK (owner IN ('file', 'ui')),
    ref           text NOT NULL,                     -- as in the file
    ref_canonical text NOT NULL,                     -- the lexical canonical form, the key of bindings
    origin        text NOT NULL,
    updated_by    text NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE secret_bindings (                       -- outlives the secret
    ref      text PRIMARY KEY,                       -- canonical form, {agent} not expanded
    template boolean NOT NULL DEFAULT false,
    origin   text NOT NULL,
    bound_by text NOT NULL,
    bound_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tool_access (
    agent      text NOT NULL,
    server     text NOT NULL REFERENCES mcp_servers (name) ON DELETE CASCADE,
    ref        text NOT NULL,
    function   text NOT NULL,
    via        text NOT NULL DEFAULT 'action' CHECK (via IN ('action', 'loop')),
    approval   text NOT NULL DEFAULT 'required' CHECK (approval IN ('required', 'any')),
    owner      text NOT NULL CHECK (owner IN ('file', 'ui')),
    granted_by text NOT NULL,
    granted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent, server, ref, function)
);
CREATE INDEX tool_access_agent ON tool_access (agent);

CREATE TABLE tool_calls_started (                    -- functions with side effects on the loop path only
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id          uuid NOT NULL REFERENCES runs (id), -- no cascade: retention deletes by its list of tables
    state           text NOT NULL,
    entry           int NOT NULL,
    attempt         int NOT NULL,
    server          text NOT NULL,
    server_function text NOT NULL,                   -- the name on the server: (server, server_function) is one function
    function        text NOT NULL,                   -- ref.function as in the package
    args_fp         text NOT NULL,                   -- sha256 of the canonical JSON of the arguments
    args            text NOT NULL DEFAULT '',        -- masked, clipped to 2000 bytes
    outcome         text CHECK (outcome IN ('done', 'tool_error', 'not_sent')), -- NULL: unknown
    result          text,                            -- masked and clipped
    started_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz
);
CREATE INDEX tool_calls_started_run ON tool_calls_started (run_id, state);

ALTER TABLE drafts ADD COLUMN approved_kind text NOT NULL DEFAULT ''
    CHECK (approved_kind IN ('', 'person', 'system')); -- who approved: approval: required needs a person

CREATE TABLE integration_status (
    kind            text NOT NULL CHECK (kind IN ('server', 'secret')),
    name            text NOT NULL,
    replica         text NOT NULL,
    status          text NOT NULL CHECK (status IN ('ok', 'error', 'unknown', 'missing', 'unchecked')),
    reason          text NOT NULL DEFAULT '',
    functions       jsonb,
    functions_hash  text,
    fallback_agents text[],
    checked_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, name, replica)
);

-- +goose Down
DROP TABLE integration_status;
ALTER TABLE drafts DROP COLUMN approved_kind;
DROP TABLE tool_calls_started;
DROP TABLE tool_access;
DROP TABLE secret_bindings;
DROP TABLE integration_secrets;
DROP TABLE mcp_servers;
DROP TABLE integrations_state;
