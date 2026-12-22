-- +goose Up
-- Trials (spec 026): a scenario of a draft or of a published version tried on an input. It is no run: no
-- action, no function that changes anything, no channel; what the agent would do is kept here.
CREATE TABLE trials (
    id          uuid PRIMARY KEY,
    org_id      uuid NOT NULL DEFAULT charter_org(),
    -- the package it goes on: the files of a draft as they are when it starts, or a version
    object_id   uuid,
    version_id  uuid,
    connection  text NOT NULL,
    scenario    text NOT NULL,
    input       jsonb NOT NULL,
    -- the digest of the files of the draft it went on, to tell a result of files changed since; '' for a version
    digest      text NOT NULL DEFAULT '',
    -- who asked, the creator of the draft or the owner of the agent; NULL – an event of a webhook of theirs
    by_account  uuid REFERENCES accounts (id) ON DELETE CASCADE,
    state       text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'failed')),
    -- why it failed: a code, and the words for people
    reason      text NOT NULL DEFAULT '',
    detail      text NOT NULL DEFAULT '',
    -- the answer as people would see it, and what the evaluation gave
    answer      text NOT NULL DEFAULT '',
    result      jsonb,
    created_at  timestamptz NOT NULL DEFAULT now(),
    started_at  timestamptz,
    finished_at timestamptz,
    FOREIGN KEY (org_id, object_id) REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE,
    FOREIGN KEY (org_id, version_id) REFERENCES agent_versions (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE,
    CHECK ((object_id IS NULL) <> (version_id IS NULL))
);
CREATE INDEX trials_object_idx ON trials (object_id, created_at DESC) WHERE object_id IS NOT NULL;
CREATE INDEX trials_version_idx ON trials (version_id) WHERE version_id IS NOT NULL;
CREATE INDEX trials_at_idx ON trials (created_at);
ALTER TABLE trials ENABLE ROW LEVEL SECURITY;
ALTER TABLE trials FORCE ROW LEVEL SECURITY;
CREATE POLICY trials_org ON trials FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- A webhook of an agent that is not published yet is of its draft; the publication hands the row over, so
-- the address and the key stay.
ALTER TABLE webhooks ALTER COLUMN agent DROP NOT NULL;
ALTER TABLE webhooks ADD COLUMN object_id uuid;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_of_check CHECK ((agent IS NULL) <> (object_id IS NULL));
ALTER TABLE webhooks ADD CONSTRAINT webhooks_object_key UNIQUE (object_id, connection, source);
ALTER TABLE webhooks ADD CONSTRAINT webhooks_object_fkey FOREIGN KEY (org_id, object_id)
    REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE;
-- an event of a draft is tried, or kept as a sample while the draft does not load
ALTER TABLE webhook_events DROP CONSTRAINT webhook_events_outcome_check;
ALTER TABLE webhook_events ADD CONSTRAINT webhook_events_outcome_check
    CHECK (outcome IN ('accepted', 'duplicate', 'filtered', 'rejected', 'held', 'trial', 'sample'));
ALTER TABLE webhook_events ADD COLUMN trial_ids uuid[] NOT NULL DEFAULT '{}';

-- So is a channel its creator proved: the answers of the trials go there.
ALTER TABLE connection_places DROP CONSTRAINT connection_places_pkey;
ALTER TABLE connection_places ALTER COLUMN agent DROP NOT NULL;
ALTER TABLE connection_places ADD COLUMN object_id uuid;
ALTER TABLE connection_places ADD CONSTRAINT connection_places_of_check CHECK ((agent IS NULL) <> (object_id IS NULL));
ALTER TABLE connection_places ADD CONSTRAINT connection_places_key UNIQUE NULLS NOT DISTINCT (org_id, agent, object_id, system, channel);
ALTER TABLE connection_places ADD CONSTRAINT connection_places_object_fkey FOREIGN KEY (org_id, object_id)
    REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE;

-- +goose Down
DELETE FROM connection_places WHERE agent IS NULL;
ALTER TABLE connection_places DROP COLUMN object_id;
ALTER TABLE connection_places ALTER COLUMN agent SET NOT NULL;
ALTER TABLE connection_places ADD PRIMARY KEY (org_id, agent, system, channel);
DELETE FROM webhooks WHERE agent IS NULL;
DELETE FROM webhook_events WHERE outcome IN ('trial', 'sample');
ALTER TABLE webhook_events DROP COLUMN trial_ids;
ALTER TABLE webhook_events DROP CONSTRAINT webhook_events_outcome_check;
ALTER TABLE webhook_events ADD CONSTRAINT webhook_events_outcome_check
    CHECK (outcome IN ('accepted', 'duplicate', 'filtered', 'rejected', 'held'));
ALTER TABLE webhooks DROP COLUMN object_id;
ALTER TABLE webhooks ALTER COLUMN agent SET NOT NULL;
DROP TABLE trials;
