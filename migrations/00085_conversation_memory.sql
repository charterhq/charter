-- +goose Up
-- What an agent remembers of a conversation that no longer fits into its input (spec 040): notes the core keeps by a model.
-- first_seq is the first message: the notes go with the messages, whatever deletes them.
CREATE TABLE conversation_memory (
    org_id       uuid NOT NULL DEFAULT charter_org(),
    agent        text NOT NULL,
    connection   text NOT NULL,
    conversation text NOT NULL,
    first_seq    bigint NOT NULL REFERENCES conversation_messages (seq) ON DELETE CASCADE,
    -- the last message the notes tell of; NULL while there were only failures
    through_seq  bigint,
    summary      jsonb,
    -- failures in a row, and the newest message at the last one
    failures     int NOT NULL DEFAULT 0,
    tried_seq    bigint NOT NULL DEFAULT 0,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, agent, connection, conversation),
    CHECK ((summary IS NULL) = (through_seq IS NULL))
);
CREATE INDEX conversation_memory_first_idx ON conversation_memory (first_seq);
ALTER TABLE conversation_memory ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversation_memory FORCE ROW LEVEL SECURITY;
CREATE POLICY conversation_memory_org ON conversation_memory FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE conversation_memory;
