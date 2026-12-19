package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/testdb"
)

// copyExample copies the example package so a test can change it.
func copyExample(t *testing.T) string {
	t.Helper()
	src, dst := "../../examples/ticket-triage", t.TempDir()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestPublish(t *testing.T) {
	pool := testdb.New(t)
	alice := testdb.Account(t, pool, "https://idp.example.com", "alice-sub", "alice")
	s := &api.Server{Pool: pool, Tokens: map[string]string{"ci-token": "gitlab-ci", "cli-token": "lead"},
		Platform: map[string]bool{"gitlab-ci": true}, Log: slog.Default()}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	query := "?git_sha=abc&owner=" + alice.String()
	post := func(token string, body []byte) (int, map[string]any) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/packages"+query, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}

	dir := copyExample(t)
	archive, err := pkg.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := post("cli-token", archive); code != http.StatusForbidden {
		t.Fatalf("a service token: %d", code)
	}
	// a new name from a platform token needs an owner, a real account by id
	for q, want := range map[string]string{"?git_sha=abc": "owner_required", "?dry_run=true": "owner_required",
		"?owner=alice": "bad_owner", "?owner=" + uuid.NewString(): "unknown_account"} {
		query = q
		if _, out := post("ci-token", archive); out["code"] != want {
			t.Fatalf("%s: %v, want %s", q, out, want)
		}
	}
	query = "?dry_run=true&owner=" + alice.String()
	if code, out := post("ci-token", archive); code != http.StatusOK || out["owner"] != alice.String() || out["new"] != true {
		t.Fatalf("dry run with an owner: %d %v", code, out)
	}
	query = "?git_sha=abc&owner=" + alice.String()
	if code, _ := post("ci-token", []byte("not gzip")); code != http.StatusBadRequest {
		t.Fatalf("garbage: %d", code)
	}
	code, out := post("ci-token", archive)
	if code != http.StatusOK || out["agent"] != "ticket-triage" || out["version_id"] == "" {
		t.Fatalf("publish: %d %v", code, out)
	}
	first := out["version_id"]
	if out["owner"] != alice.String() {
		t.Fatalf("the owner of the new agent: %v", out)
	}
	// the platform publishes: the connection in shadow is granted shadow, with its channel
	if cs, _ := out["connections"].([]any); len(cs) != 1 || cs[0].(map[string]any)["effective"] != "shadow" {
		t.Fatalf("connections after a publication of the platform: %v", out["connections"])
	}
	// an existing agent needs no owner, and keeps its own
	query = "?git_sha=abc"
	if sk, _ := out["skills"].([]any); sk == nil || len(sk) != 0 {
		t.Fatalf("a package without skills: %v", out["skills"])
	}
	// a skill folder of the package: the answer says what the version carries
	withSkill := copyExample(t)
	af := filepath.Join(withSkill, "agent.yml")
	ab, _ := os.ReadFile(af)
	ab = []byte(strings.Replace(strings.Replace(string(ab), "version: 1.0.0", "version: 1.1.0", 1), "  memory: none\n", "  memory: none\n  skills:\n    - {path: skills/tone}\n", 1))
	_ = os.WriteFile(af, ab, 0o644)
	_ = os.MkdirAll(filepath.Join(withSkill, "skills", "tone"), 0o755)
	_ = os.WriteFile(filepath.Join(withSkill, "skills", "tone", "SKILL.md"), []byte("Answer politely.\n"), 0o644)
	skillArchive, err := pkg.Pack(withSkill)
	if err != nil {
		t.Fatal(err)
	}
	code, out = post("ci-token", skillArchive)
	sk, _ := out["skills"].([]any)
	if code != http.StatusOK || len(sk) != 1 || sk[0].(map[string]any)["name"] != "tone" || sk[0].(map[string]any)["version"] != "1.1.0" {
		t.Fatalf("publish with a skill: %d %v", code, out)
	}
	bad := copyExample(t)
	cf := filepath.Join(bad, "connections", "support.yml")
	cb, _ := os.ReadFile(cf)
	_ = os.WriteFile(cf, []byte(strings.Replace(string(cb), "receiver: raw", "receiver: sentry", 1)), 0o644)
	badArchive, err := pkg.Pack(bad)
	if err != nil {
		t.Fatal(err)
	}
	if code, out := post("ci-token", badArchive); code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out["problems"]), "no webhook format sentry") {
		t.Fatalf("unknown format: %d %v", code, out)
	}
	if code, out := post("ci-token", archive); code != http.StatusOK || out["version_id"] != first {
		t.Fatalf("same version again: %d %v", code, out)
	}

	// Same version, other content: refused.
	instr := filepath.Join(dir, "scenarios/classify/instructions.md")
	b, _ := os.ReadFile(instr)
	_ = os.WriteFile(instr, append(b, []byte("\nOne more rule.\n")...), 0o644)
	changed, _ := pkg.Pack(dir)
	if code, out := post("ci-token", changed); code != http.StatusConflict || out["code"] != "version_changed" || !strings.Contains(out["error"].(string), "bump the version") {
		t.Fatalf("changed version: %d %v", code, out)
	}

	// Broken package: problems come back with files.
	_ = os.Remove(filepath.Join(dir, "scenarios/classify/response.md.tmpl"))
	broken, _ := pkg.Pack(dir)
	code, out = post("ci-token", broken)
	if code != http.StatusUnprocessableEntity || !strings.Contains(strings.ToLower(toJSON(out["problems"])), "response template is missing") {
		t.Fatalf("broken: %d %v", code, out)
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
