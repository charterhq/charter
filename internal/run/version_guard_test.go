package run_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// latestReads are the files of internal/run that may read the latest version of an agent themselves,
// with the reason. Every way a run starts takes its version and mode from ConnectionVersion: a path
// that read the latest version past it would run a version waiting for a grant live.
var latestReads = map[string]string{
	"version.go":     "ConnectionVersion itself and the connections it walks",
	"grants.go":      "a grant is given on the latest version; the states read it to say what waits",
	"agentdraft.go":  "a draft stands on the latest version of its agent, it starts nothing",
	"chat.go":        "the list of the chat says which agent a draft became, it starts nothing",
	"catalog.go":     "the catalog of agents names the latest version of each, it starts nothing",
	"updatecheck.go": "agentd check says what an update would find in the latest versions, it starts nothing",
	"batch.go":       "ConnectionVersion for many agents at once: the latest within the surface, else ConnectionVersion itself",
}

var latestRead = regexp.MustCompile(`applied_at DESC|max\(applied_at\)`)

func TestVersionGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if latestRead.Match(b) && latestReads[f] == "" {
			t.Errorf("%s reads the latest version of an agent: take it from ConnectionVersion", f)
		}
	}
}
