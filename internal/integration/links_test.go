package integration_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

const wiki = `  - name: wiki
    title: Wiki
    mcp: {url: "http://mcp-wiki:8000/mcp", plain_http: true, max_result_bytes: 1048576}
    addresses: ["https://wiki.example.com/docs"]
    isolated_keys: true
    auth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: "{key}"}]}
    check: {function: whoami, expect: "$.name"}
    functions:
      whoami: {title: "Whose key it is", effect: read}
      get_page: {title: "Read a page", effect: read}
      set_page: {title: "Write a page", effect: change, expect: "$.id"}
    links:
      - url: "/pages/view?pageId={id}"
        read: &page {function: get_page, args: {page_id: "{id}"}, text: "$.page.text", title: "$.page.title", version: "$.page.version"}
      - url: "/spaces/{space}/pages/{id}/{rest*}"
        read: *page
      - url: "/display/{space}/{title}"
        plus_is_space: true
        read: {function: get_page, args: {space: "{space}", title: "{title}", raw: true}, text: "$.page.text"}
`

const code = `  - name: code
    title: Code
    mcp: {url: "http://mcp-code:8000/mcp", plain_http: true}
    addresses: ["https://code.example.com"]
    isolated_keys: true
    auth: {fields: [{name: key, secret: true}], headers: [{name: X-Key, value: "{key}"}]}
    check: {function: whoami, expect: "$.name"}
    functions:
      whoami: {title: "Whose key it is", effect: read}
      get_file: {title: "Read a file", effect: read}
    links:
      - url: "/{project+}/-/blob/{ref}/{path+}"
        read: {function: get_file, args: {project: "{project}", path: "{path}", ref: "{ref}"}, text: "$.content", version: "$.commit", encoding: "$.encoding"}
`

func linkSystems(t *testing.T) []*integration.System {
	t.Helper()
	pool := testdb.New(t)
	res, e := apply(t, pool, systemsFile(wiki+code)+"links_for: [builder, helper]\n", platform, integration.Options{})
	if e != nil {
		t.Fatalf("%+v", e)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "system code") && strings.Contains(w, "1 MiB") }) {
		t.Errorf("no warning of a small answer: %v", res.Warnings)
	}
	snap, err := integration.LoadSnapshot(tenant.System(tenant.Background(), tenant.Startup), pool)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.ReadsLinks("helper", "x") || snap.ReadsLinks("x", "x") || !(&integration.Snapshot{}).ReadsLinks("x", "x") || (&integration.Snapshot{}).ReadsLinks("", "") {
		t.Error("who reads links")
	}
	// a file without links_for goes back to the builder alone, and that is a change of the registry
	if res, e = apply(t, pool, systemsFile(wiki+code), platform, integration.Options{}); e != nil || res.Unchanged {
		t.Errorf("%+v %+v", res, e)
	}
	return snap.LinkSystems(tenant.DefaultOrg)
}

// An address of a person goes into a call with their key: what is taken of it, and what is no address at all.
func TestFindLink(t *testing.T) {
	systems := linkSystems(t)
	for raw, want := range map[string]string{
		"https://wiki.example.com/docs/pages/view?pageId=42&focus=7#h1":        `{"page_id":"42"}`,
		"HTTPS://WIKI.example.com:443/docs/spaces/HR/pages/42/The+rules":       `{"page_id":"42"}`,
		"https://wiki.example.com/docs/spaces/HR/pages/42":                     `{"page_id":"42"}`,
		"https://wiki.example.com/docs/display/HR/On+call%2B+rules":            `{"raw":true,"space":"HR","title":"On call+ rules"}`,
		"https://code.example.com/a/b/c/-/blob/main/docs/how%20to.md#L3":       `{"path":"docs/how to.md","project":"a/b/c","ref":"main"}`,
		"https://code.example.com/a/b/-/blob/main/x/-/blob/y.md":               `{"path":"x/-/blob/y.md","project":"a/b","ref":"main"}`,
		"  https://code.example.com/a/b/-/blob/main/%D1%84%D0%B0%D0%B9%D0%BB ": `{"path":"файл","project":"a/b","ref":"main"}`,
	} {
		got, err := integration.FindLink(systems, raw)
		if err != nil || string(got.Args) != want {
			t.Errorf("%s: %s %v", raw, got.Args, err)
		}
	}
	for raw, want := range map[string]error{
		"https://code.example.com/a/b/-/blob/main/../../../x":        integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/%2e%2e/x":          integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/a%2Fb":             integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/a%5Cb":             integration.ErrLinkAddress,
		"https://code.example.com/a//b/-/blob/main/x":                integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/x%00":              integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/x%0aHost":          integration.ErrLinkAddress,
		"https://code.example.com/a/b/-/blob/main/%ff":               integration.ErrLinkAddress,
		"https://me:pw@code.example.com/a/b/-/blob/main/x":           integration.ErrLinkAddress,
		"code.example.com/a/b/-/blob/main/x":                         integration.ErrLinkAddress,
		"https://code.example.com/" + strings.Repeat("a", 3000):      integration.ErrLinkAddress,
		"https://code.example.com/a/b":                               integration.ErrLinkKind,
		"https://wiki.example.com/docs/pages/view":                   integration.ErrLinkKind,
		"https://wiki.example.com/docs/pages/view?pageId=":           integration.ErrLinkKind,
		"https://wiki.example.com/docs/pages/view?pageId=1&pageId=2": integration.ErrLinkKind,
		"https://wiki.example.com/docs/pages/view?pageId=../1":       integration.ErrLinkKind,
		"http://code.example.com/a/b/-/blob/main/x":                  integration.ErrLinkSystem,
		"https://code.example.com:8443/a/b/-/blob/main/x":            integration.ErrLinkSystem,
		"https://code.example.com.evil.example/a/b/-/blob/main/x":    integration.ErrLinkSystem,
		"https://evil.example/code.example.com/-/blob/main/x":        integration.ErrLinkSystem,
		"https://wiki.example.com/docsx/pages/view?pageId=1":         integration.ErrLinkSystem,
		"https://wiki.example.com/pages/view?pageId=1":               integration.ErrLinkSystem,
	} {
		if got, err := integration.FindLink(systems, raw); !errors.Is(err, want) {
			t.Errorf("%s: %v, args %s", raw, err, got.Args)
		}
	}
}

