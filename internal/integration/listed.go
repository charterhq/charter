package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// AllTools is the word of the file that opens every function the server of a system shows.
const AllTools = "all"

// ReasonNotListed is a function the server of a system does not show.
const ReasonNotListed = "not_listed"

// ShownTool is a function as the server of a system shows it.
type ShownTool struct {
	Name, Title, Description string
	ReadOnly                 bool
	Schema                   json.RawMessage
}

// listedTool is a shown function as it is kept.
type listedTool struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Words  string `json:"words,omitempty"`
	Read   bool   `json:"read,omitempty"`
	Digest string `json:"digest"`
}

// Bounds of what is kept of a server: its words go to people and to a model.
const (
	maxListed       = 500
	maxListedName   = 100
	maxListedTitle  = 80
	maxListedWords  = 200
	maxListedSchema = 32 << 10
)

// oneLine is a text of a server for a line of a list: its first line, without control characters, cut.
func oneLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	r := []rune(strings.Join(strings.FieldsFunc(s, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) }), " "))
	if len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return string(r)
}

func effectOf(readOnly bool) string {
	if readOnly {
		return EffectRead
	}
	return EffectChange
}

// described says whether the file describes the function.
func (s *System) described(name string) bool {
	f, ok := s.Functions[name]
	return ok && !f.Listed
}

// Takes says whether a function a server shows may be one of the system: the file describes it or lets every one in.
func (s *System) Takes(name string) bool {
	return s.described(name) || s.AnyTool && len(name) <= maxListedName && fnRe.MatchString(name)
}

// DigestShown is the digest of a function as the server shows it: what it does and its arguments are of one answer.
func (s *System) DigestShown(name string, readOnly bool, input json.RawMessage) string {
	if s.described(name) {
		return s.DigestOf(name, input)
	}
	return FunctionDigest(name, effectOf(readOnly), input)
}

// For is a function of the system for a connection that agreed to a, nil – to nothing. A function the file does not
// describe is what the owner agreed to, whatever others were shown since: the guard compares it with the server.
func (s *System) For(name string, a *Agreed) (SystemFunction, bool) {
	f, ok := s.Functions[name]
	if ok && !f.Listed || !s.AnyTool || a == nil {
		return f, ok
	}
	if f.Title == "" {
		f.Title = name
	}
	f.Listed, f.Effect = true, a.Effect
	return f, true
}

