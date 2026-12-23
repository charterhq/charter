package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/files"
	"github.com/charterhq/charter/internal/object"
)

// A put of a file of a draft may name a file of the conversation instead of the text (spec 028): the core
// copies it, so a long text reaches the knowledge of an agent word for word and with where it came from.

const (
	// fromDir is the only place such a file goes to: a text of somebody else is knowledge, never an
	// instruction or a schema.
	fromDir = "knowledge/"
	// fromLimit is how much of a file one put takes: a draft of a new agent goes to the model whole.
	fromLimit = 64 << 10
)

// fromText is the text of a file a put may take.
type fromText struct {
	name string
	date time.Time
	text string
	// link is where the text was read, for one read by an address.
	link *linkSource
}

// errFromFile: the file is not one a put may take. The model reads the text.
var errFromFile = errors.New("no such file in this conversation: take the id of a file of message.files, history, object.attached or object.links")

// fromFiles gives the text of a file by its id, or errFromFile.
type fromFiles func(ctx context.Context, id string) (fromText, error)

// sentTexts reads the files people sent in the conversations about an object.
func sentTexts(q Querier, objectID uuid.UUID) fromFiles {
	return func(ctx context.Context, id string) (fromText, error) {
		fid, err := uuid.Parse(id)
		if err != nil {
			return fromText{}, errFromFile
		}
		var f fromText
		var kind, pdf string
		var data []byte
		err = q.QueryRow(ctx, `SELECT name, kind, created_at, CASE WHEN kind = 'text' THEN data ELSE '' END, coalesce(text, ''), source
			FROM conversation_files WHERE id = $1 AND object_id = $2 AND message_seq IS NOT NULL AND source -> 'list' IS NULL`, fid, objectID).
			Scan(&f.name, &kind, &f.date, &data, &pdf, &f.link)
		if errors.Is(err, pgx.ErrNoRows) {
			return f, errFromFile
		}
		if err != nil {
			return f, err
		}
		switch kind {
		case files.Text:
			f.text = string(data)
		case files.PDF:
			f.text = pdf
		}
		return f, nil
	}
}

// sameFiles gives a put of a new item with the path of a file that is there the id of that file: the answer
// replaces it, and two items of one path are no package. Only a text the model has seen is replaced: a long
// knowledge file comes to it without one. An answer that names the item itself says what becomes of it.
func sameFiles(fields []object.Field, state map[string]any, ops []object.Op) []object.Op {
	out := slices.Clone(ops)
	for i, op := range out {
		if op.Op != "put" || op.From != nil || !touchesFiles(fields, []object.Op{op}) {
			continue
		}
		var next struct{ Path string }
		if json.Unmarshal(op.Value, &next) != nil {
			continue
		}
		name, err := draft.Clean(next.Path)
		if err != nil {
			continue
		}
		list, _ := state[op.Field].([]any)
		id := ""
		for _, it := range list {
			m, _ := it.(map[string]any)
			p, _ := m["path"].(string)
			text, _ := m["content"].(string)
			if m["id"] == op.ID {
				id = ""
				break // not a new item
			}
			if clean, err := draft.Clean(p); err == nil && clean == name && (len(text) <= longKnowledge || !strings.HasPrefix(clean, fromDir)) {
				id, _ = m["id"].(string)
			}
		}
		if id != "" && !slices.ContainsFunc(out, func(x object.Op) bool { return x.Field == op.Field && x.ID == id }) {
			out[i].ID = id
		}
	}
	return out
}

// twice says which items of a field with files have one path.
func twice(fields []object.Field, state map[string]any) (out []string) {
	for _, f := range fields {
		if !f.Files {
			continue
		}
		ids := map[string]string{}
		list, _ := state[f.Name].([]any)
		for _, it := range list {
			m, _ := it.(map[string]any)
			p, _ := m["path"].(string)
			id, _ := m["id"].(string)
			name, err := draft.Clean(p)
			if err != nil {
				continue
			}
			if was, ok := ids[name]; ok {
				out = append(out, fmt.Sprintf("%s: %s is there twice, as %s and as %s: change the one that was there by its id", f.Name, name, was, id))
				continue
			}
			ids[name] = id
		}
	}
	return out
}

