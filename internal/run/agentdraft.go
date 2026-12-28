package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/object"
)

// The draft of a published agent (spec 025, S2). An object of an agent that writes packages becomes the
// draft of another agent: a row of agent_drafts names the agent, the object and the base – the version the
// changes are made on. The object keeps only the files that changed, in the collections its schema marks
// with x-charter-files; the core puts them over the files of the base wherever a package is needed: at a
// check, a trial, a summary, a publication. What nobody changed is never copied and never goes through a
// model. Locks are taken in one order: agents, agent_drafts, objects.

// agentLink is a row of agent_drafts.
type agentLink struct {
	Agent       string
	Object      uuid.UUID
	Base        uuid.UUID
	BaseVersion string
	// Conflicts are the paths a move to a newer version left to decide, with the digest the change had.
	Conflicts map[string]string
}

const linkColumns = `d.agent, d.object_id, d.base_version_id, v.version, d.conflicts
	FROM agent_drafts d JOIN agent_versions v ON v.id = d.base_version_id AND v.org_id = d.org_id`

func scanLink(row pgx.Row) (*agentLink, error) {
	var l agentLink
	err := row.Scan(&l.Agent, &l.Object, &l.Base, &l.BaseVersion, &l.Conflicts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &l, err
}

// linkOf is the agent the object is the draft of; nil – of none.
func linkOf(ctx context.Context, q Querier, objectID uuid.UUID) (*agentLink, error) {
	return scanLink(q.QueryRow(ctx, `SELECT `+linkColumns+` WHERE d.object_id = $1`, objectID))
}

// currentVersion is the latest version of an agent of the organization of the work.
type currentVersion struct {
	ID       uuid.UUID
	Version  string
	GitSHA   string
	HasFiles bool
	Source   *uuid.UUID
}

func currentOf(ctx context.Context, q Querier, agent string) (currentVersion, error) {
	var c currentVersion
	err := q.QueryRow(ctx, `SELECT id, version, git_sha, has_files, source_object FROM agent_versions
		WHERE agent = $1 AND org_id = charter_org() AND applied_at IS NOT NULL ORDER BY applied_at DESC LIMIT 1`, agent).
		Scan(&c.ID, &c.Version, &c.GitSHA, &c.HasFiles, &c.Source)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("%s: %w", agent, ErrNoVersion)
	}
	return c, err
}

// versionFiles are the files of a published version in the form this core reads: the version may be older than the form
// (draft.Upgrade), and whoever changes the agent goes on from what can be published today.
func versionFiles(ctx context.Context, q Querier, version uuid.UUID) ([]PublishFile, error) {
	files, err := storedFiles(ctx, q, version)
	return draft.Upgrade(files), err
}

// storedFiles are the files of a version as they were published.
func storedFiles(ctx context.Context, q Querier, version uuid.UUID) ([]PublishFile, error) {
	rows, err := q.Query(ctx, `SELECT path, content FROM agent_version_files WHERE version_id = $1 ORDER BY path`, version)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PublishFile, error) {
		f := PublishFile{Base: true}
		var b []byte
		err := r.Scan(&f.Path, &b)
		f.Content = string(b)
		return f, err
	})
}

// draftWork is what the files of an object stand on: nothing for an object that keeps a whole package.
type draftWork struct {
	link *agentLink
	base []PublishFile
	// taken are the numbers of the versions of the agent.
	taken []string
}

func (e *Engine) workOf(ctx context.Context, q Querier, objectID uuid.UUID) (draftWork, error) {
	link, err := linkOf(ctx, q, objectID)
	if err != nil || link == nil {
		return draftWork{}, err
	}
	return workOn(ctx, q, link)
}

func workOn(ctx context.Context, q Querier, link *agentLink) (draftWork, error) {
	w := draftWork{link: link}
	var err error
	if w.base, err = versionFiles(ctx, q, link.Base); err != nil {
		return w, err
	}
	w.taken, err = takenVersions(ctx, q, link.Agent)
	return w, err
}

