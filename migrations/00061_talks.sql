-- +goose Up
-- A talk (spec 025, S3): a conversation of a person with an agent in the UI, about no object. It is the
-- person's own: account_id is who it is of, and the owner of the agent reads its runs without what was said.
ALTER TABLE conversations ALTER COLUMN object_id DROP NOT NULL;
ALTER TABLE conversations
    ADD COLUMN agent      text,
    ADD COLUMN connection text,
    ADD COLUMN account_id uuid REFERENCES accounts (id) ON DELETE RESTRICT,
    ADD COLUMN last_seq   bigint NOT NULL DEFAULT 0,
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now(),
    ADD CONSTRAINT conversations_about CHECK (num_nonnulls(agent, connection, account_id) = CASE WHEN object_id IS NULL THEN 3 ELSE 0 END);
CREATE INDEX conversations_account_idx ON conversations (account_id, updated_at DESC) WHERE object_id IS NULL;

-- The event log of a talk, as object_events of an object: seq is issued under the lock of its row.
CREATE TABLE conversation_events (
    conversation_id uuid NOT NULL,
    seq             bigint NOT NULL,
    type            text NOT NULL,
    data            jsonb NOT NULL,
    at              timestamptz NOT NULL DEFAULT now(),
    org_id          uuid NOT NULL DEFAULT charter_org(),
    PRIMARY KEY (conversation_id, seq),
    FOREIGN KEY (org_id, conversation_id) REFERENCES conversations (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX conversation_events_at_idx ON conversation_events (at);
ALTER TABLE conversation_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversation_events FORCE ROW LEVEL SECURITY;
CREATE POLICY conversation_events_org ON conversation_events FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- The talk a run answers; its row stays for as long as the run, so what was said stays closed.
ALTER TABLE runs ADD COLUMN conversation_id uuid;
ALTER TABLE runs ADD CONSTRAINT runs_conversation_id_fkey FOREIGN KEY (org_id, conversation_id)
    REFERENCES conversations (org_id, id) ON UPDATE CASCADE;
CREATE INDEX runs_conversation_idx ON runs (conversation_id) WHERE conversation_id IS NOT NULL;

-- +goose Down
-- the runs of talks would open to the owners of the agents: what was said goes with the talks
UPDATE runs SET envelope = '{}', input = NULL, output = NULL WHERE conversation_id IS NOT NULL;
DELETE FROM run_step_bodies b USING runs r WHERE r.id = b.run_id AND r.conversation_id IS NOT NULL;
DELETE FROM conversation_messages m USING conversations c WHERE m.conversation = c.id::text AND c.object_id IS NULL;
ALTER TABLE runs DROP COLUMN conversation_id;
DROP TABLE conversation_events;
DELETE FROM conversations WHERE object_id IS NULL;
ALTER TABLE conversations DROP CONSTRAINT conversations_about, DROP COLUMN agent, DROP COLUMN connection,
    DROP COLUMN account_id, DROP COLUMN last_seq, DROP COLUMN updated_at;
ALTER TABLE conversations ALTER COLUMN object_id SET NOT NULL;
