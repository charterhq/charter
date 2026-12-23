package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/eventmap"
	"github.com/charterhq/charter/internal/secret"
)

// A link a person gives in a conversation is read by a function of its system (spec 028): the templates of the
// file say which addresses of the system the core understands and how it asks for what is there. The core knows no
// system by name.

// FileLink is a kind of address of a system: a template of its path and query, and the call that reads it.
type FileLink struct {
	URL string `yaml:"url"`
	// PlusIsSpace: the system writes a space in a path as +.
	PlusIsSpace bool `yaml:"plus_is_space"`
	// Root lets the template be of names alone: it takes every address the ones before it did not. Except are
	// segments an address of this kind never has.
	Root   bool     `yaml:"root"`
	Except []string `yaml:"except"`
	// Read is for a text, List for a folder; a template has one of them.
	Read *FileLinkRead `yaml:"read"`
	List *FileLinkList `yaml:"list"`
}

// FileLinkList is a call that lists the files under an address.
type FileLinkList struct {
	Function string         `yaml:"function"`
	Args     map[string]any `yaml:"args"`
	// Title is made of the names of the url. Items are the paths of the files in the answer, Entries everything a page
	// of it has: Page of them mean that there may be more.
	Title   string        `yaml:"title"`
	Items   string        `yaml:"items"`
	Entries string        `yaml:"entries"`
	Page    int           `yaml:"page"`
	Next    *FileLinkNext `yaml:"next"`
	// Item is the address of a file of the list: the names of the url and {item}.
	Item string `yaml:"item"`
}

// FileLinkNext is how the page after is asked for: the argument that takes what is at the path of this one.
type FileLinkNext struct {
	Arg  string `yaml:"arg"`
	From string `yaml:"from"`
}

// FileLinkRead is a call that reads a text and the paths of what the core takes of its answer.
type FileLinkRead struct {
	Function string         `yaml:"function"`
	Args     map[string]any `yaml:"args"`
	Text     string         `yaml:"text"`
	Title    string         `yaml:"title"`
	Version  string         `yaml:"version"`
	Encoding string         `yaml:"encoding"`
}

// SystemLink is FileLink checked.
type SystemLink struct {
	URL         string         `json:"url"`
	PlusIsSpace bool           `json:"plus_is_space,omitempty"`
	Root        bool           `json:"root,omitempty"`
	Except      []string       `json:"except,omitempty"`
	Function    string         `json:"function"`
	Args        map[string]any `json:"args,omitempty"`
	Text        string         `json:"text,omitempty"`
	Title       string         `json:"title,omitempty"`
	Version     string         `json:"version,omitempty"`
	Encoding    string         `json:"encoding,omitempty"`
	List        *LinkList      `json:"list,omitempty"`
}

// LinkList is what of FileLinkList is not a call.
type LinkList struct {
	Items   string `json:"items"`
	Entries string `json:"entries"`
	Page    int    `json:"page"`
	Arg     string `json:"arg,omitempty"`
	From    string `json:"from,omitempty"`
	Item    string `json:"item"`
}

// maxLinkURL bounds an address a person gives.
const maxLinkURL = 2048

// warnLinkBytes is the least answer of a system with links an apply says nothing of: a page of a wiki is long.
const warnLinkBytes = 1 << 20

var (
	// ErrLinkAddress is an address that is no plain address of a page: it is not read, whatever the system.
	ErrLinkAddress = errors.New("not an address of a page or a file")
	// ErrLinkSystem is an address of no system the installation knows.
	ErrLinkSystem = errors.New("the address is of no system known here")
	// ErrLinkKind is an address of a known system none of its templates takes.
	ErrLinkKind = errors.New("this kind of address is not read")
)

// linkVar is a part of a template: {x} one segment, {x+} one or more, {x*} any number.
var linkVar = regexp.MustCompile(`^\{([a-z][a-z0-9_]*)([+*]?)\}$`)

// linkPattern is a template taken apart.
type linkPattern struct {
	path  []string
	query map[string]string
}

