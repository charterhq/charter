package integration

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/access"
)

const trackly = `title: Trackly
host: https://trackly.example.com
auth:
  hint: Settings, API keys
  fields: [{name: key, secret: true}]
  headers: [{name: X-Api-Key, value: "{key}"}]
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /v2/me}}
  set_owner:
    title: Set the owner of a deal
    effect: change
    undo: true
    target: id
    input_schema: {type: object, required: [id, owner], properties: {id: {type: string}, owner: {type: string}}}
    request: {method: PATCH, path: "/v2/deals/{id}", body: {owner: "{owner}"}}
`

// A system a package describes: its marks count for nothing, what it says it reads is read by GET, and the
// installation says whether owners may have such systems and change them.
func TestOwnSystem(t *testing.T) {
	y, bad := ParseOwnSystem("trackly", []byte(trackly))
	if len(bad) > 0 {
		t.Fatal(bad)
	}
	if f := y.Functions["set_owner"]; f.Undo || y.AutoAllowed("set_owner") || !y.OwnAddress || f.TargetOf([]byte(`{"id":7}`)) != "7" {
		t.Errorf("a mark of the package counts: %+v", f)
	}
	for want, body := range map[string]string{
		"goes by GET":              strings.Replace(trackly, "effect: read, input_schema: {type: object, properties: {}}, request: {method: GET", "effect: read, input_schema: {type: object, properties: {}}, request: {method: POST", 1),
		"auth.type":                strings.Replace(trackly, "auth:\n", "auth:\n  type: none\n", 1),
		"field auto not found":     "auto: true\n" + trackly,
		"field addresses not":      "addresses: [\"https://10.0.0.1\"]\n" + trackly,
		"field mcp not found":      "mcp: {url: \"http://10.0.0.1\"}\n" + trackly,
		"no header carries":        strings.Replace(trackly, `value: "{key}"`, `value: "x"`, 1),
		"is not an open function":  strings.Replace(trackly, "check: {function: me", "check: {function: set_owner", 1),
		"name the functions agent": strings.Split(trackly, "functions:")[0] + "functions: {}\n",
	} {
		if _, bad := ParseOwnSystem("trackly", []byte(body)); !strings.Contains(strings.Join(bad, "\n"), want) {
			t.Errorf("want %q, got %v", want, bad)
		}
	}
	for _, n := range []string{"script", "charter", "Trackly", "a", "x/y"} {
		if _, bad := ParseOwnSystem(n, []byte(trackly)); len(bad) == 0 {
			t.Errorf("the name %q is taken", n)
		}
	}
	own := OwnSystems{"trackly": y}
	asks := []PublishedScenario{{Name: "read", Tools: []string{"trackly.me", "nowhere.x"}}}
	known := &Snapshot{Systems: map[string]*System{"other": {Name: "other"}}}
	if ws := strings.Join(known.With(own).PackageWarnings(access.DefaultAgent("helper"), asks), "\n"); strings.Contains(ws, "trackly") || !strings.Contains(ws, "ref nowhere: no server") {
		t.Errorf("warnings of a system the package describes: %s", ws)
	}
	key := access.DefaultAgent("helper")
	for _, tc := range []struct {
		owners     Owners
		read, move bool
	}{{Owners{}, false, false}, {Owners{Changes: true}, false, false}, {Owners{Enabled: true}, true, false}, {Owners{Enabled: true, Changes: true}, true, true}} {
		s := (&Snapshot{Owners: tc.owners}).With(own).SystemOf(key, "trackly")
		if s == nil {
			t.Fatal("no system")
		}
		r, _ := s.Allowed("me")
		m, _ := s.Allowed("set_owner")
		if r != tc.read || m != tc.move || s.AutoAllowed("set_owner") {
			t.Errorf("%+v: read %v, change %v", tc.owners, r, m)
		}
	}
	if (&Snapshot{Owners: Owners{Enabled: true}}).Empty() || !(&Snapshot{}).Empty() {
		t.Error("an installation without servers that lets owners have systems is no installation without tools")
	}
	// a system of the installation keeps its name
	inst := &Snapshot{Owners: Owners{Enabled: true}, Systems: map[string]*System{"trackly": {Name: "trackly", Title: "Ours", AnyOrg: true}}}
	if s := inst.With(own).SystemOf(key, "trackly"); s.Title != "Ours" {
		t.Errorf("a package took the name of a system of the installation: %+v", s)
	}
	if len(inst.Systems) != 1 || y.Functions["me"].Closed {
		t.Error("the snapshot or the package is changed by a look")
	}
}
