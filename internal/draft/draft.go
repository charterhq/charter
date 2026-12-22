// Package draft holds the rules of a draft of a published agent: the draft keeps only the files that
// changed, the base – the version it was opened from – keeps the rest. The package puts the two
// together, says what differs, carries the changes over to a newer version and numbers the next one.
// It knows no database, no object and no builder.
package draft

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// AgentFile is the file of a package that holds its version.
const AgentFile = "agent.yml"

// File is a file of a package. Among the changes of a draft it is the whole new content of the path, or
// Deleted. Content is the bytes of the file, not always text.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Deleted bool   `json:"deleted,omitempty"`
	// Base: the file is the one of the base, byte for byte.
	Base bool `json:"-"`
}

// Clean is the path as a package names it; an error for one that leads out of the package.
func Clean(p string) (string, error) {
	name := path.Clean(strings.TrimPrefix(p, "./"))
	if !fs.ValidPath(name) || name == "." {
		return "", fmt.Errorf("bad path %q", p)
	}
	return name, nil
}

func index(files []File) (map[string]File, error) {
	out := make(map[string]File, len(files))
	for _, f := range files {
		name, err := Clean(f.Path)
		if err != nil {
			return nil, err
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("%s is there twice", name)
		}
		f.Path = name
		out[name] = f
	}
	return out, nil
}

func sorted(m map[string]File) []File {
	out := make([]File, 0, len(m))
	for _, f := range m {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Merge is the whole package: the files of the base with the changes over them, by path.
func Merge(base, changes []File) ([]File, error) {
	out, err := index(base)
	if err != nil {
		return nil, err
	}
	ch, err := index(changes)
	if err != nil {
		return nil, err
	}
	for p, f := range out {
		f.Base = true
		out[p] = f
	}
	for p, f := range ch {
		if f.Deleted {
			delete(out, p)
			continue
		}
		b, had := out[p]
		out[p] = File{Path: p, Content: f.Content, Base: had && b.Content == f.Content}
	}
	return sorted(out), nil
}

// Statuses of a changed file.
const (
	Added    = "A"
	Modified = "M"
	Deleted  = "D"
)

// Change is a path the draft changes.
type Change struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// Diff says what the changes do to the base; a change that leaves a file as it is says nothing.
func Diff(base, changes []File) ([]Change, error) {
	b, err := index(base)
	if err != nil {
		return nil, err
	}
	ch, err := index(changes)
	if err != nil {
		return nil, err
	}
	out := []Change{}
	for _, f := range sorted(ch) {
		was, had := b[f.Path]
		switch {
		case f.Deleted && had:
			out = append(out, Change{f.Path, Deleted})
		case f.Deleted || had && was.Content == f.Content:
		case had:
			out = append(out, Change{f.Path, Modified})
		default:
			out = append(out, Change{f.Path, Added})
		}
	}
	return out, nil
}

// Changes are what turns base into files: the changes of a draft that kept the whole package.
func Changes(base, files []File) ([]File, error) {
	b, err := index(base)
	if err != nil {
		return nil, err
	}
	now, err := index(files)
	if err != nil {
		return nil, err
	}
	out := map[string]File{}
	for p, f := range now {
		if was, had := b[p]; !had || !same(p, was.Content, f.Content) {
			out[p] = File{Path: p, Content: f.Content}
		}
	}
	for p := range b {
		if _, had := now[p]; !had {
			out[p] = File{Path: p, Deleted: true}
		}
	}
	return sorted(out), nil
}

// Rebase carries the changes made on base over to current. A file only the draft changed stays; one only
// current changed is current's; the same change on both sides goes. The paths both changed otherwise are
// conflicts: their changes stay and a person or the agent that writes them decides. The number of the
// version alone is no change of agent.yml: the core numbers versions itself.
func Rebase(base, current, changes []File) (kept []File, conflicts []string, err error) {
	b, err := index(base)
	if err != nil {
		return nil, nil, err
	}
	c, err := index(current)
	if err != nil {
		return nil, nil, err
	}
	ch, err := index(changes)
	if err != nil {
		return nil, nil, err
	}
	kept, conflicts = []File{}, []string{}
	for _, f := range sorted(ch) {
		was, hadB := b[f.Path]
		now, hadC := c[f.Path]
		if f.Deleted && !hadC || !f.Deleted && hadC && same(f.Path, now.Content, f.Content) {
			continue // current is there already
		}
		kept = append(kept, f)
		if hadB != hadC || hadB && !same(f.Path, was.Content, now.Content) {
			conflicts = append(conflicts, f.Path)
		}
	}
	return kept, conflicts, nil
}

// same says whether two contents of a path are the same file but for the number of the version.
func same(p, a, b string) bool {
	if a == b || p != AgentFile {
		return a == b
	}
	x, err := SetVersion(a, "0.0.0")
	if err != nil {
		return false
	}
	y, err := SetVersion(b, "0.0.0")
	return err == nil && x == y
}

// Edit replaces old in the content with new. old is there exactly once: an edit that could land in two
// places, or in none, is refused and the content stays.
func Edit(content, old, replacement string) (string, error) {
	if old == "" {
		return "", errors.New("old is empty")
	}
	// overlapping places count too: "aa" is in "aaa" twice
	first := strings.Index(content, old)
	switch {
	case first < 0:
		return "", errors.New("old is not in the file: read the file and take the text as it is there")
	case strings.Contains(content[first+1:], old):
		return "", errors.New("old is in the file more than once: take more of the text around it")
	case old == replacement:
		return "", errors.New("new is the same as old")
	}
	return content[:first] + replacement + content[first+len(old):], nil
}

// versionNode finds the scalar metadata.version of an agent.yml.
func versionNode(content string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", AgentFile, err)
	}
	n := &doc
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	for _, key := range []string{"metadata", "version"} {
		var next *yaml.Node
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == key {
					next = n.Content[i+1]
				}
			}
		}
		if next == nil {
			return nil, fmt.Errorf("%s: no metadata.version", AgentFile)
		}
		n = next
	}
	if n.Kind != yaml.ScalarNode || n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return nil, fmt.Errorf("%s: metadata.version is not a plain value", AgentFile)
	}
	return n, nil
}

