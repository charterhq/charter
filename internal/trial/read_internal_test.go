package trial

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/gather"
)

// Records kept by their ids are told as a list, by the path gather takes; an object of fields stays an object.
func TestListsByID(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		want   []List
		never  string
	}{
		"the record repeats its id": {`{"order":["ab"],"posts":{"ab":{"id":"ab","files":[{"name":"x"}]}}}`, []List{{"$.order[*]", 1}, {"$.posts[*]", 1}}, `"ab"`},
		"a number for an id":        {`{"rows":{"17":{"id":17}}}`, []List{{"$.rows[*]", 1}}, `"17"`},
		"ids of digits":             {`{"rows":{"r-1":{"t":"a"},"r-2":{"t":"b"}}}`, []List{{"$.rows[*]", 2}}, `"r-1"`},
		"at the top":                {`{"2026-01-01":{"n":1},"2026-01-02":{"n":2}}`, []List{{"$[*]", 2}}, "2026"},
		"fields of a record":        {`{"issue":{"author":{"id":"u1","name":"kim"},"assignee":{"id":"u2","name":"lee"}}}`, nil, ""},
		"one field with a digit":    {`{"line1":{"text":"a"}}`, nil, ""},
		"nothing in it":             {`{"posts":{}}`, nil, ""},
	} {
		doc, err := gather.Document(json.RawMessage(tc.answer))
		if err != nil {
			t.Fatal(err)
		}
		doc = byID(doc, 0)
		if got := lists(doc, "$", 0); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
		b, _ := json.Marshal(doc)
		shape, ok := Shape(b)
		if !ok || tc.never != "" && strings.Contains(string(shape), tc.never) {
			t.Errorf("%s: the shape has an id: %s", name, shape)
		}
	}
}
