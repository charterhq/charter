-- +goose Up
-- A version published from an object remembers the object it came from and who confirmed it: the
-- owners of that object may publish the next version over it, others need the platform.
ALTER TABLE agent_versions ADD COLUMN source_object uuid REFERENCES objects(id) ON DELETE SET NULL;
ALTER TABLE agent_versions ADD COLUMN published_by text NOT NULL DEFAULT '';
-- What people saw when they confirmed a publication: the run compares it with the registry before it publishes.
ALTER TABLE drafts ADD COLUMN summary jsonb;

-- +goose Down
ALTER TABLE drafts DROP COLUMN summary;
ALTER TABLE agent_versions DROP COLUMN published_by;
ALTER TABLE agent_versions DROP COLUMN source_object;
