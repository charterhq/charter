package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/files"
)

// Files people attach to a message in a conversation about an object. A file is uploaded before the
// message is sent and is a draft until the message carries it; the message's transaction binds it.
// The model gets the files of a turn through the step request, never through the run input: the input
// only lists them, so bytes and texts of files stay out of the journal.

// Budget of a model step: files of the current message first, then of earlier messages newest first.
// What does not fit is listed by name and type only.
const (
	fileChars     = 100_000
	turnFileChars = 200_000
	turnImages    = 10
	turnImageSize = 15 << 20
	draftLifetime = 24 * time.Hour
)

var (
	// ErrFileNotFound: no such file, or the caller may not see it.
	ErrFileNotFound = errors.New("file not found")
	// ErrFileSent: a sent file cannot be deleted.
	ErrFileSent = errors.New("the file is in a sent message")
	// ErrQuota: too many draft files of a person, or too many bytes on an object.
	ErrQuota = errors.New("file quota exceeded")
)

// FilesError lists what is wrong with the files of a message.
type FilesError struct{ Problems []string }

func (e *FilesError) Error() string { return "files: " + strings.Join(e.Problems, "; ") }

// FileView is a stored file without its bytes.
type FileView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	// Pasted: a long text pasted into the message, kept beside it.
	Pasted bool `json:"pasted,omitempty"`
}