// whole is the package the changes make: over the files of the base, under the number the version gets.
func (w draftWork) whole(changes []PublishFile) ([]PublishFile, error) {
	if w.link == nil {
		return slices.DeleteFunc(slices.Clone(changes), func(f PublishFile) bool { return f.Deleted }), nil
	}
	files, err := draft.Merge(w.base, changes)
	if err != nil {
		return nil, &PublishError{Code: "invalid", Msg: err.Error()}
	}
	diff, err := draft.Diff(w.base, changes)
	if err != nil || len(diff) == 0 {
		return files, err
	}
	i := slices.IndexFunc(files, func(f PublishFile) bool { return f.Path == draft.AgentFile })
	if i < 0 {
		return files, nil // the load of the package says it
	}
	own, err := draft.Version(files[i].Content)
	if err != nil {
		return files, nil // so it does of a file it cannot read
	}
	next, err := draft.NextVersion(own, w.taken)
	if err != nil {
		return nil, &PublishError{Code: "invalid", Msg: err.Error()}
	}
	text, err := draft.SetVersion(files[i].Content, next)
	if err != nil {
		return nil, &PublishError{Code: "invalid", Msg: err.Error()}
	}
	files[i] = PublishFile{Path: draft.AgentFile, Content: text, Base: files[i].Base && text == files[i].Content}
	return files, nil
}

// text is a file of the base an edit may be made in.
func (w draftWork) text(path string) (string, bool) {
	for _, f := range w.base {
		if f.Path == path && utf8.ValidString(f.Content) {
			return f.Content, true
		}
	}
	return "", false
}

