-- +goose Up
-- What each version changed against the version before it with files, kept with the version when its
-- files are written: the list of versions reads two columns instead of the files of every version listed.
ALTER TABLE agent_versions
    ADD COLUMN has_files boolean NOT NULL DEFAULT false,
    ADD COLUMN changed jsonb NOT NULL DEFAULT '[]';

UPDATE agent_versions v SET has_files = true
WHERE EXISTS (SELECT 1 FROM agent_version_files f WHERE f.version_id = v.id);

UPDATE agent_versions x SET changed = coalesce((
    SELECT jsonb_agg(jsonb_build_object('status', d.status, 'path', d.path) ORDER BY d.gone, d.path COLLATE "C")
    FROM (
        SELECT p.id FROM agent_versions p
        WHERE p.agent = x.agent AND p.has_files AND (p.created_at, p.version) < (x.created_at, x.version)
        ORDER BY p.created_at DESC, p.version DESC LIMIT 1
    ) prev, LATERAL (
        SELECT CASE WHEN o.path IS NULL THEN 'A' WHEN c.path IS NULL THEN 'D' ELSE 'M' END AS status,
               coalesce(c.path, o.path) AS path, c.path IS NULL AS gone
        FROM (SELECT path, sha256 FROM agent_version_files WHERE version_id = x.id) c
        FULL JOIN (SELECT path, sha256 FROM agent_version_files WHERE version_id = prev.id) o ON o.path = c.path
        WHERE c.sha256 IS DISTINCT FROM o.sha256
    ) d), '[]')
WHERE x.has_files;

-- +goose Down
ALTER TABLE agent_versions DROP COLUMN changed, DROP COLUMN has_files;
