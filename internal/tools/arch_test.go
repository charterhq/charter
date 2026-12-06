package tools_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// root is the module root, two levels up from this package.
func root(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// sources walks the non-test Go files under dir.
func sources(t *testing.T, dir string, f func(path, src string)) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "web" || strings.HasPrefix(d.Name(), ".")) && path != dir {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f(path, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The guard is the only place that decides on tools: only it (and the stub of tests) implements the
// full port, drivers never import it, and the model driver sees only the scoped handle.
func TestOneGuard(t *testing.T) {
	base := root(t)
	check := regexp.MustCompile(`\)\s+Check\(\s*\w*\s*context\.Context,\s*\w*\s*driver\.ToolScope`)
	sources(t, base, func(path, src string) {
		rel, _ := filepath.Rel(base, path)
		rel = filepath.ToSlash(rel)
		if check.MatchString(src) && !strings.HasPrefix(rel, "internal/tools/") && !strings.HasPrefix(rel, "drivers/stub/") {
			t.Errorf("%s implements driver.Tools: only internal/tools.Guard does", rel)
		}
		if strings.HasPrefix(rel, "drivers/") {
			f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasSuffix(p, "/internal/tools") || strings.HasSuffix(p, "/internal/integration") || strings.HasSuffix(p, "/internal/secret") {
					t.Errorf("%s imports %s", rel, p)
				}
			}
		}
		if strings.HasPrefix(rel, "drivers/bifrost/") && (strings.Contains(src, "driver.Tools") || strings.Contains(src, "ToolScope")) {
			t.Errorf("%s names the full tools port or a scope: a model driver gets ScopedTools only", rel)
		}
	})
}