// listed are the shown functions the file does not describe, sorted, with their arguments.
func (s *System) listed(shown []ShownTool) ([]listedTool, map[string]json.RawMessage) {
	out, schemas := []listedTool{}, map[string]json.RawMessage{}
	seen := map[string]bool{}
	for _, t := range shown {
		if seen[t.Name] || s.described(t.Name) || !s.Takes(t.Name) || len(out) == maxListed {
			continue
		}
		seen[t.Name] = true
		l := listedTool{Name: t.Name, Title: oneLine(t.Title, maxListedTitle), Words: oneLine(t.Description, maxListedWords), Read: t.ReadOnly,
			Digest: s.DigestShown(t.Name, t.ReadOnly, t.Schema)}
		if l.Title == "" {
			l.Title = t.Name
		}
		out = append(out, l)
		if len(t.Schema) <= maxListedSchema && json.Valid(t.Schema) {
			schemas[t.Name] = t.Schema
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, schemas
}

// withListed is the system with these functions besides those the file describes.
func (s *System) withListed(l []listedTool) *System {
	out := *s
	out.Functions = make(map[string]SystemFunction, len(s.Functions)+len(l))
	for n, f := range s.Functions {
		if !f.Listed {
			out.Functions[n] = f
		}
	}
	for _, t := range l {
		if !out.described(t.Name) {
			f := SystemFunction{Title: t.Title, Effect: effectOf(t.Read), Listed: true, Words: t.Words, ListedDigest: t.Digest}
			if s.Added != nil {
				if m, ok := s.Added.ByItself[t.Name]; ok && m.Digest == t.Digest && !t.Read {
					f.Undo, f.Target = true, []string{m.Target}
				}
			}
			out.Functions[t.Name] = f
		}
	}
	return &out
}

// WithShown is the system with what its server shows now.
func (s *System) WithShown(shown []ShownTool) *System {
	if !s.AnyTool {
		return s
	}
	l, _ := s.listed(shown)
	return s.withListed(l)
}

// attachListed gives the systems the functions their servers showed last.
func attachListed(ctx context.Context, q querier, systems []*System) error {
	if !slices.ContainsFunc(systems, func(s *System) bool { return s.AnyTool }) {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT system, url, tools FROM system_tools`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, url string
		var l []listedTool
		if err := rows.Scan(&name, &url, &l); err != nil {
			return err
		}
		for i, s := range systems {
			if s.Name == name && s.AnyTool && s.URL == url {
				systems[i] = s.withListed(l)
			}
		}
	}
	return rows.Err()
}

// Beginner starts a transaction.
type Beginner interface {
	querier
	Begin(ctx context.Context) (pgx.Tx, error)
}

// KeepShown keeps what the server of a system shows, for people and the builder to choose from. whole – a person has
// just had the key proved, and what is not shown is gone; else only what is new or other is taken. true – something
// is other than before, and the generation of the registry is raised. An empty answer changes nothing.
func KeepShown(ctx context.Context, db Beginner, s *System, shown []ShownTool, whole bool) (bool, error) {
	if !s.AnyTool || len(shown) == 0 {
		return false, nil
	}
	fresh, args := s.listed(shown)
	next := func(ctx context.Context, q querier) ([]listedTool, map[string]json.RawMessage, bool, error) {
		var url string
		var was []listedTool
		var known bool // a core of the release before kept the list without saying what is not new
		look, of := `SELECT url, tools, EXISTS (SELECT 1 FROM system_known WHERE system = $1) FROM system_tools WHERE system = $1`, any(s.Name)
		if s.OfOrg() {
			look, of = `SELECT spec ->> 'url', tools, known IS NOT NULL FROM org_systems WHERE id = $1 AND tools IS NOT NULL`, s.Added.ID
		}
		err := q.QueryRow(ctx, look, of).Scan(&url, &was, &known)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && url != s.URL {
			return fresh, args, true, nil
		}
		if err != nil {
			return nil, nil, false, err
		}
		if whole {
			return fresh, args, !known || !slices.Equal(was, fresh), nil
		}
		all := map[string]listedTool{}
		for _, t := range was {
			all[t.Name] = t
		}
		for _, t := range fresh {
			all[t.Name] = t
		}
		out := slices.SortedFunc(maps.Values(all), func(a, b listedTool) int { return strings.Compare(a.Name, b.Name) })
		return out, args, (!known || !slices.Equal(was, out)) && len(out) <= maxListed, nil
	}
	if _, _, other, err := next(ctx, db); err != nil || !other {
		return false, err
	}
	changed := false
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// the registry first, as an apply does
		if _, err := tx.Exec(ctx, `SELECT 1 FROM integrations_state FOR UPDATE`); err != nil {
			return err
		}
		l, schemas, other, err := next(ctx, tx)
		if err != nil || !other {
			return err
		}
		tools, _ := json.Marshal(l)
		raw, _ := json.Marshal(schemas)
		// what the server shows first is not new, what comes later is
		var changes []string
		for _, t := range l {
			if !t.Read {
				changes = append(changes, t.Name)
			}
		}
		if s.OfOrg() {
			tag, err := tx.Exec(ctx, `UPDATE org_systems SET tools = $3, schemas = CASE WHEN $5 THEN $4 ELSE schemas || $4 END, known = coalesce(known, $6::text[], '{}')
				WHERE id = $1 AND spec ->> 'url' = $2`, s.Added.ID, s.URL, tools, raw, whole, changes)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			changed = true
			_, err = tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`)
			return err
		}
		// a core with an older file does not write over the list of the new server
		tag, err := tx.Exec(ctx, `
			INSERT INTO system_tools (system, url, tools, schemas)
			SELECT name, $2, $3, $4 FROM integration_systems WHERE name = $1 AND spec ->> 'url' = $2
			ON CONFLICT (system) DO UPDATE SET url = $2, tools = $3, schemas = CASE WHEN $5 OR system_tools.url <> $2 THEN $4 ELSE system_tools.schemas || $4 END`,
			s.Name, s.URL, tools, raw, whole)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		changed = true
		if _, err := tx.Exec(ctx, `INSERT INTO system_known (system, functions) VALUES ($1, coalesce($2::text[], '{}')) ON CONFLICT DO NOTHING`, s.Name, changes); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE integrations_state SET generation = generation + 1`)
		return err
	})
	return changed && err == nil, err
}

// ShownArgs are the arguments of functions the file does not describe, by function: name and first words of each,
// without those the file closes.
func ShownArgs(ctx context.Context, q querier, s *System, names []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	var raw map[string]json.RawMessage
	from, of := `system_tools, unnest($2::text[]) k WHERE system = $1 AND url = $3`, any(s.Name)
	if s.OfOrg() {
		from, of = `org_systems, unnest($2::text[]) k WHERE id = $1 AND spec ->> 'url' = $3`, s.Added.ID
	}
	err := q.QueryRow(ctx, `SELECT coalesce(jsonb_object_agg(k, schemas -> k), '{}') FROM `+from+` AND schemas ? k`, of, names, s.URL).Scan(&raw)
	if err != nil {
		return nil, err
	}
	for n, sc := range raw {
		var doc struct {
			Properties map[string]struct {
				Type        any    `json:"type"`
				Description string `json:"description"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if json.Unmarshal(sc, &doc) != nil {
			continue
		}
		args := map[string]string{}
		for a, p := range doc.Properties {
			words := oneLine(p.Description, maxListedWords)
			if t, ok := p.Type.(string); ok {
				words = strings.TrimSpace(t + ". " + words)
			}
			if slices.Contains(doc.Required, a) {
				words = "required, " + words
			}
			args[a] = words
		}
		out[n] = args
	}
	return out, nil
}

