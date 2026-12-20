package trial

import (
	"bytes"
	"encoding/json"
	"sort"
	"unicode/utf8"
)

// Bounds of a shape: what a model learns of an answer stays small and never carries a value.
const (
	// maxKey drops a key longer than this: a long key is data, not a name.
	maxKey = 64
	// maxProps bounds the keys of an object the shape names.
	maxProps = 64
	// maxDepth bounds the nesting the shape follows.
	maxDepth = 8
	// maxItems is how many elements of an array the shape reads.
	maxItems = 3
)

// Shape is the JSON Schema of an answer without its values: types, names of keys, items of arrays.
func Shape(raw json.RawMessage) (json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false
	}
	b, _ := json.Marshal(shapeOf(v, 0))
	return b, true
}

func shapeOf(v any, depth int) map[string]any {
	switch x := v.(type) {
	case nil:
		return map[string]any{"type": "null"}
	case bool:
		return map[string]any{"type": "boolean"}
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return map[string]any{"type": "integer"}
		}
		return map[string]any{"type": "number"}
	case string:
		return map[string]any{"type": "string"}
	case []any:
		out := map[string]any{"type": "array"}
		if depth >= maxDepth || len(x) == 0 {
			return out
		}
		var items []map[string]any
		seen := map[string]bool{}
		for _, el := range x[:min(len(x), maxItems)] {
			s := shapeOf(el, depth+1)
			k, _ := json.Marshal(s)
			if !seen[string(k)] {
				seen[string(k)] = true
				items = append(items, s)
			}
		}
		if len(items) == 1 {
			out["items"] = items[0]
		} else {
			out["items"] = map[string]any{"anyOf": items}
		}
		return out
	case map[string]any:
		out := map[string]any{"type": "object"}
		if depth >= maxDepth {
			return out
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			if utf8.RuneCountInString(k) <= maxKey {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		props := map[string]any{}
		for _, k := range keys[:min(len(keys), maxProps)] {
			props[k] = shapeOf(x[k], depth+1)
		}
		out["properties"] = props
		if len(keys) < len(x) || len(keys) > maxProps {
			out["x-charter-more-keys"] = true
		}
		return out
	}
	return map[string]any{}
}
