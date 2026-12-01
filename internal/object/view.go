package object

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"text/template"
)

var sentenceEnd = regexp.MustCompile(`([.!?;])\s+|\n+`)

// ParseView parses the template of a view. Unlike parameters, a view draws a partial state: a missing
// key renders as nothing, and "with" or "if" choose what an empty field shows.
func ParseView(name, text string) (*template.Template, error) {
	return template.New(name).Option("missingkey=zero").Funcs(template.FuncMap{
		"json": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
		"lower": strings.ToLower,
		// has says whether a list holds a value: has .catalog.models.classes "fast".
		"has": func(list any, v any) bool {
			xs, _ := list.([]any)
			for _, x := range xs {
				if x == v {
					return true
				}
			}
			return false
		},
		// lines splits a text into its non-empty lines, trimmed.
		"lines": func(v any) []string {
			s, _ := v.(string)
			var out []string
			for _, l := range strings.Split(s, "\n") {
				if l = strings.TrimSpace(l); l != "" {
					out = append(out, l)
				}
			}
			return out
		},
		// sentences splits a text into sentences, without list marks and the final period.
		"sentences": func(v any) []string {
			s, _ := v.(string)
			var out []string
			for _, p := range strings.Split(sentenceEnd.ReplaceAllString(s, "$1\x00"), "\x00") {
				p = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(p), "-•"))
				if p = strings.TrimRight(strings.TrimSpace(p), ".;"); p != "" {
					out = append(out, p)
				}
			}
			return out
		},
	}).Parse(text)
}

// RenderView renders a view over the object.
func RenderView(name, text string, d ParamsData) (string, error) {
	t, err := ParseView(name, text)
	if err != nil {
		return "", err
	}
	if d.Attrs == nil {
		d.Attrs = map[string]any{}
	}
	if d.State == nil {
		d.State = map[string]any{}
	}
	if d.Ran == nil {
		d.Ran = map[string]int64{}
	}
	if d.Stale == nil {
		d.Stale = map[string]bool{}
	}
	var data map[string]any
	b, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return "", err
	}
	return strings.ReplaceAll(out.String(), "<no value>", ""), nil
}
