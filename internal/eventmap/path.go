package eventmap

import (
	"errors"
	"fmt"

	"github.com/theory/jsonpath"
)

// parse reads a path of RFC 9535 and refuses what would make the work grow faster than the body: a
// descent (..), a filter inside a filter, the root inside a filter and lists of selectors, which visit
// a node more than once at every step. What is left visits a node a bounded number of times.
func parse(s string) (*jsonpath.Path, error) {
	if s == "" {
		return nil, errors.New("path is required")
	}
	if len(s) > maxPath {
		return nil, fmt.Errorf("path is longer than %d characters", maxPath)
	}
	p, err := jsonpath.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("path %s: %w", s, err)
	}
	// the canonical form: names are quoted, so what is outside of quotes is syntax
	if why := refused(p.String()); why != "" {
		return nil, fmt.Errorf("path %s: %s", s, why)
	}
	return p, nil
}

// CheckPath says what is wrong with a path; nil – it can be used.
func CheckPath(s string) error {
	_, err := parse(s)
	return err
}

// Select is the one value of a path in a document of encoding/json; false when there is none or more.
func Select(doc any, path string) (any, bool) {
	p, err := parse(path)
	if err != nil {
		return nil, false
	}
	found := p.Select(doc)
	if len(found) != 1 || found[0] == nil {
		return nil, false
	}
	return found[0], true
}

func refused(canonical string) string {
	depth := 0
	var quote byte
	for i := 0; i < len(canonical); i++ {
		c := canonical[i]
		if quote != 0 {
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[':
			depth++
		case ']':
			depth--
		case '?':
			if depth > 1 {
				return "a filter inside a filter is not supported"
			}
		case '$':
			if i > 0 {
				return "$ inside a filter is not supported"
			}
		case ',':
			return "a list of selectors or arguments is not supported"
		case '.':
			if i+1 < len(canonical) && canonical[i+1] == '.' {
				return ".. is not supported, write the whole path"
			}
		}
	}
	return ""
}

// SelectAll is every value of a path in a document of encoding/json, in order.
func SelectAll(doc any, path string) []any {
	p, err := parse(path)
	if err != nil {
		return nil
	}
	return p.Select(doc)
}
