// Package publish loads, checks and stores agent packages for every way a package reaches the
// registry: POST /v1/packages, agentd apply and the built-in action @publish of an object's transition.
package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
)

// Limits of a package published from an object: it is written by a model and kept in the object's
// state, so it is far smaller than an archive from Git may be.
const (
	MaxFiles = 200
	MaxBytes = 256 << 10
)

// Loaded is a package checked and compiled, ready to store.
type Loaded struct {
	Package *pkg.Package
	Stored  json.RawMessage
	Source  string // the source digest
	// Skills are the skills the version carries; Warnings what fetching them said.
	Skills   []run.SkillInfo
	Warnings []string
}

// Skills fetches the skills a package names from skill sources (internal/skills.Resolver).
type Skills interface {
	// Stored is the compiled package of the version already published from the same source files.
	Stored(ctx context.Context, agent, version, sourceDigest string) (json.RawMessage, error)
	Resolve(ctx context.Context, agent string, refs []pkg.SkillRef, dryRun bool) ([]pkg.SkillFiles, []string, error)
}

// Fetch says what FromFS does with skills of skill sources.
type Fetch int

const (
	// FetchNone leaves them out: a check of the files only.
	FetchNone Fetch = iota
	// FetchDry fetches them without keeping a snapshot.
	FetchDry
	// FetchKeep fetches them and keeps the snapshots: a publication.
	FetchKeep
)

// UnknownFormats lists connections that name a webhook format this core has no driver for. The format
// schema only checks the name, the installation decides which formats exist.
func UnknownFormats(p *pkg.Package, formats map[string]bool) pkg.Problems {
	var ps pkg.Problems
	for _, c := range p.Connections {
		for src, t := range c.Spec.Triggers {
			if t.Receiver == "" || t.Receiver == "raw" || t.Receiver == run.ReceiverWeb {
				continue
			}
			if !formats[t.Receiver] {
				ps = append(ps, pkg.Problem{File: c.File, Msg: "trigger " + src + ": this core has no webhook format " + t.Receiver})
			}
		}
	}
	return ps
}

// FromFS loads a package directory, checks it like agentctl validate and against the formats of the
// installation (nil skips that check), and compiles it.
func FromFS(ctx context.Context, fsys fs.FS, formats map[string]bool, sk Skills, fetch Fetch) (Loaded, pkg.Problems, error) {
	p, problems := pkg.Load(fsys)
	if problems != nil {
		return Loaded{}, problems, nil
	}
	if formats != nil {
		if missing := UnknownFormats(p, formats); len(missing) > 0 {
			return Loaded{}, missing, nil
		}
	}
	src, err := pkg.SourceDigest(fsys)
	if err != nil {
		return Loaded{}, nil, err
	}
	l := Loaded{Package: p, Source: src}
	if len(p.SkillRefs) > 0 && fetch != FetchNone {
		if sk == nil {
			return Loaded{}, pkg.Problems{{File: "agent.yml", Msg: "skills of skill sources are fetched by a core with the integrations of an installation"}}, nil
		}
		m := p.Agent.Metadata
		// the same version from the same files again: its package is kept, no git is read
		if stored, err := sk.Stored(ctx, m.Name, m.Version, src); err != nil {
			return Loaded{}, nil, err
		} else if stored != nil {
			var st pkg.Stored
			_ = json.Unmarshal(stored, &st)
			l.Stored, l.Skills = stored, st.Skills
			return l, nil, nil
		}
		fetched, warnings, err := sk.Resolve(ctx, m.Name, p.SkillRefs, fetch == FetchDry)
		if err != nil {
			return Loaded{}, nil, err
		}
		if ps := pkg.AddSkills(p, fetched); ps != nil {
			return Loaded{}, ps, nil
		}
		l.Warnings = warnings
	}
	if l.Stored, err = pkg.Compile(p); err != nil {
		return Loaded{}, nil, err
	}
	l.Skills = pkg.SkillInfos(p.SkillFiles)
	return l, nil, nil
}

