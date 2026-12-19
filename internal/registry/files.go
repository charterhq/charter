package registry

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/access"
)

// The package of an agent and its versions, to read (spec 012, FR-070–072): the files of a version as
// its publisher sent them, and the versions with what changed in each. 010 builds edits on them.

// VersionsLimit is how many versions the list gives, the newest first.
const VersionsLimit = 100

// FileTextLimit is how much of a file of text the API gives: longer ones are cut and say so.
const FileTextLimit = 256 << 10

// VersionRow is a version of an agent.
type VersionRow struct {
	Version     string        `json:"version"`
	GitSHA      string        `json:"git_sha"`
	Digest      string        `json:"digest"`
	CreatedAt   time.Time     `json:"created_at"`
	PublishedBy string        `json:"published_by"`
	FromDraft   bool          `json:"from_draft"`
	Current     bool          `json:"current"`
	HasFiles    bool          `json:"has_files"`
	Changed     []ChangedFile `json:"changed"`
}

// ChangedFile is a file a version added (A), changed (M) or removed (D) against the version before it
// with files.
type ChangedFile struct {
	Status string `json:"status"`
	Path   string `json:"path"`
}

// FileRow is a file of a version: its path, size and digest; Content only when one file is read.
type FileRow struct {
	Path      string  `json:"path"`
	Size      int     `json:"size"`
	SHA256    string  `json:"sha256"`
	Content   *string `json:"content,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
}

// Versions are the versions of agent name the scope sees, the newest first by when they were made, at
// most VersionsLimit, and how many there are; current is the one the agent is on (applied last).
func (s *Store) Versions(ctx context.Context, scope access.Scope, name string) ([]VersionRow, int, error) {
	if err := s.Visible(ctx, scope, name); err != nil {
		return nil, 0, err
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT v.version, v.git_sha, v.digest, v.created_at, v.published_by, v.source_object IS NOT NULL,
		       v.id = (SELECT c.id FROM agent_versions c WHERE c.agent = $1 AND c.applied_at IS NOT NULL ORDER BY c.applied_at DESC LIMIT 1),
		       v.has_files, v.changed,
		       count(*) OVER ()
		FROM agent_versions v WHERE v.agent = $1
		ORDER BY v.created_at DESC, v.version DESC LIMIT $2`, name, VersionsLimit)
	if err != nil {
		return nil, 0, err
	}
	total := 0
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (VersionRow, error) {
		var v VersionRow
		err := r.Scan(&v.Version, &v.GitSHA, &v.Digest, &v.CreatedAt, &v.PublishedBy, &v.FromDraft, &v.Current, &v.HasFiles, &v.Changed, &total)
		return v, err
	})
	if err != nil {
		return nil, 0, err
	}
	if out == nil {
		out = []VersionRow{}
	}
	return out, total, nil
}

// Files are the files of version of agent name the scope sees, without their content; ErrNotFound when
// the agent or the version is not there. A version from before files has none.
func (s *Store) Files(ctx context.Context, scope access.Scope, name, version string) ([]FileRow, error) {
	id, err := s.versionID(ctx, scope, name, version)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT path, size, sha256 FROM agent_version_files WHERE version_id = $1 ORDER BY path`, id)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileRow, error) {
		var f FileRow
		return f, r.Scan(&f.Path, &f.Size, &f.SHA256)
	})
	if out == nil {
		out = []FileRow{}
	}
	return out, err
}

// File is one file of a version with its content: text up to FileTextLimit, cut at a whole character
// past it (Truncated); a file that is not UTF-8 has no content, only its name and size.
func (s *Store) File(ctx context.Context, scope access.Scope, name, version, path string) (FileRow, error) {
	id, err := s.versionID(ctx, scope, name, version)
	if err != nil {
		return FileRow{}, err
	}
	var f FileRow
	var b []byte
	// the limit and one byte more: a file of 32 MiB is not read whole to give its first 256 KiB
	err = s.Pool.QueryRow(ctx, `SELECT path, size, sha256, substring(content from 1 for $3) FROM agent_version_files WHERE version_id = $1 AND path = $2`, id, path, FileTextLimit+1).
		Scan(&f.Path, &f.Size, &f.SHA256, &b)
	if errors.Is(err, pgx.ErrNoRows) {
		return FileRow{}, ErrNotFound
	}
	if err != nil {
		return FileRow{}, err
	}
	if len(b) > FileTextLimit {
		b, f.Truncated = b[:FileTextLimit], true
		// a character cut in two at the limit goes whole: the text stays UTF-8
		for k := 0; k < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); k++ {
			b = b[:len(b)-1]
		}
	}
	if utf8.Valid(b) {
		text := string(b)
		f.Content = &text
	} else {
		f.Truncated = false
	}
	return f, nil
}

func (s *Store) versionID(ctx context.Context, scope access.Scope, name, version string) (uuid.UUID, error) {
	if err := s.Visible(ctx, scope, name); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := s.Pool.QueryRow(ctx, `SELECT id FROM agent_versions WHERE agent = $1 AND version = $2`, name, version).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}
