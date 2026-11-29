-- +goose Up
-- Files people attach to a message in a conversation about an object. A file is uploaded as soon as it
-- is attached and is a draft (message_seq NULL) until the message that carries it is sent; drafts are
-- deleted a day later, sent files go with their message. The bytes stay out of line (TOAST) and
-- uncompressed: images and PDF are compressed already.
CREATE TABLE conversation_files (
    id              uuid PRIMARY KEY,
    object_id       uuid NOT NULL REFERENCES objects(id) ON DELETE CASCADE,
    conversation_id uuid NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    message_seq     bigint REFERENCES conversation_messages(seq) ON DELETE CASCADE,
    name            text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('image', 'text', 'pdf')),
    media_type      text NOT NULL,
    size            bigint NOT NULL,
    sha256          text NOT NULL,
    uploaded_by     text NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    data            bytea NOT NULL,
    -- the text of a PDF, '' when it has no text layer
    text            text
);
ALTER TABLE conversation_files ALTER COLUMN data SET STORAGE EXTERNAL;
CREATE INDEX conversation_files_message_idx ON conversation_files (message_seq);
CREATE INDEX conversation_files_object_idx ON conversation_files (object_id);
CREATE INDEX conversation_files_drafts_idx ON conversation_files (created_at) WHERE message_seq IS NULL;
CREATE INDEX conversation_files_uploader_idx ON conversation_files (uploaded_by) WHERE message_seq IS NULL;

-- +goose Down
DROP TABLE conversation_files;
