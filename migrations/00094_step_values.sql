-- +goose Up
-- A step takes a value of the answer of a step before it (spec 034). refs are the values its arguments lack yet: the mark
-- in their place, the step and the field they come from. action stays what people agreed to, sent is what went.
ALTER TABLE drafts ADD COLUMN refs jsonb, ADD COLUMN sent jsonb;

-- +goose Down
ALTER TABLE drafts DROP COLUMN refs, DROP COLUMN sent;