// Version is metadata.version of an agent.yml.
func Version(content string) (string, error) {
	n, err := versionNode(content)
	if err != nil {
		return "", err
	}
	return n.Value, nil
}

// SetVersion writes the number of the version into an agent.yml in its place: nothing else of the file
// moves, not a comment nor a space.
func SetVersion(content, version string) (string, error) {
	n, err := versionNode(content)
	if err != nil {
		return "", err
	}
	lines := strings.SplitAfter(content, "\n")
	if n.Line < 1 || n.Line > len(lines) {
		return "", fmt.Errorf("%s: metadata.version is out of place", AgentFile)
	}
	line := lines[n.Line-1]
	// the column counts characters, the value may come after ones of several bytes
	at := 0
	for i, col := 0, 1; i < len(line) && col < n.Column; col++ {
		_, size := firstRune(line[i:])
		i += size
		at = i
	}
	quote := ""
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		quote = `"`
	case n.Style&yaml.SingleQuotedStyle != 0:
		quote = `'`
	}
	was := quote + n.Value + quote
	if !strings.HasPrefix(line[at:], was) {
		return "", fmt.Errorf("%s: metadata.version is written in a way the core does not change", AgentFile)
	}
	lines[n.Line-1] = line[:at] + quote + version + quote + line[at+len(was):]
	out := strings.Join(lines, "")
	if v, err := Version(out); err != nil || v != version {
		return "", fmt.Errorf("%s: metadata.version is written in a way the core does not change", AgentFile)
	}
	return out, nil
}

func firstRune(s string) (rune, int) {
	for i, r := range s {
		if i == 0 {
			n := len(string(r))
			if n > len(s) {
				n = 1
			}
			return r, n
		}
	}
	return 0, 1
}

// NextVersion numbers what a draft publishes: the number the draft gives itself when it is above every
// version the agent has, else the first patch above them all. So the number is always free.
func NextVersion(own string, taken []string) (string, error) {
	var top number
	for _, t := range taken {
		n, err := parse(t)
		if err != nil {
			return "", err
		}
		if n.after(top) {
			top = n
		}
	}
	if n, err := parse(own); err == nil && n.after(top) {
		return own, nil
	}
	if top.pre == "" {
		top.patch++
	}
	return fmt.Sprintf("%d.%d.%d", top.major, top.minor, top.patch), nil
}

// number is a semantic version; build metadata is not kept, it orders nothing.
type number struct {
	major, minor, patch int
	pre                 string
}

func parse(v string) (number, error) {
	bad := fmt.Errorf("%q is not a version", v)
	core, _, _ := strings.Cut(v, "+")
	core, pre, hasPre := strings.Cut(core, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 || hasPre && pre == "" {
		return number{}, bad
	}
	var ns [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return number{}, bad
		}
		ns[i] = n
	}
	return number{ns[0], ns[1], ns[2], pre}, nil
}

func (a number) after(b number) bool {
	for _, d := range []int{a.major - b.major, a.minor - b.minor, a.patch - b.patch} {
		if d != 0 {
			return d > 0
		}
	}
	switch {
	case a.pre == b.pre || b.pre == "":
		return false
	case a.pre == "":
		return true // the release comes after its candidates
	}
	return preAfter(a.pre, b.pre)
}

func preAfter(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		if x[i] == y[i] {
			continue
		}
		n, errN := strconv.Atoi(x[i])
		m, errM := strconv.Atoi(y[i])
		switch {
		case errN == nil && errM == nil:
			return n > m
		case errN == nil || errM == nil:
			return errM == nil // letters come after numbers
		}
		return x[i] > y[i]
	}
	return len(x) > len(y)
}
