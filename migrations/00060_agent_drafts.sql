-- +goose Up
-- The draft of a published agent (spec 025, S2): the object its changes live in and the version they are
-- made on, the base. One draft per agent: the key says so. The files of the base stay with the version,
-- the object keeps only what changed.
CREATE UNIQUE INDEX agent_versions_org_id ON agent_versions (org_id, id);
CREATE TABLE agent_drafts (
    agent           text NOT NULL,
    org_id          uuid NOT NULL DEFAULT charter_org(),
    object_id       uuid NOT NULL,
    base_version_id uuid NOT NULL,
    -- the paths both the draft and a newer version changed: path to the digest of the change of the draft
    -- when it was moved to that version. A conflict is over once the change is another one or is gone.
    conflicts       jsonb NOT NULL DEFAULT '{}',
    opened_by       text NOT NULL DEFAULT '',
    opened_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent, org_id),
    UNIQUE (object_id),
    FOREIGN KEY (agent, org_id) REFERENCES agents (name, org_id) ON UPDATE CASCADE ON DELETE CASCADE,
    FOREIGN KEY (org_id, object_id) REFERENCES objects (org_id, id) ON UPDATE CASCADE ON DELETE CASCADE,
    FOREIGN KEY (org_id, base_version_id) REFERENCES agent_versions (org_id, id) ON UPDATE CASCADE
);
ALTER TABLE agent_drafts ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_drafts FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_drafts_org ON agent_drafts FOR ALL
    USING ((SELECT charter_system()) OR org_id = (SELECT charter_org()))
    WITH CHECK ((SELECT charter_system()) OR org_id = (SELECT charter_org()));

-- +goose Down
DROP TABLE agent_drafts;
DROP INDEX agent_versions_org_id;
