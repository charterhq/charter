// Package skills fetches the skills a package names by tag from the skill sources of the installation
// and keeps snapshots of them: the files of the folder at the tag, the commit and the digest. A
// version that is published keeps its skills in its package; runs never read git.
package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	git "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/secret"
)

// Error codes of a publication.
const (
	CodeUnknown     = "skill_source_unknown"
	CodeMoved       = "skill_moved"
	CodeUnavailable = "skill_source_unavailable"
)

// Error is a skill that cannot be had: the code the API answers with and what to tell people.
type Error struct {
	Code  string
	Msg   string
	Extra map[string]any
}

func (e *Error) Error() string { return e.Msg }

// Status is the HTTP status of the error.
func (e *Error) Status() int {
	switch e.Code {
	case CodeMoved:
		return http.StatusConflict
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusUnprocessableEntity
}

// MaxFolderBytes bounds the files of one skill folder kept in a snapshot.
const MaxFolderBytes = 4 << 20

// Resolver fetches skills from skill sources and keeps their snapshots in Postgres.
type Resolver struct {
	Pool    *pgxpool.Pool
	Store   *secret.Store
	Timeout time.Duration
	// By names who publishes, for the snapshot.
	By string
	// Owner is the account the agent belongs to, or will once published: a skill source of "*" is
	// for agents of the service account only. nil reads the owner from the registry, and a new agent
	// is then the service account's (agentd apply).
	Owner *uuid.UUID
}

// For is the resolver for an agent of owner; uuid.Nil reads the owner from the registry.
func (r *Resolver) For(owner uuid.UUID) *Resolver {
	c := *r
	c.Owner = nil
	if owner != uuid.Nil {
		c.Owner = &owner
	}
	return &c
}

// allows says whether agent may read the skill source: by its name, or by "*" an agent of the
// service account.
func (r *Resolver) allows(ctx context.Context, src *integration.SkillSource, agent string) (bool, error) {
	if slices.Contains(src.Agents, agent) {
		return true, nil
	}
	if !src.AnyAgent {
		return false, nil
	}
	var service bool
	var err error
	if r.Owner != nil {
		err = r.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND issuer = 'charter' AND subject = 'platform')`,
			*r.Owner).Scan(&service)
	} else {
		err = r.Pool.QueryRow(ctx, `SELECT o.issuer = 'charter' AND o.subject = 'platform' FROM agents a JOIN accounts o ON o.id = a.owner_id
			WHERE a.name = $1`, agent).Scan(&service)
		if errors.Is(err, pgx.ErrNoRows) {
			return true, nil
		}
	}
	return service, err
}

// Stored is the compiled package of the version already published from the same source files, nil
// when there is none: publishing it again reads no git.
func (r *Resolver) Stored(ctx context.Context, agent, version, sourceDigest string) (json.RawMessage, error) {
	var b []byte
	err := r.Pool.QueryRow(ctx, `SELECT package FROM agent_versions WHERE agent = $1 AND version = $2 AND source_digest = $3 AND source_digest <> ''`,
		agent, version, sourceDigest).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// Resolve gives the skills of the refs: from a snapshot whose tag still points at its commit, or
// fetched and kept. A git server that does not answer is a warning when a snapshot exists. With dryRun
// nothing is kept.
func (r *Resolver) Resolve(ctx context.Context, agent string, refs []pkg.SkillRef, dryRun bool) ([]pkg.SkillFiles, []string, error) {
	var out []pkg.SkillFiles
	var warnings []string
	for _, ref := range refs {
		src, err := r.source(ctx, ref.Source)
		if err != nil {
			return nil, nil, err
		}
		ok := false
		if src != nil {
			if ok, err = r.allows(ctx, src, agent); err != nil {
				return nil, nil, err
			}
		}
		if !ok {
			return nil, nil, &Error{Code: CodeUnknown, Msg: fmt.Sprintf("skill %s: no skill source %s for agent %s in the integrations of this installation", ref.Name, ref.Source, agent)}
		}
		snap, err := r.snapshot(ctx, ref)
		if err != nil {
			return nil, nil, err
		}
		auth, err := r.auth(ctx, src)
		if err != nil {
			return nil, nil, err
		}
		commit, lerr := r.tagCommit(ctx, src.URL, auth, ref.Version)
		switch {
		case lerr != nil && snap != nil:
			warnings = append(warnings, fmt.Sprintf("skill %s: %s did not answer (%v): the snapshot of %s at commit %s is used", ref.Name, ref.Source, lerr, ref.Version, short(snap.commit)))
		case lerr != nil:
			return nil, nil, &Error{Code: CodeUnavailable, Msg: fmt.Sprintf("skill %s: %s: %v", ref.Name, ref.Source, lerr)}
		case commit == "":
			return nil, nil, &Error{Code: CodeUnknown, Msg: fmt.Sprintf("skill %s: %s has no tag %s", ref.Name, ref.Source, ref.Version)}
		case snap != nil && snap.commit != commit:
			return nil, nil, &Error{Code: CodeMoved, Msg: fmt.Sprintf("skill %s: tag %s of %s moved from %s to %s: tag a new version, or the platform team forgets the snapshot",
				ref.Name, ref.Version, ref.Source, short(snap.commit), short(commit)), Extra: map[string]any{"snapshot_commit": snap.commit, "remote_commit": commit}}
		}
		if snap == nil {
			files, err := r.fetch(ctx, src.URL, auth, ref.Version, ref.Path)
			if err != nil {
				return nil, nil, &Error{Code: CodeUnavailable, Msg: fmt.Sprintf("skill %s: %s: %v", ref.Name, ref.Source, err)}
			}
			snap = &snapshot{commit: commit, files: files, digest: pkg.SkillDigest(files)}
			if !dryRun {
				if snap, err = r.keep(ctx, ref, snap); err != nil {
					return nil, nil, err
				}
			}
		}
		sf := pkg.SkillFiles{Index: ref.Index, Name: ref.Name, Path: ref.Path, Source: ref.Source, Version: ref.Version, Commit: snap.commit,
			Folder: snap.files}
		for _, f := range ref.Files {
			text, ok := snap.file(f)
			if !ok {
				return nil, nil, &Error{Code: CodeUnknown, Msg: fmt.Sprintf("skill %s: %s at %s has no file %s/%s", ref.Name, ref.Source, ref.Version, ref.Path, f)}
			}
			sf.Files = append(sf.Files, pkg.SkillFile{Path: f, Text: text})
		}
		if md, ok := snap.file("SKILL.md"); ok {
			v, warn := pkg.SkillOwnerVersion([]byte(md))
			sf.OwnerVersion = v
			if warn != "" {
				warnings = append(warnings, fmt.Sprintf("skill %s: %s", ref.Name, warn))
			}
		}
		sf.Digest = pkg.SkillDigest(sf.Files)
		out = append(out, sf)
	}
	return out, warnings, nil
}

// Forget removes a snapshot: the next publication fetches the skill again. Versions published on it
// keep their skills.
func Forget(ctx context.Context, pool *pgxpool.Pool, source, path, version string, by audit.Actor) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `DELETE FROM skill_snapshots WHERE source = $1 AND path = $2 AND version = $3`, source, path, version)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if err := audit.Write(ctx, tx, by.Entry(audit.SkillsForget, source+"/"+path+"@"+version,
		map[string]string{"source": source, "path": path, "version": version})); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func short(c string) string {
	if len(c) > 8 {
		return c[:8]
	}
	return c
}

type snapshot struct {
	commit string
	digest string
	files  []pkg.SkillFile
}

func (s *snapshot) file(name string) (string, bool) {
	for _, f := range s.files {
		if f.Path == name && !f.Skipped {
			return f.Text, true
		}
	}
	return "", false
}

func (r *Resolver) source(ctx context.Context, name string) (*integration.SkillSource, error) {
	var s integration.SkillSource
	var auth []byte
	var agents []string
	err := r.Pool.QueryRow(ctx, `SELECT name, url, origin, auth, agents FROM skill_sources WHERE name = $1`, name).
		Scan(&s.Name, &s.URL, &s.Origin, &auth, &agents)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(auth, &s.Auth)
	s.AnyAgent, s.Agents = agents == nil, agents
	return &s, nil
}

func (r *Resolver) snapshot(ctx context.Context, ref pkg.SkillRef) (*snapshot, error) {
	var s snapshot
	var files []byte
	err := r.Pool.QueryRow(ctx, `SELECT commit, digest, files FROM skill_snapshots WHERE source = $1 AND path = $2 AND version = $3`,
		ref.Source, ref.Path, ref.Version).Scan(&s.commit, &s.digest, &files)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(files, &s.files); err != nil {
		return nil, err
	}
	return &s, nil
}

// keep stores a snapshot; when another publication kept one first, that one is the snapshot.
func (r *Resolver) keep(ctx context.Context, ref pkg.SkillRef, s *snapshot) (*snapshot, error) {
	files, err := json.Marshal(s.files)
	if err != nil {
		return nil, err
	}
	if _, err := r.Pool.Exec(ctx, `INSERT INTO skill_snapshots (source, path, version, commit, digest, files, fetched_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`, ref.Source, ref.Path, ref.Version, s.commit, s.digest, files, r.By); err != nil {
		return nil, err
	}
	kept, err := r.snapshot(ctx, ref)
	if err != nil || kept == nil {
		return s, err
	}
	if kept.commit != s.commit {
		return nil, &Error{Code: CodeMoved, Msg: fmt.Sprintf("skill %s: another publication kept tag %s at %s", ref.Name, ref.Version, short(kept.commit)),
			Extra: map[string]any{"snapshot_commit": kept.commit, "remote_commit": s.commit}}
	}
	return kept, nil
}

// auth reads the key of a skill source: the secret of the file, by name.
func (r *Resolver) auth(ctx context.Context, src *integration.SkillSource) (*githttp.BasicAuth, error) {
	if src.Auth.Type != "basic" {
		return nil, nil
	}
	var ref, origin string
	err := r.Pool.QueryRow(ctx, `SELECT ref, origin FROM integration_secrets WHERE name = $1`, src.Auth.Secret).Scan(&ref, &origin)
	if err != nil {
		return nil, &Error{Code: CodeUnknown, Msg: fmt.Sprintf("skill source %s: no secret %s", src.Name, src.Auth.Secret)}
	}
	if origin != src.Origin {
		return nil, &Error{Code: CodeUnknown, Msg: fmt.Sprintf("skill source %s: secret %s is bound to %s", src.Name, src.Auth.Secret, origin)}
	}
	parsed, err := secret.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	v, err := r.Store.Value(ctx, parsed)
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, Msg: fmt.Sprintf("skill source %s: the key cannot be read now", src.Name)}
	}
	return &githttp.BasicAuth{Username: src.Auth.Username, Password: v}, nil
}

func (r *Resolver) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return time.Minute
}

// tagCommit is the commit a tag points at, peeled; "" when the tag is not there.
func (r *Resolver) tagCommit(ctx context.Context, url string, auth *githttp.BasicAuth, tag string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	rem := git.NewRemote(memory.NewStorage(), &gitconfig.RemoteConfig{Name: "origin", URLs: []string{url}})
	opts := &git.ListOptions{PeelingOption: git.AppendPeeled}
	if auth != nil {
		opts.Auth = auth
	}
	refs, err := rem.ListContext(ctx, opts)
	if err != nil {
		return "", err
	}
	name := plumbing.NewTagReferenceName(tag).String()
	commit := ""
	for _, ref := range refs {
		switch ref.Name().String() {
		case name + "^{}":
			return ref.Hash().String(), nil // an annotated tag, peeled to its commit
		case name:
			commit = ref.Hash().String()
		}
	}
	return commit, nil
}

// fetch reads every file of the folder at the tag.
func (r *Resolver) fetch(ctx context.Context, url string, auth *githttp.BasicAuth, tag, dir string) ([]pkg.SkillFile, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	opts := &git.CloneOptions{URL: url, ReferenceName: plumbing.NewTagReferenceName(tag), SingleBranch: true, Depth: 1, Tags: git.NoTags}
	if auth != nil {
		opts.Auth = auth
	}
	repo, err := git.CloneContext(ctx, memory.NewStorage(), nil, opts)
	if err != nil {
		return nil, err
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	c, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, err
	}
	sub, err := tree.Tree(dir)
	if err != nil {
		return nil, fmt.Errorf("no folder %s at %s", dir, tag)
	}
	var files []pkg.SkillFile
	total := 0
	err = sub.Files().ForEach(func(f *object.File) error {
		rd, err := f.Reader()
		if err != nil {
			return err
		}
		defer func() { _ = rd.Close() }()
		b, err := io.ReadAll(io.LimitReader(rd, MaxFolderBytes+1))
		if err != nil {
			return err
		}
		total += len(b)
		if total > MaxFolderBytes {
			return fmt.Errorf("the folder %s is larger than %d MiB", dir, MaxFolderBytes>>20)
		}
		if !utf8.Valid(b) || f.Mode == filemode.Symlink {
			// a binary file or a link is no instruction: its text stays out of the snapshot, its name is
			// kept so a package script folder holding it is refused
			files = append(files, pkg.SkillFile{Path: path.Clean(strings.TrimPrefix(f.Name, "./")), Skipped: true})
			return nil
		}
		files = append(files, pkg.SkillFile{Path: path.Clean(strings.TrimPrefix(f.Name, "./")), Text: string(b)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}
