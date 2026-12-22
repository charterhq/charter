-- +goose Up
-- Webhooks of agents (spec 026): the address a system sends events of one source to, with a key its
-- owner issues. The id is the address: it stays while the agent lives, whatever its version or owner.
CREATE TABLE webhooks (
    id              uuid PRIMARY KEY,
    org_id          uuid NOT NULL DEFAULT charter_org(),
    agent           text NOT NULL,
    connection      text NOT NULL,
    source          text NOT NULL,
    -- how the sender proves itself; NULL – no key, nothing is taken. The secret of a signature is in
    -- secret_values as wh-<id>, of the others only the hash is kept.
    key_mode        text CHECK (key_mode IN ('header', 'signature', 'url')),
    key_hash        bytea,
    key_set_by      uuid REFERENCES accounts (id) ON DELETE SET NULL,
    key_set_at      timestamptz,
    last_used_at    timestamptz,
    last_refused_at timestamptz,
    -- the current minute: how many events came and how many started runs
    window_at       timestamptz NOT NULL DEFAULT now(),
    window_received int NOT NULL DEFAULT 0,
    window_started  int NOT NULL DEFAULT 0,
    dropped_at      timestamptz,
    UNIQUE (agent, connection, source, org_id),
    UNIQUE (org_id, id),
    CHECK ((key_hash IS NOT NULL) = (key_mode IS NOT NULL AND key_mode <> 'signature')),
    FOREIGN KEY (agent, org_id) REFERENCES agents (name, org_id) ON UPDATE CASCADE ON DELETE CASCADE
);

-- What came by a webhook and what became of it. Bodies live as long as the row or shorter; a body holds
-- whatever the system sends, so whose data it is cannot be told: people clear them by hand too.
CREATE TABLE webhook_events (
    id           uuid PRIMARY KEY,
    org_id       uuid NOT NULL DEFAULT charter_org(),
    webhook_id   uuid NOT NULL,
    at           timestamptz NOT NULL DEFAULT now(),
    outcome      text NOT NULL CHECK (outcome IN ('accepted', 'duplicate', 'filtered', 'rejected', 'held')),
    reason       text NOT NULL DEFAULT '',
    detail       text NOT NULL DEFAULT '',
    object_key   text NOT NULL DEFAULT '',
    delivery_id  text NOT NULL DEFAULT '',
    sender       text NOT NULL DEFAULT '',
    headers      jsonb,
    body         bytea,
    body_bytes   int NOT NULL DEFAULT 0,
    -- the input of the runs, until they are made
    input        jsonb,
    run_ids      uuid[] NOT NULL DEFAULT '{}',
    processed_at timestamptz,
    replay_of    uuid,
    request_id   text,
    by_account   uuid REFERENCES accounts (id) ON DELETE SET NULL,
    FOREIGN KEY (org_id, webhook_id) REFERENCES webhooks (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX webhook_events_feed_idx ON webhook_events (webhook_id, at DESC, id DESC);
CREATE INDEX webhook_events_delivery_idx ON webhook_events (webhook_id, delivery_id) WHERE delivery_id <> '';
CREATE UNIQUE INDEX webhook_events_request_idx ON webhook_events (webhook_id, request_id) WHERE request_id IS NOT NULL;
CREATE INDEX webhook_events_at_idx ON webhook_events (at);

-- When an agent last changed something for an object, and how many events about it came right after
-- that in a row: an agent that causes its own next event is stopped by the count.
CREATE TABLE agent_acts (
    org_id     uuid NOT NULL DEFAULT charter_org(),
    agent      text NOT NULL,
    object_key text NOT NULL,
    at         timestamptz NOT NULL DEFAULT now(),
    chain      int NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, agent, object_key),
    FOREIGN KEY (agent, org_id) REFERENCES agents (name, org_id) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX agent_acts_at_idx ON agent_acts (at);

ALTER TABLE webhooks ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhooks FORCE ROW LEVEL SECURITY;
CREATE POLICY webhooks_org ON webhooks FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
ALTER TABLE webhook_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_events FORCE ROW LEVEL SECURITY;
CREATE POLICY webhook_events_org ON webhook_events FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));
ALTER TABLE agent_acts ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_acts FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_acts_org ON agent_acts FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE agent_acts;
DROP TABLE webhook_events;
DROP TABLE webhooks;