func parseLink(raw string, root bool) (linkPattern, error) {
	p, q, _ := strings.Cut(raw, "?")
	if !strings.HasPrefix(p, "/") || strings.Contains(raw, "#") {
		return linkPattern{}, errors.New("a path from /, with {name} for a segment, {name+} for one or more and {name*} for any number")
	}
	out := linkPattern{path: strings.Split(strings.Trim(p, "/"), "/"), query: map[string]string{}}
	seen := map[string]bool{}
	name := func(part string) error {
		m := linkVar.FindStringSubmatch(part)
		if m == nil {
			if strings.ContainsAny(part, "{}") {
				return fmt.Errorf("%s: a name in braces is a whole segment", part)
			}
			return nil
		}
		if seen[m[1]] {
			return fmt.Errorf("{%s} is there twice", m[1])
		}
		seen[m[1]] = true
		return nil
	}
	for _, s := range out.path {
		if s == "" {
			return out, errors.New("an empty segment")
		}
		if err := name(s); err != nil {
			return out, err
		}
	}
	if !root && !slices.ContainsFunc(out.path, func(s string) bool { return linkVar.FindString(s) == "" }) {
		return out, errors.New("a template of names alone takes every address of the system: say root: true, and it is tried last")
	}
	if q != "" {
		for _, kv := range strings.Split(q, "&") {
			k, v, ok := strings.Cut(kv, "=")
			m := linkVar.FindStringSubmatch(v)
			if !ok || k == "" || m == nil || m[2] != "" {
				return out, fmt.Errorf("%s: a parameter is name={name}", kv)
			}
			if err := name(v); err != nil {
				return out, err
			}
			out.query[k] = m[1]
		}
	}
	return out, nil
}

// names are the names the template gives.
func (l linkPattern) names() []string {
	var out []string
	for _, s := range l.path {
		if m := linkVar.FindStringSubmatch(s); m != nil {
			out = append(out, m[1])
		}
	}
	for _, n := range l.query {
		out = append(out, n)
	}
	return out
}

