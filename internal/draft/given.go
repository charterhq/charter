package draft

import (
	"encoding/json"
	"slices"
	"strings"
)

// WithoutArguments is the schema of a result without the arguments the core gives to a change itself: the model is not
// asked for what it cannot know. input is the property with the arguments. Every other byte stays, for the order of the
// properties is the order a model writes them in; a schema of another shape comes back as it is.
func WithoutArguments(schema, input string, args []string) string {
	was := schema
	inside := func() (int, bool) {
		at, _, ok := member(schema, 0, "properties")
		if !ok || schema[at] != '{' {
			return 0, false
		}
		at, _, ok = member(schema, at, input)
		return at, ok && schema[at] == '{'
	}
	for _, arg := range args {
		at, ok := inside()
		if !ok {
			return was
		}
		if props, _, ok := member(schema, at, "properties"); ok && schema[props] == '{' {
			schema = withoutMember(schema, props, arg)
		}
		if from, to, ok := member(schema, at, "required"); ok {
			var names []string
			if json.Unmarshal([]byte(schema[from:to]), &names) != nil {
				return was
			}
			if slices.Contains(names, arg) {
				left, _ := json.Marshal(slices.DeleteFunc(names, func(n string) bool { return n == arg }))
				schema = schema[:from] + string(left) + schema[to:]
			}
		}
	}
	if !json.Valid([]byte(schema)) {
		return was
	}
	return schema
}

// withoutMember takes a key with its value out of the object that starts at from.
func withoutMember(content string, from int, key string) string {
	d := json.NewDecoder(strings.NewReader(content[from:]))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return content
	}
	before := from + int(d.InputOffset()) // the end of the member before, or of the brace
	for first := true; d.More(); first = false {
		k, err := d.Token()
		if err != nil {
			return content
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return content
		}
		end := from + int(d.InputOffset())
		if k != key {
			before = end
			continue
		}
		if first {
			rest := strings.TrimLeft(content[end:], " \t\r\n")
			if strings.HasPrefix(rest, ",") {
				end = len(content) - len(rest) + 1
			}
		}
		return content[:before] + content[end:]
	}
	return content
}