// takeFiles puts the text of the named files into the operations that take one. A problem is for the
// model; an error is of the database.
func takeFiles(ctx context.Context, fields []object.Field, ops []object.Op, read fromFiles) (out []object.Op, problems []string, err error) {
	if !slices.ContainsFunc(ops, func(op object.Op) bool { return op.From != nil }) {
		return ops, nil, nil
	}
	out = slices.Clone(ops)
	for i, op := range out {
		if op.From == nil {
			continue
		}
		value, problem, err := takeFile(ctx, fields, op, read)
		if err != nil {
			return nil, nil, err
		}
		if problem != "" {
			problems = append(problems, fmt.Sprintf("state_ops[%d]: from: %s", i, problem))
			continue
		}
		out[i].Value, out[i].From = value, nil
	}
	return out, problems, nil
}

func takeFile(ctx context.Context, fields []object.Field, op object.Op, read fromFiles) (value json.RawMessage, problem string, err error) {
	if op.Op != "put" || !touchesFiles(fields, []object.Op{op}) {
		return nil, "only a put of a file of the draft takes its text from a file", nil
	}
	var item map[string]any
	if json.Unmarshal(op.Value, &item) != nil || item == nil {
		return nil, "value is {path}, without content", nil
	}
	if _, ok := item["content"]; ok {
		return nil, "give either content or from, not both", nil
	}
	if gone, _ := item["deleted"].(bool); gone {
		return nil, "a deleted file has no text", nil
	}
	p, _ := item["path"].(string)
	if clean, err := draft.Clean(p); err != nil || !strings.HasPrefix(clean, fromDir) {
		return nil, "the path has to be in " + fromDir, nil
	}
	f, err := read(ctx, op.From.File)
	if errors.Is(err, errFromFile) {
		return nil, err.Error(), nil
	}
	if err != nil {
		return nil, "", err
	}
	text, problem := cutText(strings.TrimPrefix(f.text, "\ufeff"), op.From.First, op.From.Last)
	if problem != "" {
		return nil, f.name + ": " + problem, nil
	}
	if strings.EqualFold(path.Ext(p), ".md") {
		text = sourceLine(f) + "\n\n" + text
	}
	item["content"] = text
	value, err = json.Marshal(item)
	return value, "", err
}

