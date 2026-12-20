package audit_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/audit"
)

// Every action of the log is checked by a test that reads the row it writes (FR-030): a test file
// that reads audit_log names the action, as its value in SQL ('auth.login') or as its constant
// (audit.AuthLogin). A new action without such a test fails here.
func TestEveryActionIsChecked(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	names := map[audit.Action]string{}
	src, err := os.ReadFile("audit.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(?m)^\t(\w+)\s+Action = "([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		names[audit.Action(m[2])] = m[1]
	}
	if len(names) != len(audit.Actions) {
		t.Fatalf("%d constants of actions, %d in Actions: every constant goes to Actions", len(names), len(audit.Actions))
	}
	var tests []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") || filepath.Dir(path) == filepath.Join(root, "internal", "audit") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "audit_log") {
			tests = append(tests, string(b))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range audit.Actions {
		checked := false
		for _, src := range tests {
			if strings.Contains(src, "'"+string(a)+"'") || strings.Contains(src, `"`+string(a)+`"`) ||
				regexp.MustCompile(`\baudit\.`+names[a]+`\b`).MatchString(src) {
				checked = true
				break
			}
		}
		if !checked {
			t.Errorf("%s: no test reads its row of audit_log", a)
		}
	}
}
