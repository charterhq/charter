-- +goose Up
-- An artifact of a transition says what it is for the stage it belongs to (kind, title) and where
-- people open it (url).
ALTER TABLE artifacts ADD COLUMN kind text NOT NULL DEFAULT '';
ALTER TABLE artifacts ADD COLUMN title text NOT NULL DEFAULT '';
ALTER TABLE artifacts ADD COLUMN url text NOT NULL DEFAULT '';
ALTER TABLE artifacts ADD COLUMN stage text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE artifacts DROP COLUMN stage;
ALTER TABLE artifacts DROP COLUMN url;
ALTER TABLE artifacts DROP COLUMN title;
ALTER TABLE artifacts DROP COLUMN kind;
