// Package registry keeps agents, their package versions and the kill switch.
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/charterhq/charter/internal/entitlement"
	"io/fs"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/object"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
)

// Agent identifies an agent and its owner.
type Agent struct {
	Name string
	Team string
	// OwnerID is the account that owns a new agent; uuid.Nil gives it to the service account of the
	// platform. A publication never changes the owner of an existing agent: Transfer does.
	OwnerID uuid.UUID
}

// Apply stores a compiled package version without its source digest (tests, old callers).
func Apply(ctx context.Context, pool *pgxpool.Pool, a Agent, version, gitSHA string, pkg json.RawMessage) (string, error) {
	return ApplySource(ctx, pool, a, version, gitSHA, "", pkg)
}

// ApplySource stores a package version and makes it current for new runs. Runs already started keep
// the version they started on.
//
// A version is immutable by its source: the same version with the same source files is accepted
// again, and its compiled form is replaced when a newer core compiles it differently. Other source
// under the same version is refused. A version stored before source digests existed accepts its
// first digest once; from then on it is checked.
func ApplySource(ctx context.Context, pool *pgxpool.Pool, a Agent, version, gitSHA, sourceDigest string, stored json.RawMessage, files ...pkg.SourceFile) (string, error) {
	return ApplySourceWith(ctx, pool, nil, a, version, gitSHA, sourceDigest, stored, files...)
}

