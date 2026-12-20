-- +goose Up
-- The object a version was published from is of the organization of the version: the key says so, as
-- the keys of the other children of an organization do. A version from an object of another
-- organization is refused; one whose object goes keeps the version without it.
ALTER TABLE agent_versions DROP CONSTRAINT agent_versions_source_object_fkey;
ALTER TABLE agent_versions ADD CONSTRAINT agent_versions_source_object_fkey FOREIGN KEY (org_id, source_object)
    REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE SET NULL (source_object);

-- +goose Down
ALTER TABLE agent_versions DROP CONSTRAINT agent_versions_source_object_fkey;
ALTER TABLE agent_versions ADD CONSTRAINT agent_versions_source_object_fkey FOREIGN KEY (source_object)
    REFERENCES objects (id) ON DELETE SET NULL;
