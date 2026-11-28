-- +goose Up
-- An agent's answer in a conversation about an object is written as it goes: the row appears with the
-- run (status running), its parts (tool calls, reasoning) are added while the model works, and the
-- final text closes it (done) or the run's end does (failed). Other conversations keep done rows only.
ALTER TABLE conversation_messages ADD COLUMN status text NOT NULL DEFAULT 'done';
ALTER TABLE conversation_messages ADD COLUMN parts jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE conversation_messages DROP COLUMN parts;
ALTER TABLE conversation_messages DROP COLUMN status;