// ApplySourceWith is ApplySource asking points the entitlements of a publication.
func ApplySourceWith(ctx context.Context, pool *pgxpool.Pool, points *entitlement.Points, a Agent, version, gitSHA, sourceDigest string, stored json.RawMessage, files ...pkg.SourceFile) (string, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// the platform's own apply (agentd apply): its connections are granted as they declare
	id, err := ApplySourceTx(ctx, tx, a, version, gitSHA, sourceDigest, stored, Origin{Grant: true, Files: files, Points: points})
	if err != nil {
		return "", err
	}
	by := audit.Actor{Name: "agentd", Kind: audit.KindSystem, Source: audit.SourceCLI}
	if err := audit.Write(ctx, tx, by.Entry(audit.PackageApply, a.Name, map[string]any{"version": version, "git_sha": gitSHA})); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// Origin says where a version came from when it was published from an object: the object and who
// confirmed it. The team of an existing agent stays as it is then.
type Origin struct {
	Object      *uuid.UUID
	PublishedBy string
	// Grant: the platform publishes, its connections are granted (run.GrantPublished) by GrantBy.
	// A publication from an object never grants.
	Grant   bool
	GrantBy audit.Actor
	// Files are the files of the package as its publisher sent them: kept with the version, never
	// changed after (spec 012, FR-070). A version applied again keeps its files; one without files
	// (from before them) takes them.
	Files []pkg.SourceFile
	// Points ask agents.create and agents.publish in the transaction of the publication (spec 021):
	// every path that writes a version comes through here. nil allows everything.
	Points *entitlement.Points
}

// SettingsSHA starts the git_sha of a version made in the settings of an agent; the version it was made
// of follows.
const SettingsSHA = "settings:"

// serviceOwner is the service account in SQL: the owner of an agent nobody was named for.
const serviceOwner = `(SELECT id FROM accounts WHERE issuer = 'charter' AND subject = 'platform')`

// ApplySourceTx is ApplySource inside the caller's transaction: a transition writes the version, its
// artifact and the stage of the object together.
func ApplySourceTx(ctx context.Context, tx pgx.Tx, a Agent, version, gitSHA, sourceDigest string, pkg json.RawMessage, o Origin) (string, error) {
	var canon any
	if err := json.Unmarshal(pkg, &canon); err != nil {
		return "", fmt.Errorf("package is not JSON: %w", err)
	}
	b, err := json.Marshal(canon)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	// the owner is written once, with the agent; the row stays locked to the end of the transaction
	upsert := `INSERT INTO agents (name, team, owner_id) VALUES ($1, $2, coalesce($3, ` + serviceOwner + `))
		ON CONFLICT (name, org_id) DO UPDATE SET team = excluded.team`
	if o.Object != nil {
		upsert = `INSERT INTO agents (name, team, owner_id) VALUES ($1, $2, coalesce($3, ` + serviceOwner + `))
		ON CONFLICT (name, org_id) DO UPDATE SET team = agents.team`
	}
	var owner *uuid.UUID
	if a.OwnerID != uuid.Nil {
		owner = &a.OwnerID
	}
	if err := nameFree(ctx, tx, a.Name, false); err != nil {
		return "", err
	}
	var created, service bool
	var org, ownerID uuid.UUID
	if err := tx.QueryRow(ctx, upsert+` RETURNING xmax = 0, owner_id = `+serviceOwner+`, org_id, owner_id`, a.Name, a.Team, owner).
		Scan(&created, &service, &org, &ownerID); err != nil {
		return "", err
	}
	// an organization read only or stopped publishes nothing (spec 021)
	if err := o.Points.Managed(ctx, org); err != nil {
		return "", err
	}
	if o.Points.Checks() {
		// the subject is the owner of the agent in its organization; a publication of the platform
		// (Grant) acts with the platform role
		s := entitlement.Subject{Org: org, Account: ownerID, Admin: o.Grant, Agent: a.Name}
		if created {
			// counted with the new agent written, under the lock of the name (spec 021)
			if err := o.Points.Do(ctx, tx, entitlement.AgentsCreate, s); err != nil {
				return "", err
			}
		}
		if err := o.Points.Allowed(ctx, entitlement.AgentsPublish, s); err != nil {
			return "", err
		}
	}
	if o.Points.Subscribed() {
		if created {
			if err := o.Points.Emit(ctx, tx, entitlement.Event{Key: "agent:" + a.Name + ":create", Org: org, Action: entitlement.EventAgentsCreate,
				Account: ownerID, Agent: a.Name, Quantities: map[string]float64{"n": 1}}); err != nil {
				return "", err
			}
		}
		if err := o.Points.Emit(ctx, tx, entitlement.Event{Key: "agent:" + a.Name + ":publish:" + version, Org: org, Action: entitlement.EventAgentsPublish,
			Account: ownerID, Agent: a.Name, Quantities: map[string]float64{"n": 1}, Attrs: map[string]any{"version": version}}); err != nil {
			return "", err
		}
	}
	if created && service {
		// "*" of the registry of integrations is the agents of the service account: every replica
		// reads its snapshot again
		if _, err := tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`); err != nil {
			return "", err
		}
	}
	if err := checkObjectSchema(ctx, tx, a.Name, b); err != nil {
		return "", err
	}
	id := uuid.New()
	keep, err := settingsOver(ctx, tx, a.Name, version)
	if err != nil {
		return "", err
	}
	applied := `now()`
	if keep != "" {
		applied = `agent_versions.applied_at`
	}
	// the origin columns are written only for a publication from an object: other callers work on an
	// older schema too (migration tests apply packages before they migrate further)
	insert := `INSERT INTO agent_versions (id, agent, version, git_sha, digest, source_digest, package, applied_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())`
	args := []any{id, a.Name, version, gitSHA, hex.EncodeToString(sum[:]), sourceDigest, b}
	if o.Object != nil || o.PublishedBy != "" {
		insert = `INSERT INTO agent_versions (id, agent, version, git_sha, digest, source_digest, package, applied_at, source_object, published_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now(), $8, $9)`
		args = append(args, o.Object, o.PublishedBy)
	}
	if err := tx.QueryRow(ctx, insert+`
		ON CONFLICT (agent, version, org_id) DO UPDATE
		SET applied_at = `+applied+`, package = excluded.package, digest = excluded.digest,
		    source_digest = CASE WHEN excluded.source_digest <> '' THEN excluded.source_digest ELSE agent_versions.source_digest END
		WHERE CASE
		    WHEN excluded.source_digest <> '' AND agent_versions.source_digest <> ''
		        THEN agent_versions.source_digest = excluded.source_digest
		    WHEN excluded.source_digest <> '' THEN true -- stored before source digests: takes the first one
		    ELSE agent_versions.digest = excluded.digest
		END
		RETURNING id`, args...).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// A version is immutable: the same number with other content would silently keep the old package.
			return "", fmt.Errorf("%w: %s %s", ErrVersionChanged, a.Name, version)
		}
		return "", err
	}
	if err := writeFiles(ctx, tx, id, o.Files); err != nil {
		return "", err
	}
	if o.Grant && o.Object == nil && keep == "" {
		if err := run.GrantPublished(ctx, tx, a.Name, id, b, o.GrantBy); err != nil {
			return "", err
		}
	}
	return id.String(), nil
}

// settingsOver is the current version of the agent when it was made in the settings and version, another
// one, is there already; else "". The older one does not become current then: a deploy that applies the
// same files again would undo what the owner changed. Everywhere else an older version published again
// becomes current, that is how a version is rolled back.
func settingsOver(ctx context.Context, tx pgx.Tx, agent, version string) (string, error) {
	var current string
	err := tx.QueryRow(ctx, `
		SELECT c.version FROM (SELECT version, git_sha FROM agent_versions
			WHERE agent = $1 AND org_id = charter_org() AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1) c
		WHERE starts_with(c.git_sha, $3) AND c.version <> $2
		  AND EXISTS (SELECT 1 FROM agent_versions WHERE agent = $1 AND org_id = charter_org() AND version = $2)`,
		agent, version, SettingsSHA).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return current, err
}

// KeptOver is the current version of the agent when it stayed current over version, just published
// again (settingsOver); "" – version is current.
func KeptOver(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, agent, version string) (string, error) {
	var current string
	err := q.QueryRow(ctx, `SELECT version FROM agent_versions
		WHERE agent = $1 AND org_id = charter_org() AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`, agent).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) || current == version {
		return "", nil
	}
	return current, err
}

// KeptOver is KeptOver for the store.
func (s *Store) KeptOver(ctx context.Context, agent, version string) (string, error) {
	return KeptOver(ctx, s.Pool, agent, version)
}

// ErrSchemaChanged means the new version's object schema would break objects of the current one.
var ErrSchemaChanged = errors.New("object schema change would break existing objects")

// checkObjectSchema: objects live across versions, so the state schema of a new version may only
// add fields to the current one (see object.Compatible).
func checkObjectSchema(ctx context.Context, tx pgx.Tx, agent string, pkg []byte) error {
	var next struct {
		Object *struct {
			Schema string `json:"schema"`
		} `json:"object"`
	}
	if err := json.Unmarshal(pkg, &next); err != nil {
		return err
	}
	var cur string
	err := tx.QueryRow(ctx, `
		SELECT coalesce(package -> 'object' ->> 'schema', '') FROM agent_versions
		WHERE agent = $1 AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`, agent).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && cur == "" {
		return nil
	}
	if err != nil {
		return err
	}
	if next.Object == nil {
		return fmt.Errorf("%w: %s drops spec.object", ErrSchemaChanged, agent)
	}
	if ps := object.Compatible(json.RawMessage(cur), json.RawMessage(next.Object.Schema)); len(ps) > 0 {
		return fmt.Errorf("%w: %s", ErrSchemaChanged, strings.Join(ps, "; "))
	}
	return nil
}

// ErrVersionChanged means the version is already applied with different content.
var ErrVersionChanged = errors.New("version already applied with different content, bump the version")

// Suspend switches an agent off (connection "" means the whole agent) with no scope: tests and the
// core itself. Takes effect for new runs at once. People and tokens go through Store.Switch.
func Suspend(ctx context.Context, pool *pgxpool.Pool, agent, connection string, by audit.Actor, reason string, byPlatform bool) error {
	state := "off_owner"
	if byPlatform {
		state = "off_platform"
	}
	return setSwitch(ctx, pool, agent, connection, state, by, reason)
}

// Pause holds an agent paused (connection "" means the whole agent) with no scope: new runs do not
// start, begun ones finish. People and tokens go through Store.Switch.
func Pause(ctx context.Context, pool *pgxpool.Pool, agent, connection string, by audit.Actor, reason string, byPlatform bool) error {
	state := "paused_owner"
	if byPlatform {
		state = "paused_platform"
	}
	return setSwitch(ctx, pool, agent, connection, state, by, reason)
}

// Resume switches an agent back on, with no scope.
func Resume(ctx context.Context, pool *pgxpool.Pool, agent, connection string, by audit.Actor, reason string) error {
	return setSwitch(ctx, pool, agent, connection, "on", by, reason)
}

func setSwitch(ctx context.Context, pool *pgxpool.Pool, agent, connection, state string, by audit.Actor, reason string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeSwitch(ctx, tx, agent, connection, state, by, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func writeSwitch(ctx context.Context, tx pgx.Tx, agent, connection, state string, by audit.Actor, reason string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO switches (agent, connection, state, reason, changed_by) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (agent, connection, org_id) DO UPDATE
		SET state = excluded.state, reason = excluded.reason, changed_by = excluded.changed_by, changed_at = now()`,
		agent, connection, state, reason, by.Name); err != nil {
		return err
	}
	return audit.Write(ctx, tx, by.Entry(audit.Switch, agent, map[string]string{"state": state, "reason": reason, "connection": connection}))
}

// CheckApply says, without writing, whether ApplySourceTx would refuse the version: other source under
// the same version (ErrVersionChanged) or an object schema that would break existing objects.
func CheckApply(ctx context.Context, tx pgx.Tx, agent, version, sourceDigest string, pkg json.RawMessage) error {
	var stored string
	err := tx.QueryRow(ctx, `SELECT source_digest FROM agent_versions WHERE agent = $1 AND version = $2`, agent, version).Scan(&stored)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case stored != "" && sourceDigest != "" && stored != sourceDigest:
		return fmt.Errorf("%w: %s %s", ErrVersionChanged, agent, version)
	}
	return checkObjectSchema(ctx, tx, agent, pkg)
}

