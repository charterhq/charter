package draft

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// ErrUnsupported means a file writes the place in a way the core does not change: it would have to
// write the file anew and lose what people wrote around it.
var ErrUnsupported = errors.New("the file is written in a way the core does not change")

// Line is a changed place of a file: its number in the new content, how it was and how it is. Before is
// nil for a place that was not there; After has several lines when the block around it was not there either.
type Line struct {
	Line   int     `json:"line"`
	Before *string `json:"before"`
	After  string  `json:"after"`
}

// SetField writes a string into a YAML file at the path of keys and leaves every other byte as it is. A
// key that is not there is added as a line right after the key it belongs to, or first in a block written
// in one line. An alias, an anchor and a value in several lines are ErrUnsupported. The same value again
// changes nothing: the line is nil.
func SetField(content string, keys []string, value string) (string, *Line, error) {
	if len(keys) == 0 {
		return "", nil, errors.New("no field is named")
	}
	was, root, err := decode(content)
	if err != nil {
		return "", nil, err
	}
	unsupported := fmt.Errorf("%s: %w", strings.Join(keys, "."), ErrUnsupported)
	lines := strings.SplitAfter(content, "\n")

	// down to the deepest key that is there
	n, depth := root, 0
	var owner *yaml.Node // the key n belongs to
	for depth < len(keys) {
		if n.Kind != yaml.MappingNode || n.Anchor != "" {
			break
		}
		k, v := child(n, keys[depth])
		if k == nil {
			break
		}
		owner, n, depth = k, v, depth+1
	}

	var out string
	var line Line
	if depth == len(keys) {
		if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && n.Value == value {
			return content, nil, nil
		}
		if out, err = replaceScalar(lines, n, value); err != nil {
			return "", nil, unsupported
		}
		before := trimEnd(lines[n.Line-1])
		line = Line{Line: n.Line, Before: &before, After: trimEnd(strings.SplitAfter(out, "\n")[n.Line-1])}
	} else if n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle != 0 && n.Anchor == "" {
		// a block in one line: the key comes first in it
		at := offset(lines[n.Line-1], n.Column)
		was := lines[n.Line-1]
		if at >= len(was) || was[at] != '{' {
			return "", nil, unsupported
		}
		added := plain(value)
		for i := len(keys) - 1; i >= depth; i-- {
			added = keys[i] + ": " + added
			if i > depth {
				added = "{" + added + "}"
			}
		}
		if len(n.Content) > 0 {
			added += ", "
		}
		lines[n.Line-1] = was[:at+1] + added + was[at+1:]
		out = strings.Join(lines, "")
		before := trimEnd(was)
		line = Line{Line: n.Line, Before: &before, After: trimEnd(lines[n.Line-1])}
	} else {
		if owner == nil || n.Anchor != "" {
			return "", nil, unsupported
		}
		var indent string
		switch {
		case n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle == 0 && len(n.Content) > 0 && n.Line > owner.Line:
			indent = strings.Repeat(" ", n.Content[0].Column-1)
		case n.Kind == yaml.ScalarNode && n.Tag == "!!null" && n.Value == "": // "channels:" and nothing after it
			indent = strings.Repeat(" ", owner.Column+1)
		default:
			return "", nil, unsupported
		}
		at := owner.Line // the new lines go after this one
		end := "\n"
		if strings.HasSuffix(lines[at-1], "\r\n") {
			end = "\r\n"
		}
		var added []string
		for i, k := range keys[depth:] {
			l := indent + strings.Repeat("  ", i) + k + ":"
			if depth+i == len(keys)-1 {
				l += " " + plain(value)
			}
			added = append(added, l)
		}
		head := strings.Join(lines[:at], "")
		if !strings.HasSuffix(head, "\n") {
			head += end
		}
		out = head + strings.Join(added, end) + end + strings.Join(lines[at:], "")
		line = Line{Line: at + 1, After: strings.Join(added, "\n")}
	}

	// the new content reads as the old one with this field alone changed, or the edit is not made
	is, _, err := decode(out)
	if err != nil || !put(was, keys, value) || !reflect.DeepEqual(was, is) {
		return "", nil, unsupported
	}
	return out, &line, nil
}

// decode reads a file of one YAML document as values and as nodes.
func decode(content string) (map[string]any, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("the file is not a mapping")
	}
	values := map[string]any{}
	if err := doc.Decode(&values); err != nil {
		return nil, nil, err
	}
	return values, doc.Content[0], nil
}

func child(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// put sets the field in the values; false when something other than a mapping is on the way.
func put(m map[string]any, keys []string, value string) bool {
	for _, k := range keys[:len(keys)-1] {
		if m[k] == nil {
			m[k] = map[string]any{}
		}
		next, ok := m[k].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	m[keys[len(keys)-1]] = value
	return true
}

// replaceScalar writes the value in the place of a scalar of one line, in the quotes it had.
func replaceScalar(lines []string, n *yaml.Node, value string) (string, error) {
	if n.Kind != yaml.ScalarNode || n.Anchor != "" || n.Style&(yaml.LiteralStyle|yaml.FoldedStyle|yaml.TaggedStyle) != 0 ||
		n.Line < 1 || n.Line > len(lines) {
		return "", ErrUnsupported
	}
	line := lines[n.Line-1]
	at := offset(line, n.Column)
	was, now := n.Value, plain(value)
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		was, now = `"`+n.Value+`"`, quoted(value)
	case n.Style&yaml.SingleQuotedStyle != 0:
		was, now = `'`+strings.ReplaceAll(n.Value, `'`, `''`)+`'`, `'`+strings.ReplaceAll(value, `'`, `''`)+`'`
	}
	if was == "" || !strings.HasPrefix(line[at:], was) {
		return "", ErrUnsupported
	}
	out := append([]string{}, lines...)
	out[n.Line-1] = line[:at] + now + line[at+len(was):]
	return strings.Join(out, ""), nil
}

// offset is where a column of YAML starts in a line: a column counts characters, not bytes.
func offset(line string, column int) int {
	at := 0
	for col := 1; at < len(line) && col < column; col++ {
		_, size := utf8.DecodeRuneInString(line[at:])
		at += size
	}
	return at
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]*$`)

// plain is the value as YAML reads it back as the same string: bare when it can be.
func plain(v string) string {
	var back any
	if plainWord.MatchString(v) && yaml.Unmarshal([]byte(v), &back) == nil && back == v {
		return v
	}
	return quoted(v)
}

func quoted(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(v) + `"`
}

func trimEnd(s string) string { return strings.TrimRight(s, "\r\n") }
