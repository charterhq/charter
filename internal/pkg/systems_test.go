package pkg_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

const trackly = `title: Trackly
auth: {fields: [{name: key, secret: true}], headers: [{name: X-Api-Key, value: "{key}"}]}
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /v2/me}}
`

// A package describes a system in systems/<name>.yml; the notes of it lie in integrations/<name>/ without an
// integration. A function the file does not have and a file that does not read are problems of the package.
func TestPackageSystems(t *testing.T) {
	load := func(more map[string]string) (*pkg.Package, string) {
		m := example(t)
		for f, s := range more {
			m[f] = &fstest.MapFile{Data: []byte(s)}
		}
		p, ps := pkg.Load(m)
		var out []string
		for _, w := range ps {
			out = append(out, w.File+": "+w.Msg)
		}
		return p, strings.Join(out, "\n")
	}
	p, bad := load(map[string]string{"systems/trackly.yml": trackly, "integrations/trackly/evidence.md": "GET /v2/me"})
	if bad != "" || p.Systems["trackly"] == nil {
		t.Fatalf("%s", bad)
	}
	lists := strings.Replace(trackly, "path: /v2/me}", `path: /v2/me}, answer: {ids: {path: "$.d[*].id", list: true}, names: {path: "$.d[*].name", list: true}}`, 1)
	if p, bad := load(map[string]string{"systems/trackly.yml": lists}); bad != "" || !strings.Contains(p.Warnings.Error(), "systems/trackly.yml: functions.me.answer: ids, names") {
		t.Errorf("lists that come apart: %s %v", bad, p.Warnings)
	}
	for want, more := range map[string]map[string]string{
		"holds integration.yml":        {"integrations/trackly/evidence.md": "x"},
		"the way of a path":            nil,
		"a system is a file":           {"systems/trackly/x.md": "x"},
		"no header carries a secret":   {"systems/trackly.yml": strings.Replace(trackly, `"{key}"`, `"x"`, 1)},
		"the name of a system: lower-": {"systems/Script.yml": trackly},
	} {
		if more == nil {
			continue
		}
		if _, bad := load(more); !strings.Contains(bad, want) {
			t.Errorf("want %q, got %s", want, bad)
		}
	}
}