// writeFiles keeps the files of version id once: a version that has files keeps them as they are, so a
// version never shows a mix of two sets (the contract: files come only to a version that has none).
func writeFiles(ctx context.Context, tx pgx.Tx, id uuid.UUID, files []pkg.SourceFile) error {
	if len(files) == 0 {
		return nil
	}
	paths, contents, sums := make([]string, len(files)), make([][]byte, len(files)), make([]string, len(files))
	for i, f := range files {
		if !fs.ValidPath(f.Path) || f.Path == "." {
			return fmt.Errorf("a file of the package: bad path %q", f.Path)
		}
		paths[i], contents[i], sums[i] = f.Path, f.Content, f.SHA256
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO agent_version_files (version_id, path, content, size, sha256)
		SELECT $1, p, c, length(c), s FROM unnest($2::text[], $3::bytea[], $4::text[]) AS f(p, c, s)
		WHERE NOT EXISTS (SELECT 1 FROM agent_version_files WHERE version_id = $1)
		ON CONFLICT (version_id, path) DO NOTHING`, id, paths, contents, sums)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	// what changed is kept with the version: its own against the version before it with files, and the
	// next one with files against it, as a version from before files may get its files after newer ones
	if _, err := tx.Exec(ctx, `UPDATE agent_versions SET has_files = true WHERE id = $1`, id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_versions x SET changed = `+changedOf+`
		WHERE x.id = $1 OR x.id = (
		    SELECT n.id FROM agent_versions n, agent_versions me
		    WHERE me.id = $1 AND n.agent = me.agent AND n.has_files AND (n.created_at, n.version) > (me.created_at, me.version)
		    ORDER BY n.created_at, n.version LIMIT 1)`, id)
	return err
}

// changedOf is what version x changed against the version before it with files (the order of the list
// of versions): files added (A) and changed (M) by path, then removed (D); none for the first one.
// Migration 00037 fills the versions from before it with the same query.
const changedOf = `coalesce((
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
	) d), '[]')`
