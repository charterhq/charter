-- +goose Up
-- The name of a conversation the core gave itself: the start of its first message, until the model of an
-- answer names what it is about. A name people gave is theirs. Conversations from before keep their names.
ALTER TABLE conversations ADD COLUMN title_auto boolean NOT NULL DEFAULT false;
-- What the model said in the fields of the core beside its output – names, what to start over the object:
-- every model attempt writes it, the validating stage acts on it, the end of the run clears it.
ALTER TABLE runs ADD COLUMN said jsonb;

-- +goose Down
ALTER TABLE runs DROP COLUMN said;
ALTER TABLE conversations DROP COLUMN title_auto;