// Files turns the files of an object into a package directory.
func Files(files []run.PublishFile) (fs.FS, error) {
	if len(files) == 0 {
		return nil, &run.PublishError{Code: "invalid", Msg: "the package has no files"}
	}
	if len(files) > MaxFiles {
		return nil, &run.PublishError{Code: "too_large", Msg: fmt.Sprintf("%d files, at most %d", len(files), MaxFiles)}
	}
	out := fstest.MapFS{}
	total := 0
	for _, f := range files {
		name := path.Clean(strings.TrimPrefix(f.Path, "./"))
		if !fs.ValidPath(name) || name == "." {
			return nil, &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("bad path %q", f.Path)}
		}
		if _, dup := out[name]; dup {
			return nil, &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("%s is there twice", name)}
		}
		total += len(f.Content)
		out[name] = &fstest.MapFile{Data: []byte(f.Content), Mode: 0o644}
	}
	if total > MaxBytes {
		return nil, &run.PublishError{Code: "too_large", Msg: fmt.Sprintf("%d bytes, at most %d", total, MaxBytes)}
	}
	return out, nil
}

// Publisher publishes packages made of an object's files (run.Packages).
type Publisher struct {
	Pool *pgxpool.Pool
	// Formats are the webhook formats of the installation besides raw.
	Formats map[string]bool
	// ToolKeys says whether the registry of integrations knows a name already (access, agents of a
	// server, an own key by template): a new agent may not take it, it would get what is meant for
	// another. nil knows no names.
	ToolKeys func(ctx context.Context, name string) (bool, error)
	// Warnings are what the installation says of the tools of a package (refs without a server,
	// functions without access); nil says nothing.
	Warnings func(agent string, stored []byte) []string
	// URL is the public address of the core, for the link of the artifact; empty leaves the link out.
	URL string
	// Skills fetches skills of skill sources; nil refuses packages that name them.
	Skills Skills
}

var _ run.Packages = (*Publisher)(nil)

func (p *Publisher) load(ctx context.Context, files []run.PublishFile, fetch Fetch) (Loaded, error) {
	fsys, err := Files(files)
	if err != nil {
		return Loaded{}, err
	}
	l, problems, err := FromFS(ctx, fsys, p.Formats, p.Skills, fetch)
	var se interface{ Status() int }
	if errors.As(err, &se) {
		return Loaded{}, &run.PublishError{Code: "invalid", Msg: err.Error()}
	}
	if err != nil {
		return Loaded{}, &run.PublishError{Code: "invalid", Msg: err.Error()}
	}
	if problems != nil {
		var ps []string
		for _, pr := range problems {
			ps = append(ps, pr.String())
		}
		return Loaded{}, &run.PublishError{Code: "invalid", Msg: "the package has problems", Problems: ps}
	}
	return l, nil
}

// current is what the registry holds for an agent now.
type current struct {
	exists       bool
	sourceObject *uuid.UUID
	connections  map[string]string // name → status
}

