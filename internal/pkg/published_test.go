package pkg_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/draft"
	"github.com/charterhq/charter/internal/pkg"
)

// An agent published by an earlier release is changed by this one: its files, brought to the form of today, load. The
// packages in testdata/published are of forms that are gone; .github/neighbor.sh packages gives those of every release in
// CHARTER_PUBLISHED. A test that fails here says that people would not be able to change their agents after an update: the
// release needs a step in draft.Upgrade, or the check that refuses has to be a warning.
func TestPublishedPackagesLoad(t *testing.T) {
	roots := []string{"testdata/published"}
	if dir := os.Getenv("CHARTER_PUBLISHED"); dir != "" {
		roots = append(roots, dir)
	}
	found := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Name() != draft.AgentFile {
				return err
			}
			dir := filepath.Dir(p)
			if strings.Contains(dir, "/eval/packages/") {
				return nil
			}
			found++
			files, err := pkg.SourceFiles(os.DirFS(dir))
			if err != nil {
				t.Errorf("%s: %v", dir, err)
				return nil
			}
			var old []draft.File
			for _, f := range files {
				old = append(old, draft.File{Path: f.Path, Content: string(f.Content)})
			}
			now := fstest.MapFS{}
			for _, f := range draft.Upgrade(old) {
				now[f.Path] = &fstest.MapFile{Data: []byte(f.Content)}
			}
			if _, problems := pkg.Load(now); problems != nil {
				t.Errorf("%s: %v", dir, problems)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Error("no packages")
	}
}
