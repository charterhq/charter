-- +goose Up
-- Changes in a system by the connection of the owner of an agent.
-- What a person approved, or what went without one, is bound to the connection as it was then: another key,
-- address or shape of the function and the change does not go.
ALTER TABLE drafts ADD COLUMN access_id uuid;
ALTER TABLE drafts ADD COLUMN bound jsonb;

-- Where the key of the object of an event came from: the webhook and the paths of its body, '' when the caller
-- named it. Only what the system itself said is a target an agent changes without asking.
ALTER TABLE webhook_events ADD COLUMN key_source text NOT NULL DEFAULT '';

-- A system stopped by people: everywhere (org is null) or in one organization. Its connections stay.
CREATE TABLE system_stops (
    system     text NOT NULL,
    org        uuid,
    reason     text NOT NULL DEFAULT '',
    stopped_by text NOT NULL,
    stopped_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (system, org)
);

-- One row for every change that was about to leave the core: written in the transaction that marks the call,
-- so what happened to a change is known after any failure. No reference to runs: they are deleted earlier.
CREATE TABLE tool_changes (
    draft_id         uuid PRIMARY KEY,
    org_id           uuid NOT NULL DEFAULT charter_org(),
    run_id           uuid NOT NULL,
    agent            text NOT NULL,
    access_id        uuid NOT NULL,
    system           text NOT NULL,
    function         text NOT NULL,
    target           text NOT NULL DEFAULT '',
    recipient        text NOT NULL DEFAULT '',
    on_behalf        text NOT NULL DEFAULT '',   -- whose key it is, when the system tells, else its owner
    mode             text NOT NULL,              -- approval or auto
    approved_by      text NOT NULL DEFAULT '',
    approved_account uuid,
    fingerprint      text NOT NULL,
    at               timestamptz NOT NULL DEFAULT now(),
    outcome          text NOT NULL DEFAULT '' CHECK (outcome IN ('', 'done', 'unknown', 'refused', 'not_sent')),
    finished_at      timestamptz
);
CREATE INDEX tool_changes_agent_idx ON tool_changes (org_id, agent, at DESC);
ALTER TABLE tool_changes ENABLE ROW LEVEL SECURITY;
ALTER TABLE tool_changes FORCE ROW LEVEL SECURITY;
CREATE POLICY tool_changes_org ON tool_changes FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE tool_changes;
DROP TABLE system_stops;
ALTER TABLE webhook_events DROP COLUMN key_source;
ALTER TABLE drafts DROP COLUMN bound;
ALTER TABLE drafts DROP COLUMN access_id;
