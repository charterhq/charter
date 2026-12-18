package pkg_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/charterhq/charter/internal/pkg"
)

// The files of a version are the files of the source digest: no file or folder with a dot, no brief;
// connections and eval cases go in; past 2000 files a package is refused (spec 012, T050).
func TestSourceFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"agent.yml":                    {Data: []byte("kind: Agent")},
		"brief.md":                     {Data: []byte("why")},
		".env":                         {Data: []byte("SECRET=1")},
		".git/config":                  {Data: []byte("[core]")},
		"connections/support.yml":      {Data: []byte("kind: Connection")},
		"scenarios/s/eval/cases/a.yml": {Data: []byte("case")},
		"scenarios/s/instructions.md":  {Data: []byte("do it")},
	}
	files, err := pkg.SourceFiles(fsys)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	if fmt.Sprint(got) != "[agent.yml connections/support.yml scenarios/s/eval/cases/a.yml scenarios/s/instructions.md]" {
		t.Fatalf("files %v", got)
	}
	if len(files[0].SHA256) != 64 || string(files[0].Content) != "kind: Agent" {
		t.Fatalf("sha256 %q", files[0].SHA256)
	}
	big := fstest.MapFS{}
	for i := range 2001 {
		big[fmt.Sprintf("f%04d.md", i)] = &fstest.MapFile{Data: []byte("x")}
	}
	if _, err := pkg.SourceFiles(big); !errors.Is(err, pkg.ErrTooLarge) {
		t.Fatalf("2001 files: %v", err)
	}
	// an example: its files as on disk
	ex, err := pkg.SourceFiles(os.DirFS(filepath.Join("..", "..", "examples", "ticket-triage")))
	if err != nil || len(ex) < 5 {
		t.Fatalf("ticket-triage: %d %v", len(ex), err)
	}
}
