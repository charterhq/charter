package draft

import "testing"

func TestWithoutArguments(t *testing.T) {
	for _, c := range []struct{ schema, want string }{
		{`{"properties": {"label": {"type":"object","required":["issue_key","label"],"properties":{"issue_key":{"type":"string"},"label":{"type":"string"}}}, "z": {}, "a": {}}}`,
			`{"properties": {"label": {"type":"object","required":["label"],"properties":{"label":{"type":"string"}}}, "z": {}, "a": {}}}`},
		{`{"properties":{"label":{"properties":{"label":{} , "issue_key" : {"enum":["a,b"]} },"required":["issue_key"]}}}`, `{"properties":{"label":{"properties":{"label":{} },"required":[]}}}`},
		{`{"properties":{"label":{"properties":{"a":{},"issue_key":{},"b":{}}}}}`, `{"properties":{"label":{"properties":{"a":{},"b":{}}}}}`},
		// nothing to take, or a shape the core does not touch
		{`{"properties":{"label":{"$ref":"#/$defs/x"}}}`, `{"properties":{"label":{"$ref":"#/$defs/x"}}}`},
		{`{"properties":{"other":{"properties":{"issue_key":{}}}}}`, `{"properties":{"other":{"properties":{"issue_key":{}}}}}`},
		{`{"type":"object"}`, `{"type":"object"}`},
	} {
		if got := WithoutArguments(c.schema, "label", []string{"issue_key"}); got != c.want {
			t.Errorf("%s\ngives %s\nwant  %s", c.schema, got, c.want)
		}
	}
}
