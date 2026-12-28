// Package publish loads, checks and stores agent packages for every way a package reaches the
// registry: POST /v1/packages, agentd apply and the built-in action @publish of an object's transition.
package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/entitlement"
	"io/fs"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/registry"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/skills"
	"github.com/charterhq/charter/internal/tenant"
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
	// Files are the files of the package as its publisher sent them, kept with the version (spec 012).
	Files []pkg.SourceFile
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
	files, err := pkg.SourceFiles(fsys)
	if err != nil {
		return Loaded{}, nil, err
	}
	l := Loaded{Package: p, Source: src, Files: files}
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
	out := fstest.MapFS{}
	own, total := 0, 0
	for _, f := range files {
		name := path.Clean(strings.TrimPrefix(f.Path, "./"))
		if !fs.ValidPath(name) || name == "." {
			return nil, &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("bad path %q", f.Path)}
		}
		if _, dup := out[name]; dup {
			return nil, &run.PublishError{Code: "invalid", Msg: fmt.Sprintf("%s is there twice", name)}
		}
		if f.Deleted {
			continue
		}
		if !f.Base { // what is the base's was published once already
			own, total = own+1, total+len(f.Content)
		}
		out[name] = &fstest.MapFile{Data: []byte(f.Content), Mode: 0o644}
	}
	if own > MaxFiles {
		return nil, &run.PublishError{Code: "too_large", Msg: fmt.Sprintf("%d files, at most %d", own, MaxFiles)}
	}
	if total > MaxBytes {
		return nil, &run.PublishError{Code: "too_large", Msg: fmt.Sprintf("%d bytes, at most %d", total, MaxBytes)}
	}
	return out, nil
}

// ProblemsOf says what keeps files from loading as a package of this core; none – they load.
func ProblemsOf(files []run.PublishFile) []string {
	fsys, err := Files(files)
	if err != nil {
		return []string{err.Error()}
	}
	_, problems, err := FromFS(context.Background(), fsys, nil, nil, FetchNone)
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for _, p := range problems {
		out = append(out, p.String())
	}
	return out
}

// Publisher publishes packages made of an object's files (run.Packages).
type Publisher struct {
	Pool *pgxpool.Pool
	// Points ask the entitlements of a publication (spec 021); nil allows everything.
	Points *entitlement.Points
	// Formats are the webhook formats of the installation besides raw.
	Formats map[string]bool
	// ToolKeys says whether the registry of integrations knows a name already (access, agents of a
	// server, an own key by template): a new agent may not take it, it would get what is meant for
	// another. nil knows no names.
	ToolKeys registry.ToolKeys
	// Warnings are what the installation says of the tools of a package (refs without a server,
	// functions without access); nil says nothing.
	Warnings func(agent access.AgentKey, stored []byte) []string
	// ReadsLinks says whether the installation lets an agent of the name read links with the keys of people (@links);
	// nil lets none.
	ReadsLinks func(agent string) bool
	// Registry is the registry of integrations: the pools and the endpoints of package scripts; nil knows none.
	Registry func() *integration.Snapshot
	// Runners are the runtimes of connected runners by pool; nil – not known.
	Runners func(ctx context.Context) map[string][]string
	// URL is the public address of the core, for the link of the artifact; empty leaves the link out.
	URL string
	// Skills fetches skills of skill sources; nil refuses packages that name them.
	Skills Skills
	// MaxChanges is how many changes a run makes at most; 0 – not checked.
	MaxChanges int
	// Scripts are the rules of package scripts; nil refuses packages that have them.
	Scripts *ScriptRules
}

var _ run.Packages = (*Publisher)(nil)

// ownedSkills fetches skills for an agent of an owner: a skill source of "*" is for agents of the
// service account only (skills.Resolver).
type ownedSkills interface {
	For(owner uuid.UUID) *skills.Resolver
}

func (p *Publisher) load(ctx context.Context, files []run.PublishFile, fetch Fetch, owner uuid.UUID, pub run.Publication) (Loaded, error) {
	fsys, err := Files(files)
	if err != nil {
		return Loaded{}, err
	}
	sk := p.Skills
	if o, ok := sk.(ownedSkills); ok && fetch != FetchNone {
		sk = o.For(owner)
	}
	l, problems, err := FromFS(ctx, fsys, p.Formats, sk, fetch)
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
	if l.Stored, err = p.markFromObject(ctx, l.Stored, pub); err != nil {
		return Loaded{}, err
	}
	return l, nil
}