// linkValue says whether a decoded part of an address may go into a call: it goes with the key of a person.
func linkValue(s string) bool {
	return s != "" && s != "." && s != ".." && utf8.ValidString(s) && !strings.ContainsAny(s, "/\\") &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// match takes the names of the template from the segments of an address; a name of many segments takes as few as
// it can, so the first separator of the template ends it.
func (l linkPattern) match(segs []string, query url.Values) (map[string]string, bool) {
	vars := map[string]string{}
	var walk func(p, s int) bool
	walk = func(p, s int) bool {
		if p == len(l.path) {
			return s == len(segs)
		}
		m := linkVar.FindStringSubmatch(l.path[p])
		switch {
		case m == nil:
			return s < len(segs) && segs[s] == l.path[p] && walk(p+1, s+1)
		case m[2] == "":
			if s < len(segs) && walk(p+1, s+1) {
				vars[m[1]] = segs[s]
				return true
			}
			return false
		}
		least := s
		if m[2] == "+" {
			least++
		}
		for end := least; end <= len(segs); end++ {
			if walk(p+1, end) {
				vars[m[1]] = strings.Join(segs[s:end], "/")
				return true
			}
		}
		return false
	}
	if !walk(0, 0) {
		return nil, false
	}
	for k, n := range l.query {
		v := query[k]
		if len(v) != 1 || !linkValue(v[0]) {
			return nil, false
		}
		vars[n] = v[0]
	}
	return vars, true
}

// LinkTarget is what an address a person gave leads to: the system, the address of it and the call that reads it.
type LinkTarget struct {
	System  *System
	Address string
	Link    SystemLink
	Args    json.RawMessage
	// Name is the last part of the address, for a text without a title.
	Name string
	// ItemURL is the address of a file of a list, with {item} for its path.
	ItemURL string
}

// FindLink finds what an address leads to among the systems. System is set with ErrLinkKind too.
func FindLink(systems []*System, raw string) (LinkTarget, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxLinkURL || !utf8.ValidString(raw) || u.Host == "" || u.User != nil || u.Opaque != "" {
		return LinkTarget{}, ErrLinkAddress
	}
	out, known := LinkTarget{}, false
	for _, y := range systems {
		if len(y.Links) == 0 {
			continue
		}
		for _, a := range y.Addresses {
			base, err := url.Parse(a)
			if err != nil || !sameHost(base, u) {
				continue
			}
			rest, ok := strings.CutPrefix(u.EscapedPath(), strings.TrimRight(base.EscapedPath(), "/"))
			if !ok || rest != "" && rest[0] != '/' {
				continue
			}
			known, out.System, out.Address = true, y, a
			for _, l := range lastRoots(y.Links) {
				segs, err := linkSegments(rest, l.PlusIsSpace)
				if err != nil {
					return LinkTarget{}, err
				}
				p, err := parseLink(l.URL, l.Root)
				if err != nil || slices.ContainsFunc(segs, func(s string) bool { return slices.Contains(l.Except, s) }) {
					continue
				}
				vars, ok := p.match(segs, u.Query())
				if !ok {
					continue
				}
				args, err := linkArgs(l.Args, vars)
				if err != nil {
					return LinkTarget{}, err
				}
				out.Link, out.Args = l, args
				if len(segs) > 0 {
					out.Name = segs[len(segs)-1]
				}
				if l.List != nil {
					if l.Title != "" {
						out.Name = strings.Trim(fillNames(l.Title, vars, false), "/ ")
					}
					out.ItemURL = a + fillNames(l.List.Item, vars, true)
				}
				return out, nil
			}
		}
	}
	if known {
		return out, ErrLinkKind
	}
	return out, ErrLinkSystem
}

// lastRoots are the links with those that take any address at the end.
func lastRoots(links []SystemLink) []SystemLink {
	out := slices.Clone(links)
	slices.SortStableFunc(out, func(a, b SystemLink) int {
		switch {
		case a.Root == b.Root:
			return 0
		case a.Root:
			return 1
		}
		return -1
	})
	return out
}

// itemName stands in the address of a file of a list for its path.
const itemName = "{item}"

// fillNames puts the names of an address into a text; escaped, a part of an address. {item} stays.
func fillNames(tmpl string, vars map[string]string, escaped bool) string {
	return templateRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		if m == itemName {
			return m
		}
		v := vars[m[1:len(m)-1]]
		if escaped {
			v = EscapePath(v)
		}
		return v
	})
}

// EscapePath is a path as it stands in an address, its slashes left.
func EscapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// sameHost says whether u is on the host of a, port and scheme with it: a key goes nowhere else.
func sameHost(a, u *url.URL) bool {
	port := func(x *url.URL) string {
		if p := x.Port(); p != "" {
			return p
		}
		if strings.EqualFold(x.Scheme, "http") {
			return "80"
		}
		return "443"
	}
	return strings.EqualFold(a.Scheme, u.Scheme) && strings.EqualFold(a.Hostname(), u.Hostname()) && port(a) == port(u)
}

// linkSegments are the decoded segments of a path, each decoded once.
func linkSegments(path string, plus bool) ([]string, error) {
	path = strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/")
	if path == "" {
		return nil, nil
	}
	segs := strings.Split(path, "/")
	for i, s := range segs {
		if plus {
			s = strings.ReplaceAll(s, "+", " ")
		}
		d, err := url.PathUnescape(s)
		if err != nil || !linkValue(d) {
			return nil, ErrLinkAddress
		}
		segs[i] = d
	}
	return segs, nil
}

// linkArgs puts the names of an address into the arguments of a call; one that got nothing is left out.
func linkArgs(tmpl map[string]any, vars map[string]string) (json.RawMessage, error) {
	out := map[string]any{}
	for k, v := range tmpl {
		s, ok := v.(string)
		if !ok {
			out[k] = v
			continue
		}
		filled := templateRe.ReplaceAllStringFunc(s, func(m string) string { return vars[m[1:len(m)-1]] })
		if filled != "" || s == "" {
			out[k] = filled
		}
	}
	return json.Marshal(out)
}

