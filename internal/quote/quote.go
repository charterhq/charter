// Package quote finds a quote of a result in what the model got in its run: the input, the knowledge
// and the answers of the functions it called. It knows no language and no markup of a system: the
// texts are decoded from JSON, HTML entities and tags are dropped, and letters and digits are compared
// without case and diacritics.
package quote

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Outcomes of a search.
const (
	Found        = ""             // the quote is in an allowed source
	OtherSource  = "other_source" // not in the allowed sources, but in another source of the run
	NotFound     = "not_found"    // in no source, the allowed ones are whole
	Unverifiable = "unverifiable" // empty after normalization, or an allowed source is cut and lacks it
)

// Source is a text the model got: the answer of a call (Tool and Args set), the input or the knowledge.
type Source struct {
	Tool string
	Args map[string]any
	Text string
	// Cut: the model got the text cut, the rest of it is unknown.
	Cut bool
	// Kind is "input", "knowledge" or "call".
	Kind string
}

// Filter says which sources a quote may come from. Empty allows every source.
type Filter []Allow

// Allow is one allowed source: a kind ("input", "knowledge"), or the calls of a tool, optionally only
// those whose argument Arg is one of Values.
type Allow struct {
	Kind   string
	Tool   string
	Arg    string
	Values []string
}

func (a Allow) match(s Source) bool {
	if a.Kind != "" {
		return s.Kind == a.Kind
	}
	if s.Kind != "call" || s.Tool != a.Tool {
		return false
	}
	if a.Arg == "" {
		return true
	}
	v, ok := s.Args[a.Arg]
	if !ok {
		return false
	}
	sv := scalar(v)
	for _, w := range a.Values {
		if sv == w {
			return true
		}
	}
	return false
}

func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		b, _ := json.Marshal(x)
		return string(b)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Find searches a quote in the sources: in the allowed ones first, then in the rest.
func Find(quote string, sources []Source, allowed Filter) string {
	q := Normalize(quote)
	if q == "" {
		return Unverifiable
	}
	cutAllowed := false
	for _, s := range sources {
		if !allowed.allows(s) {
			continue
		}
		if strings.Contains(normalizeSource(s), q) {
			return Found
		}
		cutAllowed = cutAllowed || s.Cut
	}
	for _, s := range sources {
		if !allowed.allows(s) && strings.Contains(normalizeSource(s), q) {
			return OtherSource
		}
	}
	if cutAllowed {
		return Unverifiable
	}
	return NotFound
}

func (f Filter) allows(s Source) bool {
	if len(f) == 0 {
		return true
	}
	for _, a := range f {
		if a.match(s) {
			return true
		}
	}
	return false
}

func normalizeSource(s Source) string { return Normalize(Text(s.Text)) }

// cutMark is what the tools port appends to an answer it cuts.
var cutMark = regexp.MustCompile(`\n\[cut: \d+ of \d+ bytes(; full: (s\d+|not kept))?\]$`)

// Text is the text of an answer: the string values of its JSON, those of JSON inside a string too, or
// the answer as it is when it is not JSON. A cut answer – a JSON string with the start of the JSON and
// the cut mark – gives the strings up to the cut.
func Text(answer string) string {
	var b strings.Builder
	collect(answer, &b, 0)
	return b.String()
}

func collect(text string, b *strings.Builder, depth int) {
	t := strings.TrimSpace(text)
	if depth > 4 || t == "" {
		b.WriteString(text + "\n")
		return
	}
	var v any
	if (t[0] == '{' || t[0] == '[' || t[0] == '"') && json.Unmarshal([]byte(t), &v) == nil {
		walk(v, b, depth)
		return
	}
	if t[0] == '{' || t[0] == '[' {
		// JSON cut short: the strings that made it
		for _, s := range strings_(t) {
			collect(s, b, depth+1)
		}
		return
	}
	b.WriteString(text + "\n")
}

func walk(v any, b *strings.Builder, depth int) {
	switch x := v.(type) {
	case string:
		collect(cutMark.ReplaceAllString(x, ""), b, depth+1)
	case map[string]any:
		for _, e := range x {
			walk(e, b, depth)
		}
	case []any:
		for _, e := range x {
			walk(e, b, depth)
		}
	}
}

// strings_ scans the string literals of JSON that may be cut anywhere; an unfinished last string counts.
func strings_(t string) []string {
	var out []string
	for i := 0; i < len(t); i++ {
		if t[i] != '"' {
			continue
		}
		j := i + 1
		for j < len(t) && t[j] != '"' {
			if t[j] == '\\' {
				j++
			}
			j++
		}
		end := j
		if end > len(t) {
			end = len(t)
		}
		lit := t[i:end]
		var s string
		if json.Unmarshal([]byte(lit+`"`), &s) != nil {
			s = strings.ReplaceAll(lit[1:], `\n`, "\n")
		}
		out = append(out, s)
		i = j
	}
	return out
}

var tags = regexp.MustCompile(`<[^<>]*>`)

// Normalize leaves letters and digits, lower-case and without diacritics, separated by single spaces.
func Normalize(s string) string {
	s = html.UnescapeString(s)
	s = tags.ReplaceAllString(s, " ")
	s = norm.NFKC.String(s)
	var b strings.Builder
	space := true
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		default:
			if !space {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(norm.NFC.String(b.String()))
}