// markFromObject marks the functions of a version published from an object: a model wrote it, so the
// package's own files are generated code (driver.ScriptFunction.Generated), whatever runs them later. A
// function the draft of a published agent left whole as its base has it – the files, how it is started,
// what it reads, its limits – keeps the mark it has there: nobody wrote it anew.
func (p *Publisher) markFromObject(ctx context.Context, stored json.RawMessage, pub run.Publication) (json.RawMessage, error) {
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		return nil, err
	}
	kept, err := p.keptFunctions(ctx, st, pub)
	if err != nil {
		return nil, err
	}
	marked := false
	for _, sc := range st.Scenarios {
		for i := range sc.Functions {
			sc.Functions[i].FromObject, marked = !kept[sc.Name+"/"+sc.Functions[i].Name], true
		}
	}
	if !marked {
		return stored, nil
	}
	return json.Marshal(st)
}

// keptFunctions are the functions of a package, by scenario and name, that people wrote and the draft did
// not touch: their description made of the files of the base by this core is the same, and the base does
// not say a model wrote them.
func (p *Publisher) keptFunctions(ctx context.Context, st pkg.Stored, pub run.Publication) (map[string]bool, error) {
	out := map[string]bool{}
	if pub.Base == uuid.Nil || p.Pool == nil {
		return out, nil
	}
	var raw json.RawMessage
	if err := p.Pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE id = $1`, pub.Base).Scan(&raw); err != nil {
		return nil, err
	}
	var published pkg.Stored
	if err := json.Unmarshal(raw, &published); err != nil {
		return nil, err
	}
	fsys, err := Files(pub.BaseFiles)
	if err != nil {
		return out, nil // a base that does not load says nothing of its functions: all are taken for a model's
	}
	l, problems, err := FromFS(ctx, fsys, nil, nil, FetchNone)
	if err != nil || problems != nil {
		return out, nil
	}
	var base pkg.Stored
	if err := json.Unmarshal(l.Stored, &base); err != nil {
		return nil, err
	}
	for name, sc := range st.Scenarios {
		for _, f := range sc.Functions {
			was, ok := functionOf(base, name, f.Name)
			mark, stored := functionOf(published, name, f.Name)
			f.FromObject = false
			out[name+"/"+f.Name] = ok && stored && !mark.FromObject && reflect.DeepEqual(jsonOf(was), jsonOf(f))
		}
	}
	return out, nil
}

func functionOf(st pkg.Stored, scenario, name string) (driver.ScriptFunction, bool) {
	for _, f := range st.Scenarios[scenario].Functions {
		if f.Name == name {
			return f, true
		}
	}
	return driver.ScriptFunction{}, false
}

// jsonOf is a value as it is stored: what a compiled function is and what a read one is compare the same.
func jsonOf(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// NameError turns a refusal of registry.CheckName into a refusal of a publication; other errors
// stay as they are.
func NameError(err error) error {
	switch {
	case errors.Is(err, registry.ErrNameTaken):
		return &run.PublishError{Code: "name_taken", Msg: err.Error()}
	case errors.Is(err, registry.ErrToolKey):
		return &run.PublishError{Code: "tool_key", Msg: err.Error()}
	}
	return err
}

// check runs every refusal of the publication, in q, and makes the summary. The name goes first:
// someone else's agent is refused before anything else of it is read.
func (p *Publisher) check(ctx context.Context, q pgx.Tx, l Loaded, pub run.Publication) (run.PublishSummary, error) {
	m := l.Package.Agent.Metadata
	if m.Name == pub.ObjectAgent {
		return run.PublishSummary{}, &run.PublishError{Code: "self_target", Msg: "the package is named " + m.Name + ", the agent that writes it"}
	}
	// an owner not known yet (a draft without an account before it is confirmed): the confirmation
	// checks whose the name is, here only a new name is checked against the registry of integrations
	platform := pub.Platform || pub.Owner == uuid.Nil
	name, err := registry.CheckName(ctx, q, m.Name, pub.Owner, platform, p.ToolKeys)
	if err != nil {
		return run.PublishSummary{}, NameError(err)
	}
	if err := p.entitled(ctx, q, pub, m.Name, !name.Exists); err != nil {
		return run.PublishSummary{}, err
	}
	if err := registry.CheckApply(ctx, q, m.Name, m.Version, l.Source, l.Stored); err != nil {
		return run.PublishSummary{}, registryErr(err)
	}
	if err := baseHolds(ctx, q, m.Name, name.Exists, pub); err != nil {
		return run.PublishSummary{}, err
	}
	for _, name := range sortedKeys(l.Package.Scenarios) {
		if slices.Contains(l.Package.Scenarios[name].Spec.Tools, run.BuiltinLinks) && (p.ReadsLinks == nil || !p.ReadsLinks(m.Name)) {
			return run.PublishSummary{}, &run.PublishError{Code: "invalid", Msg: name + " declares " + run.BuiltinLinks +
				": it reads with the keys of people, and the installation lets " + m.Name + " do it in links_for of its integrations file"}
		}
	}
	inst := p.installation(ctx)
	if err := CheckActions(ctx, q.Conn(), l.Stored, access.AgentOf(ctx, m.Name), inst.Registry, p.MaxChanges); err != nil {
		return run.PublishSummary{}, err
	}
	if err := CheckFunctions(l.Stored, p.Scripts, inst.Registry.GeneratedPool() != nil); err != nil {
		return run.PublishSummary{}, err
	}
	integrationWarnings, err := CheckIntegrations(l.Stored, access.AgentOf(ctx, m.Name), pub.Owner, inst.Registry, !pub.Settings)
	if err != nil {
		return run.PublishSummary{}, err
	}
	s := run.PublishSummary{Agent: m.Name, Version: m.Version, New: !name.Exists, ModelClass: l.Package.Agent.Spec.Model.Class,
		Launches: []string{}, Tools: []run.PublishTool{}, Identities: []string{}, Warnings: []string{}, Stored: l.Stored,
		Skills: []run.SkillInfo{}, Functions: FunctionSummaries(l.Stored, access.AgentOf(ctx, m.Name), inst)}
	s.Skills = append(s.Skills, l.Skills...)
	s.Warnings = append(s.Warnings, l.Warnings...)
	for _, w := range l.Package.Warnings {
		// the rest are fields this core does not enforce: a word for whoever writes the files
		if strings.HasPrefix(w.File, pkg.SystemsDir+"/") {
			s.Warnings = append(s.Warnings, w.String())
		}
	}
	if p.Warnings != nil {
		s.Warnings = append(s.Warnings, p.Warnings(access.AgentOf(ctx, m.Name), l.Stored)...)
	}
	s.Warnings = append(s.Warnings, FunctionWarnings(l.Stored, access.AgentOf(ctx, m.Name), inst)...)
	s.Warnings = append(s.Warnings, integrationWarnings...)
	// a publication from an object grants nothing: each connection runs as its grant says, or in
	// shadow on the journal only until the platform grants it
	if s.Connections, err = run.PublishedStates(ctx, q, m.Name, l.Stored); err != nil {
		return run.PublishSummary{}, err
	}
	if s.Access, err = run.PublishAccess(ctx, q, m.Name, name.Exists, l.Stored); err != nil {
		return run.PublishSummary{}, err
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
			// the other agent is not named: it may be someone else's
			return run.PublishSummary{}, &run.PublishError{Code: "identity_taken", Msg: id.System + ":" + id.Account + " is the account of another agent"}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return run.PublishSummary{}, err
		}
		s.Identities = append(s.Identities, id.System+":"+id.Account)
	}
	return s, nil
}

// baseHolds says whether a publication from an object still stands on the current version of the agent:
// a draft on its base, an object without a draft on the version it published itself. Otherwise someone
// published meanwhile, and the files of the object would take their changes away without a word. In
// Publish the row of the agent is locked, so the answer holds to the end of the transaction.
func baseHolds(ctx context.Context, q pgx.Tx, name string, exists bool, pub run.Publication) error {
	if pub.Base != uuid.Nil && name != pub.BaseAgent {
		return &run.PublishError{Code: "other_agent", Msg: "the draft is of " + pub.BaseAgent + ", the package is named " + name}
	}
	if !exists {
		return nil
	}
	var id uuid.UUID
	var version string
	var source *uuid.UUID
	err := q.QueryRow(ctx, `SELECT id, version, source_object FROM agent_versions
		WHERE agent = $1 AND org_id = charter_org() AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`, name).Scan(&id, &version, &source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if pub.Base == id || pub.Base == uuid.Nil && source != nil && *source == pub.ObjectID {
		return nil
	}
	if pub.Base == uuid.Nil {
		return &run.PublishError{Code: "base_changed", Msg: "the current version of " + name + ", " + version + ", was not published from here: open a draft of the agent and make the change there"}
	}
	if pub.Settings {
		return &run.PublishError{Code: "base_changed", Msg: name + " " + version + " was published meanwhile: look at the change over it again"}
	}
	return &run.PublishError{Code: "base_changed", Msg: name + " " + version + " was published after this draft was opened: move the changes to it"}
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

// Check says whether the files load as a package and, for an owner, whether the name is free or the
// owner's (the registry of integrations included); uuid.Nil reads no registry.
func (p *Publisher) Check(ctx context.Context, files []run.PublishFile, owner uuid.UUID) error {
	l, err := p.load(ctx, files, FetchNone, uuid.Nil, run.Publication{})
	if err != nil || owner == uuid.Nil {
		return err
	}
	_, err = registry.CheckName(ctx, p.Pool, l.Package.Agent.Metadata.Name, owner, false, p.ToolKeys)
	return NameError(err)
}

// Compiled compiles the files for a trial (run.Packages): what a publication would store, without what only
// a publication asks – a new number, the current base, the accesses entered.
func (p *Publisher) Compiled(ctx context.Context, files []run.PublishFile, pub run.Publication, skills bool) (json.RawMessage, error) {
	head, err := p.load(ctx, files, FetchNone, uuid.Nil, pub)
	if err != nil {
		return nil, err
	}
	if _, err := registry.CheckName(ctx, p.Pool, head.Package.Agent.Metadata.Name, pub.Owner, false, p.ToolKeys); err != nil {
		return nil, NameError(err)
	}
	if !skills {
		return head.Stored, nil
	}
	l, err := p.load(ctx, files, FetchDry, pub.Owner, pub)
	if err != nil {
		return nil, err
	}
	return l.Stored, CheckFunctions(l.Stored, p.Scripts, p.installation(ctx).Registry.GeneratedPool() != nil)
}

// Accesses are the states of the accesses of owner to the integrations of a package (run.Packages).
func (p *Publisher) Accesses(ctx context.Context, agent string, owner uuid.UUID, stored json.RawMessage) (map[string]string, error) {
	var st pkg.Stored
	if err := json.Unmarshal(stored, &st); err != nil {
		return nil, err
	}
	snap, out := p.installation(ctx).Registry, map[string]string{}
	for _, in := range st.Agent.Spec.Integrations {
		a := snap.IntegrationAccessOf(access.AgentOf(ctx, agent), in.Name)
		auth, _ := json.Marshal(in.Auth)
		switch {
		case a == nil || owner == uuid.Nil || a.Owner != owner.String() || !integration.SameAuth(a.Auth, auth):
			out[in.Name] = "no_access"
		case a.State != "ok":
			out[in.Name] = "refused"
		case a.OpsDigest != pkg.OpsDigest(in):
			out[in.Name] = "needs_consent"
		default:
			out[in.Name] = "ok"
		}
	}
	return out, nil
}

// Prepare checks the files against the registry without writing and says what publishing them does.
func (p *Publisher) Prepare(ctx context.Context, files []run.PublishFile, pub run.Publication) (run.PublishSummary, error) {
	l, err := p.load(ctx, files, FetchDry, pub.Owner, pub)
	if err != nil {
		return run.PublishSummary{}, err
	}
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return run.PublishSummary{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return p.check(ctx, tx, l, pub)
}

// Ready fetches what the version takes from elsewhere, its skills, and gives the publication itself: that one only
// writes, in the transaction it gets, and may be done again when the transaction did not go through. Prepare comes
// first: it has refused a name of someone else.
func (p *Publisher) Ready(ctx context.Context, files []run.PublishFile, pub run.Publication) (func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error), error) {
	l, err := p.load(ctx, files, FetchKeep, pub.Owner, pub)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) { return p.publish(ctx, tx, l, pub) }, nil
}

// publish stores the version in tx, under a lock of the agent's row: two publications of one name do
// not pass each other. The team and the owner of an existing agent stay; a new one is owned by
// pub.Owner (the service account without one).
func (p *Publisher) publish(ctx context.Context, tx pgx.Tx, l Loaded, pub run.Publication) (json.RawMessage, error) {
	m := l.Package.Agent.Metadata
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 FOR UPDATE`, m.Name); err != nil {
		return nil, err
	}
	if _, err := registry.CheckName(ctx, tx, m.Name, pub.Owner, pub.Platform, nil); err != nil {
		return nil, NameError(err)
	}
	objectID, by := pub.ObjectID, pub.By
	s, err := p.check(ctx, tx, l, pub)
	if err != nil {
		return nil, err
	}
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT rev FROM objects WHERE id = $1`, objectID).Scan(&rev); err != nil {
		return nil, err
	}
	sha := fmt.Sprintf("object:%s@%d", objectID, rev)
	id, err := registry.ApplySourceTx(ctx, tx, registry.Agent{Name: m.Name, Team: m.Team, OwnerID: pub.Owner}, m.Version, sha, l.Source, l.Stored,
		registry.Origin{Object: &objectID, PublishedBy: by, Files: l.Files, Points: p.Points})
	if err != nil {
		return nil, registryErr(err)
	}
	// two new agents of one name: the row is locked only once it exists, so whose it is now is checked
	// after the write as well
	if _, err := registry.CheckName(ctx, tx, m.Name, pub.Owner, pub.Platform, nil); err != nil {
		return nil, NameError(err)
	}
	if err := audit.Write(ctx, tx, audit.Actor{Name: by, Kind: audit.KindAgent, Agent: pub.ObjectAgent, Run: pub.Run,
		OnBehalf: pub.ByAccount, Source: pub.Source}.Entry(audit.PackagePublish, m.Name,
		map[string]any{"version": m.Version, "object": objectID, "new": s.New, "owner": pub.Owner, "platform": pub.Platform, "base": baseOf(pub)})); err != nil {
		return nil, err
	}
	url := ""
	if p.URL != "" {
		url = strings.TrimSuffix(p.URL, "/") + "/v1/agents/" + m.Name
	}
	return json.Marshal(map[string]any{"agent": m.Name, "version": m.Version, "version_id": id, "created": s.New,
		"artifacts": []run.Artifact{{Kind: "package", Title: m.Name + " " + m.Version, System: "charter", Ref: m.Name + "@" + m.Version, URL: url}}})
}

// baseOf names the version a draft changed, for the audit; nil for a package written whole.
func baseOf(pub run.Publication) any {
	if pub.Base == uuid.Nil {
		return nil
	}
	return pub.Base
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (p *Publisher) installation(ctx context.Context) Installation {
	var in Installation
	if p.Registry != nil {
		in.Registry = p.Registry()
	}
	if p.Runners != nil {
		in.Runners = p.Runners(ctx)
	}
	return in
}

// entitled refuses early what the transaction of the publication would refuse (agents.create for a
// new agent, agents.publish), so a draft says it before a person confirms it.
func (p *Publisher) entitled(ctx context.Context, q pgx.Tx, pub run.Publication, name string, isNew bool) error {
	if !p.Points.Checks() {
		return nil
	}
	// the agent goes to the organization of the work (spec 022): the run of the builder or the request
	org := tenant.Org(ctx)
	if org == uuid.Nil {
		org = access.DefaultOrg
	}
	s := entitlement.Subject{Org: org, Account: pub.Owner, Admin: pub.Platform, Agent: name}
	names := []entitlement.Name{entitlement.AgentsPublish}
	if isNew {
		names = append(names, entitlement.AgentsCreate)
	}
	for _, n := range names {
		if err := p.Points.Allowed(ctx, n, s); err != nil {
			var d *entitlement.Denied
			if errors.As(err, &d) {
				return &run.PublishError{Code: "entitlement_denied", Msg: d.Error()}
			}
			return err
		}
	}
	return nil
}