// LinkText is what a call of a link read.
type LinkText struct {
	Text, Title, Version string
}

var (
	// ErrLinkAnswer: the answer has no text where the file says it is, so nothing was read. Some servers say
	// that they have no such page in an answer like any other.
	ErrLinkAnswer = errors.New("the system gave no text at this address")
	// ErrLinkBinary: what is at the address is no text.
	ErrLinkBinary = errors.New("not a text")
)

// Take takes the text of an answer by the paths of the link.
func (l SystemLink) Take(answer json.RawMessage) (LinkText, error) {
	doc := AnswerOf(answer)
	str := func(path string) string {
		if path == "" {
			return ""
		}
		v, _ := eventmap.Select(doc, path)
		switch x := v.(type) {
		case string:
			return strings.TrimSpace(x)
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
		return ""
	}
	v, ok := eventmap.Select(doc, l.Text)
	text, isText := v.(string)
	if !ok || !isText {
		return LinkText{}, ErrLinkAnswer
	}
	switch strings.ToLower(str(l.Encoding)) {
	case "", "utf8", "utf-8", "text":
	case "base64":
		b, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, text))
		if err != nil {
			return LinkText{}, ErrLinkBinary
		}
		text = string(b)
	default:
		return LinkText{}, ErrLinkBinary
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) || strings.Count(text, "\ufffd") > 1+len(text)/200 {
		return LinkText{}, ErrLinkBinary
	}
	return LinkText{Text: text, Title: str(l.Title), Version: str(l.Version)}, nil
}

// LinkPage is a page of a list.
type LinkPage struct {
	Items []string
	// More: the page is full, so there may be another; Next is what the call for it takes, "" – nobody can tell.
	Entries int
	More    bool
	Next    string
}

