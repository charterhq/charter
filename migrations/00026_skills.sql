-- +goose Up
-- Skill sources: git repositories the core reads skills from when a package names them by tag. Owned
-- like the MCP servers: the integrations file (file) or, later, the UI.
CREATE TABLE skill_sources (
    name       text PRIMARY KEY,
    owner      text NOT NULL CHECK (owner IN ('file', 'ui')),
    url        text NOT NULL,
    origin     text NOT NULL,
    auth       jsonb NOT NULL,
    agents     text[],                         -- NULL is "*"
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Snapshots of skills: the files of a folder of a skill source at a tag, with the commit and the digest
-- they had when a package first named them. Only added by publications; removed by the platform team.
CREATE TABLE skill_snapshots (
    source     text NOT NULL,
    path       text NOT NULL,
    version    text NOT NULL,
    commit     text NOT NULL,
    digest     text NOT NULL,
    files      jsonb NOT NULL,
    fetched_at timestamptz NOT NULL DEFAULT now(),
    fetched_by text NOT NULL,
    PRIMARY KEY (source, path, version)
);

-- +goose Down
DROP TABLE skill_snapshots;
DROP TABLE skill_sources;