// open are the conflicts nobody decided: the change is still the one the newer version met.
func (w draftWork) open(changes []PublishFile) []string {
	out := []string{}
	if w.link == nil {
		return out
	}
	for _, f := range changes {
		name, err := draft.Clean(f.Path)
		if err == nil && w.link.Conflicts[name] == changeDigest(f) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func changeDigest(f PublishFile) string {
	if f.Deleted {
		return "deleted"
	}
	sum := sha256.Sum256([]byte(f.Content))
	return hex.EncodeToString(sum[:])
}

// withBase writes the base of the draft into the parameters of @publish: people confirm them, and the
// fingerprint of what they confirm holds the version the files stand on and the places of the answers.
func (e *Engine) withBase(ctx context.Context, objectID uuid.UUID, params json.RawMessage, places map[string]string) (json.RawMessage, error) {
	link, err := linkOf(ctx, e.pool, objectID)
	if err != nil {
		return params, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(params, &m); err != nil {
		return nil, &PublishError{Code: "invalid", Msg: "the parameters of @publish are not an object"}
	}
	delete(m, "places") // of the command alone, a package names none
	if link != nil {
		m["base"], _ = json.Marshal(link.Base)
	}
	if len(places) > 0 {
		m["places"], _ = json.Marshal(places)
	}
	return json.Marshal(m)
}

// confirmed turns the parameters of @publish into the whole package and says for whom and on what it is
// published. named – the parameters are past withBase: a draft moved to another version since then is
// refused, people confirmed something else.
func (e *Engine) confirmed(ctx context.Context, params json.RawMessage, pub Publication, named bool) ([]PublishFile, Publication, error) {
	var p PublishParams
	files, err := publishFiles(params)
	if err != nil {
		return nil, pub, err
	}
	_ = json.Unmarshal(params, &p)
	w, err := e.workOf(ctx, e.pool, pub.ObjectID)
	if err != nil {
		return nil, pub, err
	}
	base := ""
	if w.link != nil {
		base = w.link.Base.String()
	}
	if named && p.Base != base {
		return nil, pub, &PublishError{Code: "base_changed", Msg: "the draft was moved to another version after the publication was asked for: ask again"}
	}
	if w.link != nil {
		if open := w.open(files); len(open) > 0 {
			return nil, pub, &PublishError{Code: "conflict", Msg: "both the draft and version " + w.link.BaseVersion + " changed these files, decide each first", Problems: open}
		}
		diff, err := draft.Diff(w.base, files)
		if err != nil {
			return nil, pub, &PublishError{Code: "invalid", Msg: err.Error()}
		}
		if len(diff) == 0 {
			return nil, pub, &PublishError{Code: "no_changes", Msg: "the draft changes nothing in version " + w.link.BaseVersion}
		}
		pub.Base, pub.BaseAgent, pub.BaseFiles = w.link.Base, w.link.Agent, w.base
	}
	whole, err := w.whole(files)
	if err != nil || len(p.Places) == 0 {
		return whole, pub, err
	}
	if w.link != nil {
		return nil, pub, &PublishError{Code: "invalid", Msg: "a published agent changes where its answers go in its settings"}
	}
	pub.Drafted = whole
	whole, err = withPlaces(whole, p.Places)
	return whole, pub, err
}

// withPlaces writes the channels of the answers in shadow into the connections of a package.
func withPlaces(files []PublishFile, places map[string]string) ([]PublishFile, error) {
	out := slices.Clone(files)
	for _, conn := range sortedNames(places) {
		i := slices.IndexFunc(out, func(f PublishFile) bool {
			var c struct {
				Kind     string `yaml:"kind"`
				Metadata struct {
					Name string `yaml:"name"`
				} `yaml:"metadata"`
			}
			return strings.HasPrefix(f.Path, "connections/") && yaml.Unmarshal([]byte(f.Content), &c) == nil && c.Metadata.Name == conn
		})
		if i < 0 {
			return nil, &PublishError{Code: "invalid", Msg: fmt.Sprintf("the package has no connection %q", conn)}
		}
		text, _, err := draft.SetField(out[i].Content, []string{"spec", "channels", "shadow"}, places[conn])
		if err != nil {
			return nil, &PublishError{Code: "invalid", Msg: out[i].Path + ": " + err.Error()}
		}
		out[i].Content, out[i].Base = text, false
	}
	return out, nil
}

// linkPublished makes the object the draft of the agent it published, on the version just written: the
// talk goes on and the next changes go over it. What went into the version leaves the state; a change made
// between the confirmation and the publication stays a change. An object whose schema marks no files keeps
// the whole package and is a draft of nothing.
func (e *Engine) linkPublished(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, result json.RawMessage, files []PublishFile, by string) error {
	var res struct {
		Agent   string    `json:"agent"`
		Version uuid.UUID `json:"version_id"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		return err
	}
	o, err := e.loadObject(ctx, tx, objectID.String(), false)
	if err != nil || !hasFiles(o.Fields) {
		return err
	}
	// a draft of the agent opened elsewhere stays the draft: it learns that its base is not current
	tag, err := tx.Exec(ctx, `INSERT INTO agent_drafts (agent, object_id, base_version_id, opened_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (agent, org_id) DO UPDATE SET base_version_id = excluded.base_version_id, conflicts = '{}'
		WHERE agent_drafts.object_id = excluded.object_id`, res.Agent, objectID, res.Version, by)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if o, err = e.loadObject(ctx, tx, objectID.String(), true); err != nil {
		return err
	}
	return e.keepChanges(ctx, tx, o, files, nil, by)
}

// keepChanges leaves in the state of a draft only what differs from files, the files of its base. moved are the
// changes as they are over that base, for a text both sides changed.
func (e *Engine) keepChanges(ctx context.Context, tx pgx.Tx, o objectRow, base, moved []PublishFile, by string) error {
	have, now := map[string]string{}, map[string]string{}
	for _, f := range moved {
		if !f.Deleted {
			now[f.Path] = f.Content
		}
	}
	for _, f := range base {
		have[f.Path] = f.Content
	}
	state, changed := maps.Clone(o.State), []string{}
	for _, field := range o.Fields {
		if !field.Files {
			continue
		}
		left := []any{}
		for _, it := range items(state[field.Name]) {
			f := fileOf(it)
			name, err := draft.Clean(f.Path)
			was, there := have[name]
			if text, ok := now[name]; ok && err == nil && !f.Deleted && text != f.Content {
				it = maps.Clone(it)
				it["content"], f.Content = text, text
				changed = append(changed, field.Name+"/"+fmt.Sprint(it["id"]))
			}
			if err == nil && (f.Deleted && !there || !f.Deleted && there && draft.Same(name, was, f.Content)) {
				changed = append(changed, field.Name+"/"+fmt.Sprint(it["id"]))
				continue
			}
			left = append(left, it)
		}
		if len(left) == 0 {
			delete(state, field.Name)
		} else {
			state[field.Name] = left
		}
	}
	return e.writeState(ctx, tx, o, state, changed, FieldSource{Source: "person", By: by}, nil)
}

func hasFiles(fields []object.Field) bool {
	return slices.ContainsFunc(fields, func(f object.Field) bool { return f.Files })
}

// items are the items of a collection of a state.
func items(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, it := range list {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func fileOf(item map[string]any) PublishFile {
	var f PublishFile
	f.Path, _ = item["path"].(string)
	f.Content, _ = item["content"].(string)
	f.Deleted, _ = item["deleted"].(bool)
	return f
}

// changesOf are the changed files of the state, of every collection of files.
func changesOf(o objectRow) []PublishFile {
	out := []PublishFile{}
	for _, f := range o.Fields {
		if f.Files {
			for _, it := range items(o.State[f.Name]) {
				out = append(out, fileOf(it))
			}
		}
	}
	return out
}

// touchesFiles says whether operations change files of a draft.
func touchesFiles(fields []object.Field, ops []object.Op) bool {
	return slices.ContainsFunc(ops, func(op object.Op) bool {
		return slices.ContainsFunc(fields, func(f object.Field) bool { return f.Files && f.Name == op.Field })
	})
}

// changedMeanwhile refuses to write a file whole over a change the model has not read: another thread, a
// person or another run made it after the input of this run. An edit is made in the text as it is, so it
// needs no such check.
func changedMeanwhile(ctx context.Context, q Querier, o objectRow, ops []object.Op, base int64, runID uuid.UUID) (string, error) {
	var paths []string
	for _, op := range ops {
		if op.Op != "edit" && touchesFiles(o.Fields, []object.Op{op}) {
			paths = append(paths, op.Path())
		}
	}
	if len(paths) == 0 {
		return "", nil
	}
	rows, err := q.Query(ctx, `SELECT path FROM object_fields WHERE object_id = $1 AND path = ANY($2) AND rev > $3
		AND run_id IS DISTINCT FROM $4 ORDER BY path`, o.ID, paths, base, runID)
	if err != nil {
		return "", err
	}
	changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(changed) == 0 {
		return "", err
	}
	return "state_ops: changed by someone else after you read them: " + strings.Join(changed, ", ") + "; change them with edit", nil
}

// reopen moves an object back by a transition of its package that a message makes (on: message): the talk
// goes on after a stage that closes the state.
func (e *Engine) reopen(ctx context.Context, o objectRow, author string) error {
	by := func(o objectRow) int {
		return slices.IndexFunc(o.Spec.Transitions, func(t TransitionView) bool { return t.From == o.Stage && t.On == "message" && t.Action == "" })
	}
	if by(o) < 0 {
		return nil
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now, err := e.loadObject(ctx, tx, o.ID.String(), true)
	if err != nil {
		return err
	}
	i := by(now)
	if i < 0 {
		return nil // moved already by another message
	}
	return e.moveObject(ctx, tx, now.ID, now.Spec.Transitions[i], audit.Actor{Name: author, Kind: audit.KindSystem})
}

// commitSHA is what a pipeline publishes a version from Git with.
var commitSHA = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// Editable says why the current version of an agent has no draft here: nil – it may have one. The files
// live in Git and the next push would take the change away (source_git), they are not kept (no_files).
func (c currentVersion) editable(agent string) error {
	switch {
	case commitSHA.MatchString(c.GitSHA):
		return &PublishError{Code: "source_git", Msg: fmt.Sprintf("%s %s is published from Git, commit %s: change it there", agent, c.Version, c.GitSHA)}
	case !c.HasFiles:
		return &PublishError{Code: "no_files", Msg: fmt.Sprintf("the files of %s %s are not kept: publish it once again", agent, c.Version)}
	}
	return nil
}

// OpenAgentDraft opens the draft of a published agent and returns its object: the one it has already
// (created is false), the object the current version was published from, or a new object of the builder.
// The caller may change the agent: the API checks it.
func (e *Engine) OpenAgentDraft(ctx context.Context, agent, builder, connection string, who audit.Actor) (id string, created bool, err error) {
	if agent == builder {
		return "", false, &PublishError{Code: "self_target", Msg: agent + " does not change itself: what it breaks nothing would mend"}
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var owner uuid.UUID
	var ownerName, title string
	err = tx.QueryRow(ctx, `SELECT a.owner_id, c.username, coalesce(nullif(a.alias, ''), a.name) FROM agents a JOIN accounts c ON c.id = a.owner_id
		WHERE a.name = $1 AND a.org_id = charter_org() FOR UPDATE OF a`, agent).Scan(&owner, &ownerName, &title)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("%s: %w", agent, ErrNoVersion)
	}
	if err != nil {
		return "", false, err
	}
	link, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkColumns+` WHERE d.agent = $1 AND d.org_id = charter_org()`, agent))
	if err != nil {
		return "", false, err
	}
	if link != nil {
		if err := e.seenBy(ctx, tx, link.Object, owner, ownerName, who, false); err != nil {
			return "", false, err
		}
		return link.Object.String(), false, tx.Commit(ctx)
	}
	cur, err := currentOf(ctx, tx, agent)
	if err != nil {
		return "", false, err
	}
	if err := cur.editable(agent); err != nil {
		return "", false, err
	}
	cv, err := ConnectionVersion(ctx, tx, builder, connection)
	if err != nil && !errors.Is(err, ErrNoVersion) {
		return "", false, err
	}
	off := &PublishError{Code: "builder_off", Msg: "no agent here changes published agents"}
	if err != nil || cv.Package.Object == nil || e.pkgs == nil {
		return "", false, off
	}
	fields, err := object.Fields(json.RawMessage(cv.Package.Object.Schema))
	if err != nil {
		return "", false, err
	}
	// the owner of the builder sees every object of it: only the installation's may read agents of others
	var ours bool
	if err := tx.QueryRow(ctx, `SELECT c.issuer = 'charter' FROM agents a JOIN accounts c ON c.id = a.owner_id
		WHERE a.name = $1 AND (a.org_id = charter_org() OR a.visible_to = 'installation')
		ORDER BY a.org_id = charter_org() DESC LIMIT 1`, builder).Scan(&ours); err != nil {
		return "", false, err
	}
	if !ours || !hasFiles(fields) {
		return "", false, off
	}
	base, err := versionFiles(ctx, tx, cur.ID)
	if err != nil {
		return "", false, err
	}
	o, adopted, err := e.adopted(ctx, tx, cur, builder, connection)
	if err != nil {
		return "", false, err
	}
	if !adopted {
		if o, err = e.newObject(ctx, tx, cv, builder, connection, title, who); err != nil {
			return "", false, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO agent_drafts (agent, object_id, base_version_id, opened_by) VALUES ($1, $2, $3, $4)`,
		agent, o, cur.ID, who.Name); err != nil {
		return "", false, err
	}
	if err := e.seenBy(ctx, tx, o, owner, ownerName, who, true); err != nil {
		return "", false, err
	}
	row, err := e.loadObject(ctx, tx, o.String(), true)
	if err != nil {
		return "", false, err
	}
	if adopted {
		if err := e.adoptFiles(ctx, tx, row, base, who.Name); err != nil {
			return "", false, err
		}
	}
	if err := writeAudit(ctx, tx, who, audit.DraftOpen, agent, map[string]any{"object": o, "base": cur.Version}); err != nil {
		return "", false, err
	}
	return o.String(), true, tx.Commit(ctx)
}

// adopted is the object the current version was published from, when it may be the draft again: what was
// said about the agent is there. Not one of another builder, nor one that is the draft of another agent.
func (e *Engine) adopted(ctx context.Context, tx pgx.Tx, cur currentVersion, builder, connection string) (uuid.UUID, bool, error) {
	if cur.Source == nil {
		return uuid.Nil, false, nil
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT o.agent = $2 AND o.connection = $3 AND NOT EXISTS (SELECT 1 FROM agent_drafts d WHERE d.object_id = o.id)
		FROM objects o WHERE o.id = $1`, *cur.Source, builder, connection).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	return *cur.Source, ok, err
}

// adoptFiles turns the whole package an object kept into changes over base. Files changed after the
// publication stay as changes; the ones of an object put into the archive go, its owner let them go.
func (e *Engine) adoptFiles(ctx context.Context, tx pgx.Tx, o objectRow, base []PublishFile, by string) error {
	var archived bool
	if err := tx.QueryRow(ctx, `UPDATE objects SET archived_at = NULL WHERE id = $1 RETURNING $2::bool`, o.ID, o.ArchivedAt != nil).Scan(&archived); err != nil {
		return err
	}
	files, err := draftFiles(o)
	if archived || err != nil || len(files) == 0 {
		return e.dropChanges(ctx, tx, o, nil, by)
	}
	// a file the object no longer has was deleted after the publication
	gone, err := draft.Changes(base, files)
	if err != nil {
		return e.dropChanges(ctx, tx, o, nil, by)
	}
	for _, field := range o.Fields {
		if !field.Files {
			continue
		}
		list, _ := o.State[field.Name].([]any)
		for _, f := range gone {
			if f.Deleted {
				list = append(list, map[string]any{"id": f.Path, "path": f.Path, "content": "", "deleted": true})
			}
		}
		if len(list) > 0 {
			o.State[field.Name] = list
		}
		break // the first collection of files takes them
	}
	return e.keepChanges(ctx, tx, o, base, nil, by)
}

// dropChanges takes changes of files out of the state: of the paths named, of all without them.
func (e *Engine) dropChanges(ctx context.Context, tx pgx.Tx, o objectRow, paths []string, by string) error {
	state, changed := maps.Clone(o.State), []string{}
	for _, field := range o.Fields {
		if !field.Files {
			continue
		}
		left := []any{}
		for _, it := range items(state[field.Name]) {
			name, _ := draft.Clean(fileOf(it).Path)
			if paths == nil || slices.Contains(paths, name) {
				changed = append(changed, field.Name+"/"+fmt.Sprint(it["id"]))
				continue
			}
			left = append(left, it)
		}
		if len(left) == 0 {
			delete(state, field.Name)
		} else {
			state[field.Name] = left
		}
	}
	return e.writeState(ctx, tx, o, state, changed, FieldSource{Source: "person", By: by}, nil)
}

// seenBy gives the draft to who may change the agent: its owner and, when someone else opened it, them.
// alone takes every other role away.
func (e *Engine) seenBy(ctx context.Context, tx pgx.Tx, objectID, owner uuid.UUID, ownerName string, who audit.Actor, alone bool) error {
	if alone {
		if _, err := tx.Exec(ctx, `DELETE FROM object_members WHERE object_id = $1`, objectID); err != nil {
			return err
		}
	}
	// what the trials read with the accesses of the former creator is not for the next one
	if _, err := tx.Exec(ctx, `DELETE FROM trials WHERE object_id = $1
		AND EXISTS (SELECT 1 FROM objects WHERE id = $1 AND created_account IS DISTINCT FROM $2)`, objectID, owner); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE objects SET created_account = $2 WHERE id = $1`, objectID, owner); err != nil {
		return err
	}
	add := func(account uuid.UUID, name string) error {
		_, err := tx.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, $2, 'owner', $3, $4)
			ON CONFLICT (object_id, person) DO NOTHING`, objectID, name, who.Name, account)
		return err
	}
	if err := add(owner, ownerName); err != nil {
		return err
	}
	if who.Account != uuid.Nil && who.Account != owner {
		return add(who.Account, who.Name)
	}
	return nil
}

// AgentDraft is the draft of a published agent as people see it.
type AgentDraft struct {
	ObjectID string `json:"object_id"`
	Agent    string `json:"agent"`
	Base     string `json:"base"`
	Current  string `json:"current"`
	// Stale: a version came after the base, the changes are to be moved to it before a publication.
	Stale bool `json:"stale"`
	// Next is the number a publication gets.
	Next      string         `json:"next_version"`
	Files     []draft.Change `json:"files"`
	Conflicts []string       `json:"conflicts"`
	// Problems keep the package from loading.
	Problems []string `json:"problems"`
}

// ErrNoDraft: the object is not the draft of a published agent.
var ErrNoDraft = errors.New("the object is not a draft of a published agent")

// GetAgentDraft says what the draft changes and what it stands on.
func (e *Engine) GetAgentDraft(ctx context.Context, objectID string) (AgentDraft, error) {
	o, w, err := e.draftOf(ctx, objectID)
	if err != nil {
		return AgentDraft{}, err
	}
	cur, err := currentOf(ctx, e.pool, w.link.Agent)
	if err != nil {
		return AgentDraft{}, err
	}
	changes := changesOf(o)
	d := AgentDraft{ObjectID: objectID, Agent: w.link.Agent, Base: w.link.BaseVersion, Current: cur.Version, Stale: cur.ID != w.link.Base,
		Next: w.link.BaseVersion, Files: []draft.Change{}, Conflicts: w.open(changes), Problems: []string{}}
	diff, err := draft.Diff(w.base, changes)
	if err != nil {
		d.Problems = append(d.Problems, err.Error())
		return d, nil
	}
	d.Files = diff
	if len(diff) == 0 {
		return d, nil
	}
	files, err := w.whole(changes)
	if err == nil {
		if i := slices.IndexFunc(files, func(f PublishFile) bool { return f.Path == draft.AgentFile }); i >= 0 {
			if v, err := draft.Version(files[i].Content); err == nil {
				d.Next = v
			}
		}
		if e.pkgs != nil {
			err = e.pkgs.Check(ctx, files, uuid.Nil)
		}
	}
	var pe *PublishError
	switch {
	case errors.As(err, &pe) && len(pe.Problems) > 0:
		d.Problems = append(d.Problems, pe.Problems...)
	case errors.As(err, &pe):
		d.Problems = append(d.Problems, pe.Msg)
	case err != nil:
		return d, err
	}
	return d, nil
}

func (e *Engine) draftOf(ctx context.Context, objectID string) (objectRow, draftWork, error) {
	o, err := e.loadObject(ctx, e.pool, objectID, false)
	if err != nil {
		return o, draftWork{}, err
	}
	w, err := e.workOf(ctx, e.pool, o.ID)
	if err == nil && w.link == nil {
		err = ErrNoDraft
	}
	return o, w, err
}

// DraftFile is a file of a draft on both sides; a side without the file is null.
type DraftFile struct {
	Path   string  `json:"path"`
	Status string  `json:"status,omitempty"`
	Binary bool    `json:"binary,omitempty"`
	Base   *string `json:"base"`
	Draft  *string `json:"draft"`
}

// GetDraftFile is one file of a draft as the base has it and as the draft makes it.
func (e *Engine) GetDraftFile(ctx context.Context, objectID, path string) (DraftFile, error) {
	o, w, err := e.draftOf(ctx, objectID)
	if err != nil {
		return DraftFile{}, err
	}
	name, err := draft.Clean(path)
	if err != nil {
		return DraftFile{}, ErrNoDraftFile
	}
	changes := changesOf(o)
	files, err := draft.Merge(w.base, changes)
	if err != nil {
		return DraftFile{}, &PublishError{Code: "invalid", Msg: err.Error()}
	}
	out := DraftFile{Path: name}
	side := func(files []PublishFile) *string {
		i := slices.IndexFunc(files, func(f PublishFile) bool { return f.Path == name })
		if i < 0 {
			return nil
		}
		if !utf8.ValidString(files[i].Content) {
			out.Binary = true
			return nil
		}
		return &files[i].Content
	}
	out.Base, out.Draft = side(w.base), side(files)
	if out.Binary {
		out.Base, out.Draft = nil, nil
	} else if out.Base == nil && out.Draft == nil {
		return DraftFile{}, ErrNoDraftFile
	}
	diff, _ := draft.Diff(w.base, changes)
	if i := slices.IndexFunc(diff, func(c draft.Change) bool { return c.Path == name }); i >= 0 {
		out.Status = diff[i].Status
	}
	return out, nil
}

// ErrNoDraftFile: neither the base nor the draft has the file.
var ErrNoDraftFile = errors.New("no such file")

// changeDraft runs f over the locked draft: the agent, the link, the object.
func (e *Engine) changeDraft(ctx context.Context, objectID string, f func(tx pgx.Tx, o objectRow, w draftWork) error) (AgentDraft, error) {
	oid, err := uuid.Parse(objectID)
	if err != nil {
		return AgentDraft{}, ErrObjectNotFound
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return AgentDraft{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	link, err := linkOf(ctx, tx, oid)
	if err != nil {
		return AgentDraft{}, err
	}
	if link == nil {
		return AgentDraft{}, ErrNoDraft
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE name = $1 AND org_id = charter_org() FOR UPDATE`, link.Agent); err != nil {
		return AgentDraft{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_drafts WHERE object_id = $1 FOR UPDATE`, oid); err != nil {
		return AgentDraft{}, err
	}
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return AgentDraft{}, err
	}
	// read again: the link may have moved while the agent was locked by a publication
	w, err := e.workOf(ctx, tx, oid)
	if err != nil {
		return AgentDraft{}, err
	}
	if w.link == nil {
		return AgentDraft{}, ErrNoDraft
	}
	if err := f(tx, o, w); err != nil {
		return AgentDraft{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AgentDraft{}, err
	}
	return e.GetAgentDraft(ctx, objectID)
}

// RebaseDraft moves the changes of a draft to the current version. Changes of one text in different places are
// put together; what cannot be waits for a decision by file, the rest goes over as it is.
func (e *Engine) RebaseDraft(ctx context.Context, objectID string, who audit.Actor) (AgentDraft, error) {
	return e.changeDraft(ctx, objectID, func(tx pgx.Tx, o objectRow, w draftWork) error {
		cur, err := currentOf(ctx, tx, w.link.Agent)
		if err != nil {
			return err
		}
		if cur.ID == w.link.Base {
			return nil
		}
		if err := cur.editable(w.link.Agent); err != nil {
			return err
		}
		now, err := versionFiles(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		changes := changesOf(o)
		kept, conflicts, err := draft.Rebase(w.base, now, changes)
		if err != nil {
			return &PublishError{Code: "invalid", Msg: err.Error()}
		}
		open := map[string]string{}
		for _, f := range kept {
			if slices.Contains(conflicts, f.Path) || slices.Contains(w.open(changes), f.Path) {
				open[f.Path] = changeDigest(f)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_drafts SET base_version_id = $2, conflicts = $3 WHERE object_id = $1`, o.ID, cur.ID, open); err != nil {
			return err
		}
		if err := e.keepChanges(ctx, tx, o, now, kept, who.Name); err != nil {
			return err
		}
		if err := e.supersedeTransitions(ctx, tx, o.ID); err != nil {
			return err
		}
		if _, err := appendEvent(ctx, tx, o.ID, "draft", map[string]any{"base": cur.Version, "conflicts": len(open), "by": who.Name}); err != nil {
			return err
		}
		return writeAudit(ctx, tx, who, audit.DraftRebase, w.link.Agent, map[string]any{"object": o.ID, "from": w.link.BaseVersion, "to": cur.Version, "conflicts": len(open)})
	})
}

// ResolveDraft decides a conflict: take the file as the draft has it, or as the base.
func (e *Engine) ResolveDraft(ctx context.Context, objectID, path, take string, who audit.Actor) (AgentDraft, error) {
	return e.changeDraft(ctx, objectID, func(tx pgx.Tx, o objectRow, w draftWork) error {
		if !slices.Contains(w.open(changesOf(o)), path) {
			return ErrNoDraftFile
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_drafts SET conflicts = conflicts - $2::text WHERE object_id = $1`, o.ID, path); err != nil {
			return err
		}
		if take == "base" {
			if o.frozen() {
				return ErrFrozen
			}
			if err := e.dropChanges(ctx, tx, o, []string{path}, who.Name); err != nil {
				return err
			}
		}
		_, err := appendEvent(ctx, tx, o.ID, "draft", map[string]any{"resolved": path, "take": take, "by": who.Name})
		return err
	})
}

// ResetDraft forgets the changes of a file, of every file with an empty path.
func (e *Engine) ResetDraft(ctx context.Context, objectID, path string, who audit.Actor) (AgentDraft, error) {
	return e.changeDraft(ctx, objectID, func(tx pgx.Tx, o objectRow, w draftWork) error {
		if o.frozen() {
			return ErrFrozen
		}
		var paths []string
		if path != "" {
			paths = []string{path}
		}
		return e.dropChanges(ctx, tx, o, paths, who.Name)
	})
}