func readCurrent(ctx context.Context, q pgx.Tx, agent string) (current, error) {
	var c current
	var pkgJSON []byte
	err := q.QueryRow(ctx, `
		SELECT v.source_object, v.package FROM agents a
		LEFT JOIN LATERAL (SELECT source_object, package FROM agent_versions
			WHERE agent = a.name AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1) v ON true
		WHERE a.name = $1`, agent).Scan(&c.sourceObject, &pkgJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.exists = true
	var stored run.Package
	if len(pkgJSON) > 0 {
		if err := json.Unmarshal(pkgJSON, &stored); err != nil {
			return c, err
		}
	}
	c.connections = map[string]string{}
	for name, conn := range stored.Connections {
		c.connections[name] = conn.Status
	}
	return c, nil
}

// check runs every refusal that does not depend on who confirms, in q, and makes the summary.
func (p *Publisher) check(ctx context.Context, q pgx.Tx, l Loaded, objectAgent string, objectID uuid.UUID) (run.PublishSummary, error) {
	m := l.Package.Agent.Metadata
	if m.Name == objectAgent {
		return run.PublishSummary{}, &run.PublishError{Code: "self_target", Msg: "the package is named " + m.Name + ", the agent that writes it"}
	}
	cur, err := readCurrent(ctx, q, m.Name)
	if err != nil {
		return run.PublishSummary{}, err
	}
	if !cur.exists && p.ToolKeys != nil {
		known, err := p.ToolKeys(ctx, m.Name)
		if err != nil {
			return run.PublishSummary{}, &run.PublishError{Code: "tool_key", Msg: "cannot check the keys of " + m.Name + " now"}
		}
		if known {
			return run.PublishSummary{}, &run.PublishError{Code: "tool_key",
				Msg: "the integrations registry already has access or a key for " + m.Name + ": pick another name"}
		}
	}
	if err := registry.CheckApply(ctx, q, m.Name, m.Version, l.Source, l.Stored); err != nil {
		return run.PublishSummary{}, registryErr(err)
	}
	s := run.PublishSummary{Agent: m.Name, Version: m.Version, New: !cur.exists, ModelClass: l.Package.Agent.Spec.Model.Class,
		Connections: []run.PublishConnection{}, Launches: []string{}, Tools: []run.PublishTool{}, Identities: []string{}, Warnings: []string{},
		Skills: []run.SkillInfo{}}
	s.Skills = append(s.Skills, l.Skills...)
	s.Warnings = append(s.Warnings, l.Warnings...)
	if p.Warnings != nil {
		s.Warnings = append(s.Warnings, p.Warnings(m.Name, l.Stored)...)
	}
	// the line of drafts: the current version came from this draft, or from one an owner of this draft
	// also owns (a draft made from the agent); anything else replaces someone else's agent
	if cur.exists {
		same := false
		if cur.sourceObject != nil {
			if err := q.QueryRow(ctx, `
				SELECT $1::uuid = $2::uuid OR EXISTS (SELECT 1 FROM object_members a JOIN object_members b ON a.person = b.person
				               WHERE a.object_id = $1::uuid AND b.object_id = $2::uuid AND a.role = 'owner' AND b.role = 'owner')`,
				*cur.sourceObject, objectID).Scan(&same); err != nil {
				return run.PublishSummary{}, err
			}
		}
		if !same {
			s.Overwrites = m.Name
		}
	}
	for _, name := range sortedKeys(l.Package.Connections) {
		c := l.Package.Connections[name]
		if c.Spec.Status == "active" && cur.connections[name] != "active" {
			return run.PublishSummary{}, &run.PublishError{Code: "active_connection",
				Msg: "connection " + name + " is active: a package published from an object starts in shadow"}
		}
		s.Connections = append(s.Connections, run.PublishConnection{Name: name, Status: c.Spec.Status})
	}
	for _, name := range sortedKeys(l.Package.Scenarios) {
		for _, t := range l.Package.Scenarios[name].Spec.Triggers {
			launch := t.Type + ":" + t.Source
			if t.Schedule != "" {
				launch += " (" + t.Schedule + ")"
			}
			s.Launches = append(s.Launches, launch)
		}
	}
	for _, t := range l.Package.Agent.Spec.Tools {
		s.Tools = append(s.Tools, run.PublishTool{Tool: t.Ref, Functions: append([]string{}, t.Functions...)})
	}
	for _, id := range l.Package.Agent.Spec.Identities {
		var other string
		err := q.QueryRow(ctx, `
			SELECT v.agent FROM agent_versions v
			WHERE v.agent <> $1 AND v.applied_at = (SELECT max(applied_at) FROM agent_versions WHERE agent = v.agent)
			  AND v.package -> 'agent' -> 'spec' -> 'identities' @> jsonb_build_array(jsonb_build_object('system', $2::text, 'account', $3::text))
			LIMIT 1`, m.Name, id.System, id.Account).Scan(&other)
		if err == nil {
			return run.PublishSummary{}, &run.PublishError{Code: "identity_taken", Msg: id.System + ":" + id.Account + " is the account of " + other}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return run.PublishSummary{}, err
		}
		s.Identities = append(s.Identities, id.System+":"+id.Account)
	}
	return s, nil
}

func registryErr(err error) error {
	switch {
	case errors.Is(err, registry.ErrVersionChanged):
		return &run.PublishError{Code: "version_changed", Msg: err.Error()}
	case errors.Is(err, registry.ErrSchemaChanged):
		return &run.PublishError{Code: "schema_changed", Msg: err.Error()}
	}
	return err
}

// Check says whether the files load as a package; the registry is not read.
func (p *Publisher) Check(files []run.PublishFile) error {
	_, err := p.load(context.Background(), files, FetchNone)
	return err
}

// Prepare checks the files against the registry without writing and says what publishing them does.
func (p *Publisher) Prepare(ctx context.Context, files []run.PublishFile, objectAgent string, objectID uuid.UUID) (run.PublishSummary, error) {
	l, err := p.load(ctx, files, FetchDry)
	if err != nil {
		return run.PublishSummary{}, err
	}
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return run.PublishSummary{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return p.check(ctx, tx, l, objectAgent, objectID)
}

// MayPublish: anyone who may publish may publish a new agent; over an existing one only the platform
// or a current owner of the object its version came from.
func (p *Publisher) MayPublish(ctx context.Context, files []run.PublishFile, by string, platform bool) error {
	if platform {
		return nil
	}
	l, err := p.load(ctx, files, FetchNone)
	if err != nil {
		return err
	}
	name := l.Package.Agent.Metadata.Name
	var exists, owner bool
	if err := p.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM agents WHERE name = $1),
		       EXISTS (SELECT 1 FROM agent_versions v JOIN object_members m ON m.object_id = v.source_object
		               WHERE v.agent = $1 AND v.applied_at = (SELECT max(applied_at) FROM agent_versions WHERE agent = $1)
		                 AND m.person = $2 AND m.role = 'owner')`, name, by).Scan(&exists, &owner); err != nil {
		return err
	}
	if exists && !owner {
		return &run.PublishError{Code: "name_taken", Msg: "agent " + name + " exists: only the platform or an owner of the draft it came from publishes over it"}
	}
	return nil
}

// Publish stores the version in tx, under a lock of the agent's row: two publications of one name do
// not pass each other. The team and the owner of an existing agent stay; a new one is owned by who
// confirmed it.
func (p *Publisher) Publish(ctx context.Context, tx pgx.Tx, files []run.PublishFile, objectID uuid.UUID, by string) (json.RawMessage, error) {
	l, err := p.load(ctx, files, FetchKeep)
	if err != nil {
		return nil, err
	}
	m := l.Package.Agent.Metadata
	var objectAgent string
	if err := tx.QueryRow(ctx, `SELECT agent FROM objects WHERE id = $1`, objectID).Scan(&objectAgent); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 FOR UPDATE`, m.Name); err != nil {
		return nil, err
	}
	s, err := p.check(ctx, tx, l, objectAgent, objectID)
	if err != nil {
		return nil, err
	}
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT rev FROM objects WHERE id = $1`, objectID).Scan(&rev); err != nil {
		return nil, err
	}
	sha := fmt.Sprintf("object:%s@%d", objectID, rev)
	id, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: m.Name, Team: m.Team, Owner: by}, m.Version, sha, l.Source, l.Stored,
		registry.Origin{Object: &objectID, PublishedBy: by, KeepOwner: true})
	if err != nil {
		return nil, registryErr(err)
	}
	details, _ := json.Marshal(map[string]any{"version": m.Version, "object": objectID, "new": s.New, "overwrites": s.Overwrites})
	if _, err := tx.Exec(ctx, `INSERT INTO audit (actor, action, target, details) VALUES ($1, 'package.publish', $2, $3)`,
		by, m.Name, details); err != nil {
		return nil, err
	}
	url := ""
	if p.URL != "" {
		url = strings.TrimSuffix(p.URL, "/") + "/v1/agents/" + m.Name
	}
	return json.Marshal(map[string]any{"agent": m.Name, "version": m.Version, "version_id": id, "created": s.New,
		"artifacts": []run.Artifact{{Kind: "package", Title: m.Name + " " + m.Version, System: "charter", Ref: m.Name + "@" + m.Version, URL: url}}})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
