package draft

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// maxPairs bounds the table of a comparison: past it the changed middle counts as replaced whole.
const maxPairs = 4_000_000

// merge puts together the changes two sides made to one text, by lines. false – a person decides: the changes
// meet or stand side by side, the file is no text, or what comes out does not read as its format.
func merge(p, base, current, mine string) (string, bool) {
	own := ""
	if p == AgentFile {
		// the core numbers versions: the number is of current, unless the draft gave itself one
		was, err1 := Version(base)
		is, err2 := Version(mine)
		now, err3 := Version(current)
		if err1 != nil || err2 != nil || err3 != nil {
			return "", false
		}
		if is != was {
			own = is
		}
		var err error
		if base, err = SetVersion(base, now); err != nil {
			return "", false
		}
		if mine, err = SetVersion(mine, now); err != nil {
			return "", false
		}
	}
	for _, s := range []string{base, current, mine} {
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return "", false
		}
	}
	lines := strings.SplitAfter(base, "\n")
	a, b := hunks(lines, strings.SplitAfter(current, "\n")), hunks(lines, strings.SplitAfter(mine, "\n"))
	var out strings.Builder
	at := 0
	for len(a) > 0 || len(b) > 0 {
		var h hunk
		switch {
		case len(b) == 0 || len(a) > 0 && a[0].to < b[0].from:
			h, a = a[0], a[1:]
		case len(a) == 0 || b[0].to < a[0].from:
			h, b = b[0], b[1:]
		case a[0].from == b[0].from && a[0].to == b[0].to && slices.Equal(a[0].lines, b[0].lines):
			h, a, b = a[0], a[1:], b[1:]
		default:
			return "", false
		}
		out.WriteString(strings.Join(lines[at:h.from], "") + strings.Join(h.lines, ""))
		at = h.to
	}
	out.WriteString(strings.Join(lines[at:], ""))
	text := out.String()
	if own != "" {
		var err error
		if text, err = SetVersion(text, own); err != nil {
			return "", false
		}
	}
	return text, reads(p, text)
}

// reads says whether a file that has a format still reads as it: a key both sides added is there twice.
func reads(p, text string) bool {
	var v any
	switch path.Ext(p) {
	case ".json":
		// JSON is YAML too, and YAML refuses a key that is there twice
		return json.Valid([]byte(text)) && yaml.Unmarshal([]byte(text), &v) == nil
	case ".yml", ".yaml":
		return yaml.Unmarshal([]byte(text), &v) == nil
	}
	return true
}

// hunk is a change of a text: lines stand in the place of the lines from..to of the base.
type hunk struct {
	from, to int
	lines    []string
}

// hunks are the changes that turn a into b, by the longest common subsequence of lines.
func hunks(a, b []string) []hunk {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	x, y := a[head:len(a)-tail], b[head:len(b)-tail]
	if len(x) == 0 && len(y) == 0 {
		return nil
	}
	if len(x)*len(y) > maxPairs {
		return []hunk{{head, len(a) - tail, y}}
	}
	w := len(y) + 1
	common := make([]int32, (len(x)+1)*w)
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				common[i*w+j] = common[(i+1)*w+j+1] + 1
			} else {
				common[i*w+j] = max(common[(i+1)*w+j], common[i*w+j+1])
			}
		}
	}
	var out []hunk
	for i, j := 0, 0; i < len(x) || j < len(y); {
		if i < len(x) && j < len(y) && x[i] == y[j] {
			i, j = i+1, j+1
			continue
		}
		fromI, fromJ := i, j
		for (i < len(x) || j < len(y)) && (i == len(x) || j == len(y) || x[i] != y[j]) {
			if j == len(y) || i < len(x) && common[(i+1)*w+j] >= common[i*w+j+1] {
				i++
			} else {
				j++
			}
		}
		out = append(out, hunk{head + fromI, head + i, y[fromJ:j]})
	}
	return out
}
