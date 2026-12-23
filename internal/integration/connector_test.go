package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/connectors"
)

func connectorProblems(t *testing.T, text string) (*Desired, []string) {
	t.Helper()
	var f File
	if err := yaml.Unmarshal([]byte("systems:\n"+text), &f); err != nil {
		t.Fatal(err)
	}
	var out []string
	d := &Desired{}
	validateSystems(&f, d, 9*time.Minute, func(at, format string, a ...any) { out = append(out, at+": "+fmt.Sprintf(format, a...)) })
	return d, out
}

// Every connector of the library makes a system in every variant with every function, and a function comes only
// when the file of the installation names it.
func TestLibrary(t *testing.T) {
	for _, name := range connectors.Names() {
		raw, _ := connectors.File(name)
		var c fileConnector
		if err := yaml.Unmarshal(raw, &c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		variants := []string{""}
		if len(c.Variants) > 0 {
			variants = nil
			for v := range c.Variants {
				variants = append(variants, v)
			}
		}
		for _, v := range variants {
			text := "  - name: it\n    connector: " + name + "\n    own_address: true\n    auto: true\n"
			if v != "" {
				text += "    variant: " + v + "\n"
			}
			text += "    functions:\n"
			for n := range c.Functions {
				text += "      " + n + ": {}\n"
			}
			d, bad := connectorProblems(t, text)
			if len(bad) > 0 {
				t.Errorf("%s %s:\n%s", name, v, strings.Join(bad, "\n"))
				continue
			}
			y := d.Systems[0]
			for n, f := range y.Functions {
				if f.Request == nil || f.Description == "" || len(f.Schema) == 0 {
					t.Errorf("%s %s %s: %+v", name, v, n, f)
				}
			}
			if !y.IsolatedKeys || y.Title == "" || len(y.Auth.Fields) == 0 {
				t.Errorf("%s %s: %+v", name, v, y)
			}
		}
	}
	d, bad := connectorProblems(t, `  - name: jira
    connector: jira
    variant: cloud
    addresses: ["https://acme.example.com"]
    functions:
      get_issue: {}
      assign_issue: {title: "Set who takes it"}
      create_issue: {allowed: false, reason: "people create issues"}
`)
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	y := d.Systems[0]
	if len(y.Functions) != 4 || y.Functions["assign_issue"].Title != "Set who takes it" || !y.Functions["assign_issue"].Undo || !y.Functions["create_issue"].Closed || y.Functions["whoami"].Request == nil {
		t.Errorf("%+v", y.Functions)
	}
	if h, err := y.Headers("", map[string]string{"email": "jane@example.com", "key": "token-0123456789"}); err != nil || h["Authorization"] != "Basic amFuZUBleGFtcGxlLmNvbTp0b2tlbi0wMTIzNDU2Nzg5" {
		t.Errorf("%v %v", h, err)
	}
	if b := fmt.Sprint(y.Functions["assign_issue"].Request.Body); !strings.Contains(b, "accountId") {
		t.Errorf("the request of the cloud: %s", b)
	}
}

// A request that could be glued, climbed out of or sent for a read is refused with the place of it.
func TestRequestRefused(t *testing.T) {
	system := func(fn string) string {
		return `  - name: it
    title: It
    addresses: ["https://it.example.com"]
    auth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: "{key}"}]}
    check: {function: me, expect: "$.id"}
    functions:
      me: {title: Me, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /me}}
      do: ` + fn + "\n"
	}
	const schema = `input_schema: {type: object, required: [id], properties: {id: {type: string}, text: {type: string}}}`
	for want, fn := range map[string]string{
		"a change goes by":            `{title: Do, effect: change, ` + schema + `, request: {method: GET, path: "/x/{id}"}}`,
		"has to be required":          `{title: Do, effect: change, ` + schema + `, request: {method: POST, path: "/x/{text}"}}`,
		"no argument \"who\"":         `{title: Do, effect: change, ` + schema + `, request: {method: POST, path: "/x/{who}"}}`,
		"stands alone":                `{title: Do, effect: change, ` + schema + `, request: {method: POST, path: /x, body: {text: "dear {text}"}}}`,
		"a path from the root":        `{title: Do, effect: change, ` + schema + `, request: {method: POST, path: "/x/../y"}}`,
		"without a query":             `{title: Do, effect: change, ` + schema + `, request: {method: POST, path: "/x?a=b"}}`,
		"say which request":           `{title: Do, effect: change}`,
		"has to be a required":        `{title: Do, effect: change, undo: true, target: text, ` + schema + `, request: {method: POST, path: "/x"}}`,
		"an object schema":            `{title: Do, effect: change, request: {method: POST, path: "/x"}}`,
		"HEAD has none; GET has none": ``,
	} {
		if fn == "" {
			continue
		}
		if _, bad := connectorProblems(t, system(fn)); !strings.Contains(strings.Join(bad, "\n"), want) {
			t.Errorf("%s: want %q, got %v", fn, want, bad)
		}
	}
	if _, bad := connectorProblems(t, system(`{title: Do, effect: change, `+schema+`, request: {method: POST, path: "/x/{id}", body: {text: "{text}", n: 1}}}`)); len(bad) > 0 {
		t.Errorf("a good one: %v", bad)
	}
	if _, bad := connectorProblems(t, "  - {name: j, connector: jira, own_address: true, functions: {get_issue: {}}}\n"); !strings.Contains(strings.Join(bad, "\n"), "cloud, server") {
		t.Errorf("no variant: %v", bad)
	}
}
