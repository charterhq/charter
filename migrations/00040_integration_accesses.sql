-- +goose Up
-- Accesses an owner of an agent enters for an integration of its package (spec.integrations): the
-- address the person works at and the fields the core puts into a request. Secret fields live in
-- secret_values as acc-<id>-<field>; plain fields (a user number) are here. The access keeps the
-- digest of the operations its owner agreed to: other operations wait for a new agreement.
CREATE TABLE integration_accesses (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent         text NOT NULL,                -- the agent may not exist yet: its name is the owner's
    integration   text NOT NULL,
    owner_account uuid NOT NULL REFERENCES accounts (id),
    origin        text NOT NULL,                -- https://host[:port] of the address the owner entered
    auth          jsonb NOT NULL,               -- the way in of the package when the access was set, no secret
    fields        jsonb NOT NULL DEFAULT '{}',  -- plain fields: {"user": "1"}
    check_path    text NOT NULL,
    ops_digest    text,                         -- NULL: no operations agreed yet
    state         text NOT NULL CHECK (state IN ('ok', 'refused')),
    check_reason  text NOT NULL DEFAULT '' CHECK (check_reason IN ('', 'status_401', 'status_403', 'status_other', 'timeout', 'tls', 'dns', 'connect')),
    checked_at    timestamptz,
    set_by        uuid NOT NULL REFERENCES accounts (id),
    set_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent, integration)
);

-- The digests of the operations of each integration the confirmed card of a publication showed with
-- samples: {"crm": "sha256:..."}. Code a model wrote runs only for an integration listed here.
ALTER TABLE agent_versions ADD COLUMN accepted_ops jsonb;

-- The section owners of the integrations file: whether owners of agents enter accesses and within what.
ALTER TABLE integrations_state ADD COLUMN owners jsonb;

-- Requests of each access by minute as each replica of the core counted them: a replica adds the
-- counts of the others to its own, so the budget of an access (CHARTER_ACCESS_RATE an hour) holds across
-- replicas. Rows older than two hours are cleaned by every replica.
CREATE TABLE integration_access_requests (
    access_id uuid NOT NULL,
    minute    timestamptz NOT NULL,
    core      text NOT NULL,
    count     int NOT NULL,
    PRIMARY KEY (access_id, minute, core)
);

-- +goose Down
DROP TABLE integration_access_requests;
ALTER TABLE integrations_state DROP COLUMN owners;
ALTER TABLE agent_versions DROP COLUMN accepted_ops;
DROP TABLE integration_accesses;