func TestLinkTake(t *testing.T) {
	l := integration.SystemLink{Text: "$.content", Title: "$.title", Version: "$.version", Encoding: "$.encoding"}
	ok := func(answer, want string) {
		t.Helper()
		got, err := l.Take(json.RawMessage(answer))
		if err != nil || got.Text+"|"+got.Title+"|"+got.Version != want {
			t.Errorf("%s: %+v %v", answer, got, err)
		}
	}
	ok(`{"content":" as is\n","title":"Rules","version":290}`, " as is\n|Rules|290")
	ok(`{"content":"cnVs\nZXM=","encoding":"base64","version":"abc"}`, "rules||abc")
	ok(`{"result":"{\"content\":\"in a text\"}"}`, "in a text||") // some servers put a document into a text
	for answer, want := range map[string]error{
		`{"error":"no such page"}`:                        integration.ErrLinkAnswer,
		`{"content":null}`:                                integration.ErrLinkAnswer,
		`"not found"`:                                     integration.ErrLinkAnswer,
		`{"content":"AAEC/w==","encoding":"base64"}`:      integration.ErrLinkBinary,
		`{"content":"PNG\u0000"}`:                         integration.ErrLinkBinary,
		`{"content":"\ufffd\ufffd\ufffdPNG\ufffd\ufffd"}`: integration.ErrLinkBinary,
		`{"content":"x","encoding":"gzip"}`:               integration.ErrLinkBinary,
	} {
		if got, err := l.Take(json.RawMessage(answer)); !errors.Is(err, want) {
			t.Errorf("%s: %+v %v", answer, got, err)
		}
	}
}

// Every mistake of a link is refused at its path.
func TestLinksValidate(t *testing.T) {
	pool := testdb.New(t)
	for _, c := range []struct{ from, to, path string }{
		{"isolated_keys: true", "isolated_keys: false", "links"},
		{`addresses: ["https://code.example.com"]`, "addresses: []", "links"},
		{"function: get_file", "function: get_repo", "read.function"},
		{`ref: "{ref}"}`, `ref: "{branch}"}`, "read.args.ref"},
		{`text: "$.content", `, "", "read.text"},
		{`text: "$.content"`, `text: "content"`, "read.text"},
		{`"/{project+}/-/blob/{ref}/{path+}"`, `"/{project+}"`, "url"},
		{"        read: {", "        list: {items: \"$.x\", entries: \"$.x\", page: 10, item: \"/{project}/{item}\"}\n        read: {", "links[0]"},
		{listOf(`read`), `list: {function: get_file, items: "$.p[*]", entries: "$.p[*]", page: 0, item: "/{project}/{item}"}`, "list.page"},
		{listOf(`read`), `list: {function: get_file, items: "$.p[*]", entries: "$.p[*]", page: 10, item: "/{project}"}`, "list.item"},
		{listOf(`read`), `list: {function: get_file, items: "$.p[*]", entries: "$.p[*]", page: 10, item: "/{group}/{item}"}`, "list.item"},
		{listOf(`read`), `list: {function: get_file, items: "p", entries: "$.p[*]", page: 10, item: "/{item}"}`, "list.items"},
		{listOf(`read`), `list: {function: get_file, items: "$.p[*]", entries: "$.p[*]", page: 10, item: "/{item}", next: {from: "$.n"}}`, "list.next.arg"},
		{`"/{project+}/-/blob/{ref}/{path+}"`, `"/{project+}/-/blob/{project}/{path+}"`, "url"},
		{`"/{project+}/-/blob/{ref}/{path+}"`, `"/{project+}/-/blob/v{ref}/{path+}"`, "url"},
	} {
		if !strings.Contains(code, c.from) {
			t.Fatalf("no %q", c.from)
		}
		_, e := apply(t, pool, systemsFile(strings.Replace(code, c.from, c.to, 1)), platform, integration.Options{})
		if e == nil || !slices.ContainsFunc(e.Problems, func(p integration.Problem) bool { return strings.HasSuffix(p.Path, c.path) }) {
			t.Errorf("%s → %s: %+v", c.from, c.to, e)
		}
	}
}

// listOf is the line of code that says how its link is read.
func listOf(how string) string {
	i := strings.Index(code, how+": {function: get_file")
	return code[i : i+strings.Index(code[i:], "\n")]
}