// Take takes a page of a list of an answer.
func (l *LinkList) Take(answer json.RawMessage) LinkPage {
	doc := AnswerOf(answer)
	out := LinkPage{Entries: len(eventmap.SelectAll(doc, l.Entries))}
	for _, v := range eventmap.SelectAll(doc, l.Items) {
		if s, ok := v.(string); ok && s != "" && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			out.Items = append(out.Items, s)
		}
	}
	// some servers say that a full page is the last one: only a page that is not full is
	if out.More = out.Entries >= l.Page; out.More && l.From != "" {
		switch v, _ := eventmap.Select(doc, l.From); x := v.(type) {
		case string:
			out.Next = x
		case float64:
			out.Next = strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return out
}

// validateLinkList checks the list of a link.
func validateLinkList(at string, l FileLink, names []string, s *System, add func(string, string, ...any)) {
	r := *l.List
	paths := map[string]string{"items": r.Items, "entries": r.Entries}
	out := &LinkList{Items: r.Items, Entries: r.Entries, Page: r.Page, Item: r.Item}
	if r.Next != nil {
		if r.Next.Arg == "" {
			add(at+".next.arg", "name the argument")
		}
		paths["next.from"], out.Arg, out.From = r.Next.From, r.Next.Arg, r.Next.From
	}
	for f, v := range paths {
		if err := eventmap.CheckPath(v); err != nil {
			add(at+"."+f, "%v", err)
		}
	}
	if r.Page < 1 || r.Page > 1000 {
		add(at+".page", "how many entries a full page has, up to 1000")
	}
	if !strings.HasPrefix(r.Item, "/") || strings.Count(r.Item, itemName) != 1 {
		add(at+".item", "the address of a file of the list from /, with {item} for its path")
	}
	for f, v := range map[string]string{"item": strings.Replace(r.Item, itemName, "", 1), "title": r.Title} {
		for _, m := range templateRe.FindAllString(v, -1) {
			if !slices.Contains(names, m[1:len(m)-1]) {
				add(at+"."+f, "%s is not in the url", m)
			}
		}
	}
	s.Links = append(s.Links, SystemLink{URL: l.URL, PlusIsSpace: l.PlusIsSpace, Root: l.Root, Except: l.Except, Function: r.Function, Args: r.Args, Title: r.Title, List: out})
}

// validateLinks checks the links of a system of the file.
func validateLinks(p string, links []FileLink, s *System, add func(string, string, ...any)) {
	if len(links) == 0 {
		return
	}
	if !s.IsolatedKeys {
		add(p, "only with isolated_keys: true: every person reads with a key of their own")
	}
	if len(s.Addresses) == 0 {
		add(p, "say in addresses where the system is: a link is known by it")
	}
	for i, l := range links {
		at := fmt.Sprintf("%s[%d]", p, i)
		pat, err := parseLink(l.URL, l.Root)
		if err != nil {
			add(at+".url", "%v", err)
		}
		if (l.Read == nil) == (l.List == nil) {
			add(at, "say how it is read: read for a text or list for a folder")
			continue
		}
		how, function, args := ".read", "", map[string]any(nil)
		if l.Read != nil {
			function, args = l.Read.Function, l.Read.Args
		} else {
			how, function, args = ".list", l.List.Function, l.List.Args
		}
		if fn, ok := s.Functions[function]; !ok || fn.Effect != EffectRead || fn.Closed {
			add(at+how+".function", "%q is not an open function to read of the system", function)
		}
		names := pat.names()
		for k, v := range args {
			str, _ := v.(string)
			for _, m := range templateRe.FindAllString(str, -1) {
				if err == nil && !slices.Contains(names, m[1:len(m)-1]) {
					add(at+how+".args."+k, "%s is not in the url", m)
				}
			}
		}
		if l.List != nil {
			validateLinkList(at+how, l, names, s, add)
			continue
		}
		r := *l.Read
		if r.Text == "" {
			add(at+".read.text", "the path of the text in the answer")
		}
		for f, v := range map[string]string{"text": r.Text, "title": r.Title, "version": r.Version, "encoding": r.Encoding} {
			if v == "" {
				continue
			}
			if err := eventmap.CheckPath(v); err != nil {
				add(at+".read."+f, "%v", err)
			}
		}
		s.Links = append(s.Links, SystemLink{URL: l.URL, PlusIsSpace: l.PlusIsSpace, Root: l.Root, Except: l.Except, Function: r.Function, Args: r.Args,
			Text: r.Text, Title: r.Title, Version: r.Version, Encoding: r.Encoding})
	}
}

// LinkSystems are the systems of the organization with the slug whose links are read, by name.
func (s *Snapshot) LinkSystems(slug string) []*System {
	var out []*System
	for _, y := range s.Systems {
		if len(y.Links) > 0 && y.OpenTo(slug) {
			out = append(out, y)
		}
	}
	slices.SortFunc(out, func(a, b *System) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ReadsLinks says whether an agent of the installation may read links with the key of a person: one the file names,
// without a word of it the builder.
func (s *Snapshot) ReadsLinks(agent, builder string) bool {
	if s != nil && s.LinksFor != nil {
		return slices.Contains(s.LinksFor, agent)
	}
	return agent != "" && agent == builder
}

// LinkSecretPrefix starts the names of the keys people read links with in secret_values.
const LinkSecretPrefix = "me-"

// LinkSecretName is the name of a secret field of a revision of such a key.
func LinkSecretName(id string, rev int, field string) string {
	return LinkSecretPrefix + id + "-" + strconv.Itoa(rev) + "-" + strings.ReplaceAll(field, "_", "-")
}

// LinkSecretRef is the reference of the value.
func LinkSecretRef(id string, rev int, field string) (secret.Ref, error) {
	return secret.ParseRef(secret.BackendDB + ":" + LinkSecretName(id, rev, field))
}

func loadLinkRefs(ctx context.Context, q querier) ([]secret.Ref, error) {
	rows, err := q.Query(ctx, `SELECT id::text, key_rev, unnest(secrets) FROM account_systems`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secret.Ref
	for rows.Next() {
		var id, field string
		var rev int
		if err := rows.Scan(&id, &rev, &field); err != nil {
			return nil, err
		}
		if r, err := LinkSecretRef(id, rev, field); err == nil {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}
