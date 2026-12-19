package pkg_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/pkg"
)

var update = flag.Bool("update", false, "write the golden topologies that are written from the output (builder)")

// The topology of the examples matches the golden files – ticket-triage written by hand from the table
// of contracts/api.md as the oracle, builder from the output after that – and carries no text of the
// files of the package nor the values of its connections.
func TestTopology(t *testing.T) {
	for _, tc := range []struct{ example, golden string }{
		{"ticket-triage", "ticket-triage.json"},
		{"builder", "builder.json"},
	} {
		t.Run(tc.example, func(t *testing.T) {
			dir := filepath.Join("..", "..", "examples", tc.example)
			p, problems := pkg.Load(os.DirFS(dir))
			if problems != nil {
				t.Fatal(problems)
			}
			raw, err := pkg.Compile(p)
			if err != nil {
				t.Fatal(err)
			}
			var stored pkg.Stored
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			doc := pkg.Topology(stored, p.Agent.Metadata.Name, p.Agent.Metadata.Version, "test-digest")
			got, _ := json.MarshalIndent(doc, "", "  ")
			path := filepath.Join("testdata", "topology", tc.golden)
			if *update && tc.example != "ticket-triage" {
				if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var a, b any
			_ = json.Unmarshal(got, &a)
			if err := json.Unmarshal(want, &b); err != nil {
				t.Fatal(err)
			}
			ga, _ := json.Marshal(a)
			gb, _ := json.Marshal(b)
			if !bytes.Equal(ga, gb) {
				t.Errorf("topology of %s:\n%s\nwant\n%s", tc.example, got, want)
			}
			// nothing inside: no line of the text files of the package, no value of its connections
			text := string(got)
			_ = fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") && !strings.HasSuffix(path, ".tmpl") && !strings.HasSuffix(path, ".txt") {
					return nil
				}
				b, _ := fs.ReadFile(os.DirFS(dir), path)
				for _, line := range strings.Split(string(b), "\n") {
					if line = strings.TrimSpace(line); len(line) >= 24 && strings.Contains(text, line) {
						t.Errorf("%s: the topology carries a line of %s: %q", tc.example, path, line)
					}
				}
				return nil
			})
			for _, c := range stored.Connections {
				for _, v := range c.Channels {
					if strings.Contains(text, `"`+v+`"`) {
						t.Errorf("%s: the topology carries the channel %q", tc.example, v)
					}
				}
				for _, u := range append(append([]string{}, c.Owner), c.Team) {
					if u != "" && strings.Contains(text, `"`+u+`"`) {
						t.Errorf("%s: the topology carries %q of a connection", tc.example, u)
					}
				}
			}
			if strings.Contains(text, stored.Persona) && stored.Persona != "" {
				t.Errorf("%s: the persona is in the topology", tc.example)
			}
		})
	}
}
