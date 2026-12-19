-- +goose Up
-- The files of a version as its publisher sent them (spec 012, FR-070): what people read on the tabs
-- Package and Versions. The stored package and the runs do not read them. A path is checked by the code
-- (fs.ValidPath). Versions from before this have none.
CREATE TABLE agent_version_files (
    version_id uuid NOT NULL REFERENCES agent_versions(id) ON DELETE CASCADE,
    path       text NOT NULL CHECK (path <> ''),
    content    bytea NOT NULL,
    size       integer NOT NULL,
    sha256     text NOT NULL,
    PRIMARY KEY (version_id, path)
);

-- +goose Down
-- loses the files of the versions; the stored packages and the runs are not touched
DROP TABLE agent_version_files;