// FileRef is a file as the model's input lists it. Attached says whether the step carries it; a file
// left out of the budget is known by name and type only.
type FileRef struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Size      int64  `json:"size"`
	Attached  bool   `json:"attached"`
	Truncated bool   `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Upload is a file a person uploads to a conversation.
type Upload struct {
	ObjectID, ConversationID, By, Name string
	Data                               []byte
	// Pasted: the text was pasted into the message and is a part of it.
	Pasted bool
}

// UploadFile checks a file and keeps it as a draft of the uploader.
func (e *Engine) UploadFile(ctx context.Context, u Upload) (FileView, error) {
	name := files.SafeName(u.Name)
	kind, mt, err := files.Classify(name, u.Data)
	if err != nil {
		return FileView{}, err
	}
	if int64(len(u.Data)) > files.Limit(kind) {
		return FileView{}, &TooLargeError{Limit: files.Limit(kind)}
	}
	var text *string
	if kind == files.PDF {
		t, err := files.PDFText(u.Data)
		if err != nil {
			return FileView{}, err
		}
		text = &t
	}
	o, err := e.loadObject(ctx, e.pool, u.ObjectID, false)
	if err != nil {
		return FileView{}, err
	}
	if o.ArchivedAt != nil {
		return FileView{}, ErrArchived
	}
	c, err := conversationOf(ctx, e.pool, o.ID, u.ConversationID)
	if err != nil {
		return FileView{}, err
	}
	if c.ArchivedAt != nil {
		return FileView{}, ErrArchived
	}
	if u.Pasted {
		if kind != files.Text {
			return FileView{}, files.ErrUnsupported
		}
		// what a message would not keep the text beside it does not keep either
		cv, err := ConnectionVersion(ctx, e.pool, o.Agent, o.Connection)
		if err != nil {
			return FileView{}, err
		}
		said := e.mask.In(ctx).String(string(u.Data))
		if takesKeys(cv.Package) {
			said = hideFileKeys(said)
		}
		u.Data = []byte(said)
	}
	sum := sha256.Sum256(u.Data)
	v := FileView{ID: uuid.NewString(), Name: name, Kind: kind, MediaType: mt, Size: int64(len(u.Data)), Pasted: u.Pasted}
	// The quotas are checked in the insert itself, so parallel uploads cannot pass them together.
	tag, err := e.pool.Exec(ctx, `
		INSERT INTO conversation_files (id, object_id, conversation_id, name, kind, media_type, size, sha256, uploaded_by, data, text, created_at, pasted)
		SELECT $1, $2, $3, $4, $5, $6, $7::bigint, $8, $9, $10, $11, $14, $15
		WHERE (SELECT count(*) FROM conversation_files WHERE uploaded_by = $9 AND message_seq IS NULL) < $12
		  AND (SELECT coalesce(sum(size), 0) FROM conversation_files WHERE object_id = $2) + $7::bigint <= $13`,
		v.ID, o.ID, c.ID, name, kind, mt, v.Size, hex.EncodeToString(sum[:]), u.By, u.Data, text,
		files.DraftsPerUser, int64(files.BytesPerObject), e.now(), u.Pasted)
	if err != nil {
		return FileView{}, err
	}
	if tag.RowsAffected() == 0 {
		return FileView{}, ErrQuota
	}
	return v, nil
}

// TooLargeError is a file over the limit of its kind.
type TooLargeError struct{ Limit int64 }

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("the file is larger than %d bytes", e.Limit)
}

// StoredFile is a file with its bytes, for download.
type StoredFile struct {
	FileView
	SHA256  string
	Created time.Time
	Data    []byte
}

// File returns a file of the object for a reader: a sent file to anyone who sees the object, a draft
// only to its uploader.
func (e *Engine) File(ctx context.Context, objectID, fileID, reader string) (StoredFile, error) {
	oid, err1 := uuid.Parse(objectID)
	fid, err2 := uuid.Parse(fileID)
	if err1 != nil || err2 != nil {
		return StoredFile{}, ErrFileNotFound
	}
	var f StoredFile
	err := e.pool.QueryRow(ctx, `
		SELECT id::text, name, kind, media_type, size, sha256, created_at, data FROM conversation_files
		WHERE id = $1 AND object_id = $2 AND (message_seq IS NOT NULL OR uploaded_by = $3)`, fid, oid, reader).
		Scan(&f.ID, &f.Name, &f.Kind, &f.MediaType, &f.Size, &f.SHA256, &f.Created, &f.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrFileNotFound
	}
	return f, err
}

// DeleteDraft deletes a file its uploader has not sent.
func (e *Engine) DeleteDraft(ctx context.Context, objectID, fileID, by string) error {
	oid, err1 := uuid.Parse(objectID)
	fid, err2 := uuid.Parse(fileID)
	if err1 != nil || err2 != nil {
		return ErrFileNotFound
	}
	var sent bool
	err := e.pool.QueryRow(ctx, `SELECT message_seq IS NOT NULL FROM conversation_files
		WHERE id = $1 AND object_id = $2 AND uploaded_by = $3`, fid, oid, by).Scan(&sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFileNotFound
	}
	if err != nil {
		return err
	}
	if sent {
		return ErrFileSent
	}
	_, err = e.pool.Exec(ctx, `DELETE FROM conversation_files WHERE id = $1 AND message_seq IS NULL`, fid)
	return err
}

// bindFiles gives the drafts of a message to it in the message's transaction and returns its parts:
// files in the order the author attached them, then links.
func bindFiles(ctx context.Context, tx pgx.Tx, c *Conversation, seq int64) ([]Part, error) {
	parts := []Part{}
	if len(c.Files) > 0 {
		rows, err := tx.Query(ctx, `
			UPDATE conversation_files SET message_seq = $1
			WHERE id::text = ANY($2) AND message_seq IS NULL AND uploaded_by = $3 AND conversation_id::text = $4
			RETURNING id::text, name, media_type, size, pasted`, seq, c.Files, c.Author, c.ID)
		if err != nil {
			return nil, err
		}
		got := map[string]Part{}
		for rows.Next() {
			var p Part
			if err := rows.Scan(&p.ID, &p.Name, &p.MediaType, &p.Size, &p.Pasted); err != nil {
				rows.Close()
				return nil, err
			}
			p.Type = "file"
			got[p.ID] = p
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		var problems []string
		for _, id := range c.Files {
			p, ok := got[id]
			if !ok {
				problems = append(problems, "file "+id+" is not a draft of the author in this conversation")
				continue
			}
			parts = append(parts, p)
			delete(got, id) // a repeated id is one file
		}
		if problems != nil {
			return nil, &FilesError{Problems: problems}
		}
	}
	for _, u := range c.Links {
		parts = append(parts, Part{Type: "link", URL: u})
	}
	return parts, nil
}

// fileRow is a file of the conversation the budget weighs.
type fileRow struct {
	ref   FileRef
	seq   int64
	kind  string
	chars int64
}

// attachFiles lists the files of the message and of the history turns in the input and marks the ones
// the step carries: the current message's first, then earlier turns newest first, within the budget.
func (e *Engine) attachFiles(ctx context.Context, in *MessageInput, mySeq int64, turnSeqs []int64) error {
	seqs := append([]int64{mySeq}, turnSeqs...)
	rows, err := e.pool.Query(ctx, `
		SELECT id::text, message_seq, name, kind, media_type, size,
		       CASE WHEN kind = 'pdf' THEN octet_length(coalesce(text, '')) WHEN kind = 'text' THEN size ELSE 0 END
		FROM conversation_files WHERE message_seq = ANY($1) AND source IS NULL ORDER BY message_seq DESC, created_at`, seqs)
	if err != nil {
		return err
	}
	var all []fileRow
	for rows.Next() {
		var f fileRow
		if err := rows.Scan(&f.ref.ID, &f.seq, &f.ref.Name, &f.kind, &f.ref.Type, &f.ref.Size, &f.chars); err != nil {
			rows.Close()
			return err
		}
		all = append(all, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// newest first: the current message has the largest seq
	var chars, images, imageBytes int64
	bySeq := map[int64][]FileRef{}
	for _, f := range all {
		ref := f.ref
		switch f.kind {
		case files.Image:
			if images < turnImages && imageBytes+ref.Size <= turnImageSize {
				ref.Attached = true
				images++
				imageBytes += ref.Size
			}
		default:
			n := min(f.chars, fileChars)
			if f.kind == files.PDF && f.chars == 0 {
				ref.Note = "the PDF has no text layer (a scan?): its text cannot be read"
				ref.Attached = true
			} else if chars+n <= turnFileChars {
				ref.Attached = true
				ref.Truncated = f.chars > fileChars
				chars += n
			}
		}
		bySeq[f.seq] = append(bySeq[f.seq], ref)
	}
	in.Message.Files = bySeq[mySeq]
	for i := range in.History {
		if fs := bySeq[in.History[i].seq]; fs != nil {
			in.History[i].Files = fs
		}
	}
	return nil
}

// stepImages reads the images the input marks attached, oldest turn first. Texts go as they fit (carry).
func (e *Engine) stepImages(ctx context.Context, input json.RawMessage) ([]driver.Attachment, error) {
	var in struct {
		Message struct {
			Files []FileRef `json:"files"`
		} `json:"message"`
		History []struct {
			Files []FileRef `json:"files"`
		} `json:"history"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, nil // not a message input
	}
	var ids []string
	for _, t := range in.History {
		for _, f := range t.Files {
			if f.Attached {
				ids = append(ids, f.ID)
			}
		}
	}
	for _, f := range in.Message.Files {
		if f.Attached {
			ids = append(ids, f.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := e.pool.Query(ctx, `SELECT id::text, name, kind, media_type, data, coalesce(text, '')
		FROM conversation_files WHERE id::text = ANY($1) AND message_seq IS NOT NULL AND kind = 'image'`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[string]driver.Attachment{}
	for rows.Next() {
		var a driver.Attachment
		var kind, text string
		var data []byte
		if err := rows.Scan(&a.ID, &a.Name, &kind, &a.MediaType, &data, &text); err != nil {
			return nil, err
		}
		a.Data = data
		got[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]driver.Attachment, 0, len(ids))
	for _, id := range ids {
		if a, ok := got[id]; ok { // gone with its conversation: the input still names it
			out = append(out, a)
		}
	}
	return out, nil
}

// cleanupDrafts deletes files uploaded but never sent.
func (e *Engine) cleanupDrafts(ctx context.Context, now time.Time) (int64, error) {
	tag, err := e.pool.Exec(ctx, `DELETE FROM conversation_files WHERE message_seq IS NULL AND created_at < $1`, now.Add(-draftLifetime))
	return tag.RowsAffected(), err
}

// partLinks are the addresses of the link parts of a person's message.
func partLinks(raw []byte) []string {
	return partsOf(raw, "link", func(p Part) string { return p.URL })
}

// partPasted are the ids of the texts pasted into a message.
func partPasted(raw []byte) []string {
	return partsOf(raw, "file", func(p Part) string {
		if p.Pasted {
			return p.ID
		}
		return ""
	})
}

// partFiles are the names of the files among the parts of a message.
func partFiles(raw []byte) []string {
	return partsOf(raw, "file", func(p Part) string { return p.Name })
}

func partsOf(raw []byte, kind string, of func(Part) string) []string {
	var parts []Part
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []string
	for _, p := range parts {
		if p.Type == kind {
			if s := of(p); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
