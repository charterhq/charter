package entitlement_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The commercial code stays outside the open build (spec 021, FR-050, FR-051): every Go file of ee/
// is built only with the ee tag, only cmd/*/ee.go (itself under the tag) imports ee, and the default
// build of the commands links no package of ee.
func TestCommercialCodeStaysOutOfTheOpenBuild(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		tagged := strings.HasPrefix(src, "//go:build ee\n")
		if strings.HasPrefix(rel, "ee/") && !tagged {
			t.Errorf("%s: a file of ee/ must start with //go:build ee", rel)
		}
		if strings.Contains(src, "\t\"github.com/charterhq/charter/ee") || strings.Contains(src, "_ \"github.com/charterhq/charter/ee") {
			if strings.HasPrefix(rel, "ee/") || rel == "internal/entitlement/ee_guard_test.go" {
				return nil
			}
			if !(strings.HasPrefix(rel, "cmd/") && strings.HasSuffix(rel, "/ee.go") && tagged) {
				t.Errorf("%s imports ee: only cmd/*/ee.go under the ee tag may", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "list", "-deps", filepath.Join(root, "cmd")+"/...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, p := range strings.Split(string(out), "\n") {
		if p == "github.com/charterhq/charter/ee" || strings.HasPrefix(p, "github.com/charterhq/charter/ee/") {
			t.Errorf("the default build links %s", p)
		}
	}
}