// OpenSchema are the arguments of a function without those the installation closes.
func (f SystemFunction) OpenSchema(schema json.RawMessage) json.RawMessage {
	if len(f.ClosedArgs) == 0 {
		return schema
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(schema))
	dec.UseNumber()
	if dec.Decode(&doc) != nil {
		return schema
	}
	if props, ok := doc["properties"].(map[string]any); ok {
		for _, a := range f.ClosedArgs {
			delete(props, a)
		}
	}
	if req, ok := doc["required"].([]any); ok {
		doc["required"] = slices.DeleteFunc(req, func(v any) bool { s, _ := v.(string); return slices.Contains(f.ClosedArgs, s) })
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return schema
	}
	return out
}

// ClosedArg is the first argument of a call the installation closes; "" – there is none.
func (f SystemFunction) ClosedArg(args json.RawMessage) string {
	var m map[string]json.RawMessage
	if len(f.ClosedArgs) == 0 || json.Unmarshal(args, &m) != nil {
		return ""
	}
	for _, a := range f.ClosedArgs {
		if _, ok := m[a]; ok {
			return a
		}
	}
	return ""
}

// cutRe ends an answer that was longer than the installation reads.
var cutRe = regexp.MustCompile(`\n\[cut: \d+ of \d+ bytes\]$`)

// Failed says whether an answer without an error tells of one all the same: servers answer "done" with what went
// wrong inside. An answer that was cut cannot be told from one.
func Failed(raw json.RawMessage) bool {
	v := AnswerOf(raw)
	if s, ok := v.(string); ok {
		return cutRe.MatchString(s) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "error")
	}
	return failedIn(v, 0)
}

func failedIn(v any, depth int) bool {
	if depth > 5 {
		return false
	}
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, func(el any) bool { return failedIn(el, depth+1) })
	case map[string]any:
		for k, el := range x {
			switch k {
			case "success", "ok":
				if el == false {
					return true
				}
			case "error", "errors", "failed", "isError":
				if said(el) {
					return true
				}
			}
			if failedIn(el, depth+1) {
				return true
			}
		}
	}
	return false
}

// said tells a value that says something from an empty one.
func said(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return strings.TrimSpace(x) != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}