// sourceLine says where the text of a knowledge file came from: one read by an address names it and its version, so
// whoever looks at the agent later sees what to compare with.
func sourceLine(f fromText) string {
	parts := []string{f.name}
	if l := f.link; l != nil {
		if parts = []string{oneLine(l.Title), l.URL}; parts[0] == "" {
			parts = parts[1:]
		}
		if l.Version != "" {
			parts = append(parts, "version "+oneLine(l.Version))
		}
		if l.Partial {
			parts = append(parts, "only the beginning")
		}
	}
	return "Source: " + strings.Join(append(parts, f.date.UTC().Format(time.DateOnly)), ", ")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// sourced is the first line of a copy the core made.
var sourced = regexp.MustCompile(`^Source: .+, \d{4}-\d{2}-\d{2}$`)

// falseSources are the knowledge files that say in their first line that they are a copy of something and are not:
// the text under the line was changed or written by the model. asked are the operations as the model gave them, text
// gives a file of the base by its path.
func falseSources(fields []object.Field, before, after map[string]any, asked []object.Op, text func(string) (string, bool)) []string {
	copied := map[string]bool{}
	for _, op := range asked {
		var item struct{ Path string }
		if op.From != nil && json.Unmarshal(op.Value, &item) == nil {
			if p, err := draft.Clean(item.Path); err == nil {
				copied[p] = true
			}
		}
	}
	contents := func(state map[string]any, field string) map[string]string {
		out := map[string]string{}
		list, _ := state[field].([]any)
		for _, it := range list {
			m, _ := it.(map[string]any)
			p, _ := m["path"].(string)
			if c, ok := m["content"].(string); ok {
				out[p] = c
			}
		}
		return out
	}
	var ps []string
	for _, f := range fields {
		if !f.Files {
			continue
		}
		was := contents(before, f.Name)
		now := contents(after, f.Name)
		for _, p := range slices.Sorted(maps.Keys(now)) {
			line, _, _ := strings.Cut(now[p], "\n")
			if !strings.HasPrefix(p, fromDir) || copied[p] || !sourced.MatchString(strings.TrimSuffix(line, "\r")) {
				continue
			}
			old, ok := was[p]
			if !ok && text != nil {
				old, ok = text(p)
			}
			if !ok || old != now[p] {
				ps = append(ps, fmt.Sprintf("%s: its first line says that it is a copy (%s), and the text under it is changed: put the file anew with from, or take that line away together with the change", p, line))
			}
		}
	}
	return ps
}

// cutText is the piece of a text from the line first to the line last, both in it; without them from the
// beginning and to the end. The bytes of the piece stay as they are.
func cutText(text, first, last string) (piece, problem string) {
	if strings.TrimSpace(text) == "" {
		return "", "there is no text in the file (an image, or a scan)"
	}
	from, to := 0, len(text)
	if first != "" {
		at, _, n := findLine(text, first)
		if n != 1 {
			return "", lineProblem("first", n) + ", take one that occurs once"
		}
		from = at
	}
	if last != "" {
		// a line repeats often (a fence, a rule): the first one from the beginning of the piece on ends it
		_, end, n := findLine(text[from:], last)
		if n == 0 {
			return "", lineProblem("last", n) + " from first on"
		}
		to = from + end
	}
	if to-from > fromLimit {
		return "", fmt.Sprintf("the text is %d bytes, one file takes %d: take the piece the agent needs with first and last, or split it into files", to-from, fromLimit)
	}
	if at := keyLine(text[from:to]); at > 0 {
		return "", fmt.Sprintf("line %d of the text looks like it holds a key or a password, and everybody who sees the agent sees its knowledge: ask the person for the file without it, or take a piece without that line", at)
	}
	return text[from:to], ""
}

// lineStart is the least of a line that may stand for the whole of it.
const lineStart = 12

// findLine finds a line that says want, spaces at its ends aside, or, when there is none, that begins with
// it: a paragraph is one line. start and end are of the first such line, with its line break; n is how many.
func findLine(text, want string) (start, end, n int) {
	want = strings.TrimSpace(want)
	if want == "" {
		return 0, 0, 0
	}
	find := func(is func(line string) bool) {
		at := 0
		for line := range strings.Lines(text) {
			if is(strings.TrimSpace(line)) {
				if n++; n == 1 {
					start, end = at, at+len(line)
				}
			}
			at += len(line)
		}
	}
	if find(func(line string) bool { return line == want }); n == 0 && len(want) >= lineStart {
		find(func(line string) bool { return strings.HasPrefix(line, want) })
	}
	return start, end, n
}

func lineProblem(field string, n int) string {
	if n == 0 {
		return field + ": no such line: copy one line of the file, or its beginning"
	}
	return fmt.Sprintf("%s: the line is there %d times", field, n)
}

// keyLine is the number of the first line with what looks like a key, 0 when there is none. A path of
// mixed case is not one here: a refusal stops the person, not only hides a word.
func keyLine(text string) int {
	n := 0
	for line := range strings.Lines(text) {
		n++
		for _, s := range keyCandidate.FindAllString(line, -1) {
			if looksLikeKey(s) && (!strings.Contains(s, "/") || slices.ContainsFunc(keyPrefixes, func(p string) bool { return strings.HasPrefix(s, p) })) {
				return n
			}
		}
	}
	return 0
}

// attachedMax is how many files of the conversations about an object its input names.
const attachedMax = 50

// attachedFiles names the texts people sent in the conversations about an object, newest first: a file stays
// good for a put when its message has left the history.
func (e *Engine) attachedFiles(ctx context.Context, objectID uuid.UUID) ([]FileView, error) {
	rows, err := e.pool.Query(ctx, `SELECT id::text, name, kind, media_type, size FROM conversation_files
		WHERE object_id = $1 AND message_seq IS NOT NULL AND kind <> 'image' AND source IS NULL ORDER BY created_at DESC, id LIMIT $2`, objectID, attachedMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (f FileView, err error) {
		return f, r.Scan(&f.ID, &f.Name, &f.Kind, &f.MediaType, &f.Size)
	})
}

// longKnowledge is the longest knowledge file the state of an input carries whole.
const longKnowledge = 8 << 10

// shortState is the state for the input of a scenario with @files: a long knowledge file comes by its path
// and size, and the model reads it with charter.files. Else it would go to the model on every turn. cut says
// whether there is one.
func shortState(fields []object.Field, state map[string]any) (out map[string]any, cut bool) {
	out = state
	for _, f := range fields {
		if !f.Files {
			continue
		}
		list, _ := state[f.Name].([]any)
		var short []any
		for i, it := range list {
			m, _ := it.(map[string]any)
			p, _ := m["path"].(string)
			text, _ := m["content"].(string)
			if len(text) <= longKnowledge || !strings.HasPrefix(p, fromDir) {
				continue
			}
			if short == nil {
				short = slices.Clone(list)
			}
			item := maps.Clone(m)
			delete(item, "content")
			item["size"], item["note"] = len(text), "long: read it with "+FilesTool
			short[i] = item
		}
		if short != nil {
			out = maps.Clone(out)
			out[f.Name], cut = short, true
		}
	}
	return out, cut
}
