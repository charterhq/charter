-- +goose Up
-- A long text a person pasted into a message is kept as a file (spec 041): pasted says it is a part of what they said and not
-- a file of their own. A core of the release before sees a text file.
ALTER TABLE conversation_files ADD COLUMN pasted boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE conversation_files DROP COLUMN pasted;
