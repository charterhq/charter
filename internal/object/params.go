package object

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/template"
)

// ParamsData is what the parameters template of a transition sees: the object on the revision the
// person confirms, never text a model wrote. Team, agent name and paths come from attrs.
type ParamsData struct {
	ID        string         `json:"id"`
	Key       string         `json:"key"`
	Title     string         `json:"title"`
	Rev       int64          `json:"rev"`
	Attrs     map[string]any `json:"attrs"`
	State     map[string]any `json:"state"`
	From      string         `json:"from"`
	To        string         `json:"to"`
	Initiator string         `json:"initiator"`
	// Ran is, for checks, the revision each scenario started over the object left with its last
	// successful run; a scenario that never ran is missing.
	Ran map[string]int64 `json:"ran"`
	// Stale is, for checks and views, the scenarios over the object that ran before a person or a
	// conversation changed a field they read.
	Stale map[string]bool `json:"stale"`
	// Base is, for checks and views, the agent and the version a draft of a published agent changes; nil for
	// an object that is the draft of none.
	Base any `json:"base,omitempty"`
	// Catalog is what the installation can run (run.Catalog), for checks and views; nil for parameters.
	Catalog any `json:"catalog,omitempty"`
}

// ParseParams parses a parameters template. A missing key is an error: a parameter must not
// silently become empty.
func ParseParams(name, text string) (*template.Template, error) {
	return template.New(name).Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
		"lower": strings.ToLower,
	}).Parse(text)
}

// Params renders the action's parameters: one JSON object.
func Params(name, text string, d ParamsData) (json.RawMessage, error) {
	t, err := ParseParams(name, text)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, data); err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := json.Unmarshal(out.Bytes(), &obj); err != nil {
		return nil, fmt.Errorf("parameters are not a JSON object: %w", err)
	}
	if obj == nil {
		return nil, errors.New("parameters are not a JSON object")
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes())), nil
}
