-- +goose Up
-- An agent belongs to an account. The agents before it go to the service account of the platform;
-- the platform hands each to its owner (agentctl agents transfer). The text owner gave no rights.
ALTER TABLE agents ADD COLUMN owner_id uuid REFERENCES accounts (id) ON DELETE RESTRICT;
UPDATE agents SET owner_id = (SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform');
ALTER TABLE agents ALTER COLUMN owner_id SET NOT NULL, DROP COLUMN owner;
CREATE INDEX agents_owner_idx ON agents (owner_id);

-- who started an object, as an account: the owner of an agent published from it and who confirms
-- the publication. NULL for objects before it and for objects a chat started.
ALTER TABLE objects ADD COLUMN created_account uuid REFERENCES accounts (id) ON DELETE RESTRICT;

-- who handed a run in: the token by name, the account of a session or of a token with an owner
ALTER TABLE runs
    ADD COLUMN accepted_token text NOT NULL DEFAULT '',
    ADD COLUMN accepted_account uuid REFERENCES accounts (id) ON DELETE RESTRICT;

-- a delivery is unique per agent: an id taken at one agent does not silence another agent's source
-- of the same name, nor hand its run over
ALTER TABLE deliveries ADD COLUMN agent text;
UPDATE deliveries d SET agent = r.agent FROM runs r WHERE r.id = d.run_id;
ALTER TABLE deliveries ALTER COLUMN agent SET NOT NULL, DROP CONSTRAINT deliveries_pkey, ADD PRIMARY KEY (agent, source, delivery_id);

-- the agents a service token hands runs to besides those of the service account, named by the platform
CREATE TABLE api_token_agents (
    token      text NOT NULL,
    agent      text NOT NULL REFERENCES agents (name),
    granted_by uuid NOT NULL REFERENCES accounts (id) ON DELETE RESTRICT,
    granted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (token, agent)
);

-- +goose Down
DROP TABLE api_token_agents;
DELETE FROM deliveries d USING deliveries e
    WHERE d.source = e.source AND d.delivery_id = e.delivery_id AND d.received_at > e.received_at;
ALTER TABLE deliveries DROP CONSTRAINT deliveries_pkey, ADD PRIMARY KEY (source, delivery_id), DROP COLUMN agent;
ALTER TABLE runs DROP COLUMN accepted_account, DROP COLUMN accepted_token;
ALTER TABLE objects DROP COLUMN created_account;
ALTER TABLE agents ADD COLUMN owner text;
UPDATE agents a SET owner = c.username FROM accounts c WHERE c.id = a.owner_id;
ALTER TABLE agents ALTER COLUMN owner SET NOT NULL, DROP COLUMN owner_id;
