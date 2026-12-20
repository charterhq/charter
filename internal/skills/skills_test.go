package skills_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/skills"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

// gitRepo is a bare repository served over HTTP by git http-backend, behind a basic auth check.
type gitRepo struct {
	work, bare string
	srv        *httptest.Server
	up         bool
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) *gitRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	execPath := strings.TrimSpace(func() string { b, _ := exec.Command("git", "--exec-path").Output(); return string(b) }())
	root := t.TempDir()
	r := &gitRepo{work: filepath.Join(root, "work"), bare: filepath.Join(root, "skills.git"), up: true}
	_ = os.MkdirAll(r.work, 0o755)
	git(t, r.work, "init", "-q", "-b", "main")
	r.commit(t, "Review requirements by six dimensions.\n")
	git(t, r.work, "tag", "v1")
	git(t, root, "clone", "-q", "--bare", r.work, r.bare)
	backend := &cgi.Handler{Path: filepath.Join(execPath, "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !r.up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if u, p, ok := req.BasicAuth(); !ok || u != "reader" || p != "skills-token-0123456789" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, req)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *gitRepo) commit(t *testing.T, text string) {
	t.Helper()
	dir := filepath.Join(r.work, "skills", "req-review")
	_ = os.MkdirAll(filepath.Join(dir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "reference.md"), []byte("P1: missing data.\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "scripts", "check.py"), []byte("print(1)\n"), 0o644)
	git(t, r.work, "add", "-A")
	git(t, r.work, "commit", "-q", "-m", "skills")
}

// push sends the work tree and its tags to the bare repository.
func (r *gitRepo) push(t *testing.T) {
	t.Helper()
	git(t, r.work, "push", "-q", "--force", "--tags", r.bare, "main")
}

func (r *gitRepo) url() string { return r.srv.URL + "/skills.git" }

// setup applies an integrations file with the skill source and its secret.
func setup(t *testing.T, r *gitRepo) (*pgxpool.Pool, *skills.Resolver) {
	t.Helper()
	pool := testdb.New(t)
	t.Setenv("CHARTER_SECRET_SKILLS", "skills-token-0123456789")
	st, err := secret.NewStore(secret.StoreConfig{})
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := integration.Origin(r.url())
	file := `apiVersion: charter.dev/v1
kind: Integrations
metadata: {id: test}
secrets:
  - {name: skills-read, ref: "env:CHARTER_SECRET_SKILLS", origin: "` + origin + `"}
skill_sources:
  - {name: team, url: "` + r.url() + `", auth: {type: basic, username: reader, secret: skills-read}, agents: [doc-review]}
`
	if _, err := integration.Apply(tenant.Background(), pool, []byte(file), integration.Caller{Name: "pat", Platform: true},
		integration.Options{}, integration.Env{Store: st}); err != nil {
		t.Fatal(err)
	}
	return pool, &skills.Resolver{Pool: pool, Store: st, By: "ci"}
}

var ref = pkg.SkillRef{Index: 0, Name: "req-review", Source: "team", Path: "skills/req-review", Version: "v1", Files: []string{"SKILL.md", "reference.md"}}

func code(err error) string {
	var se *skills.Error
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

func TestResolve(t *testing.T) {
	r := newRepo(t)
	r.push(t)
	pool, res := setup(t, r)
	ctx := tenant.Background()

	// a dry run fetches and keeps nothing
	got, _, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref}, true)
	if err != nil || len(got) != 1 || got[0].Files[0].Text != "Review requirements by six dimensions.\n" || len(got[0].Commit) != 40 {
		t.Fatalf("dry run: %+v %v", got, err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM skill_snapshots`).Scan(&n)
	if n != 0 {
		t.Fatal("a dry run kept a snapshot")
	}
	// a publication keeps the snapshot of the whole folder
	got, _, err = res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref}, false)
	if err != nil {
		t.Fatal(err)
	}
	commit := got[0].Commit
	var files string
	_ = pool.QueryRow(ctx, `SELECT files::text FROM skill_snapshots WHERE source = 'team' AND version = 'v1'`).Scan(&files)
	if !strings.Contains(files, "scripts/check.py") {
		t.Fatalf("the snapshot is not the whole folder: %s", files)
	}

	// git does not answer: the snapshot is used, with a warning
	r.up = false
	got, warnings, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref}, false)
	if err != nil || len(warnings) != 1 || got[0].Commit != commit {
		t.Fatalf("git down with a snapshot: %+v %v %v", got, warnings, err)
	}
	// without a snapshot it is unavailable
	other := ref
	other.Version = "v2"
	if _, _, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{other}, false); code(err) != skills.CodeUnavailable {
		t.Fatalf("git down without a snapshot: %v", err)
	}
	r.up = true

	// the tag moved: refused with both commits
	r.commit(t, "Review requirements, the new way.\n")
	git(t, r.work, "tag", "-f", "v1")
	r.push(t)
	_, _, err = res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref}, false)
	var se *skills.Error
	if !errors.As(err, &se) || se.Code != skills.CodeMoved || se.Extra["snapshot_commit"] != commit || se.Extra["remote_commit"] == commit {
		t.Fatalf("moved tag: %v", err)
	}
	// the platform forgets the snapshot: the next publication takes the tag as it is
	if ok, err := skills.Forget(ctx, pool, "team", "skills/req-review", "v1", audit.Actor{Name: "pat"}); !ok || err != nil {
		t.Fatalf("forget: %v %v", ok, err)
	}
	var audit int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'skills.forget'`).Scan(&audit)
	if audit != 1 {
		t.Fatal("forget is not in the audit")
	}
	if got, _, err = res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref}, false); err != nil || got[0].Files[0].Text != "Review requirements, the new way.\n" {
		t.Fatalf("after forget: %+v %v", got, err)
	}

	// a source the agent may not read, a source that is not there, a tag that is not there
	if _, _, err := res.Resolve(ctx, "other-agent", []pkg.SkillRef{ref}, true); code(err) != skills.CodeUnknown {
		t.Fatalf("agent not allowed: %v", err)
	}
	nosrc := ref
	nosrc.Source = "nope"
	if _, _, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{nosrc}, true); code(err) != skills.CodeUnknown {
		t.Fatalf("unknown source: %v", err)
	}
	if _, _, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{other}, true); code(err) != skills.CodeUnknown {
		t.Fatalf("unknown tag: %v", err)
	}
}

// A package names a skill of a skill source: the publication answers with its commit, a dry run keeps
// nothing, the same version again reads no git, a moved tag is a conflict.
func TestPublishWithSkill(t *testing.T) {
	r := newRepo(t)
	r.push(t)
	pool, res := setup(t, r)
	s := &api.Server{Pool: pool, Tokens: map[string]string{"ci-token": "gitlab-ci"}, Platform: map[string]bool{"gitlab-ci": true},
		Skills: res, Log: slog.Default()}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	owner := testdb.Account(t, pool, "https://idp.example.com", "jane-sub", "jane.doe")
	dir := t.TempDir()
	for name, text := range map[string]string{
		"agent.yml": `apiVersion: charter.dev/v1
kind: Agent
metadata: {name: doc-review, team: docs, owner: jane.doe, version: 1.0.0, status: shadow}
spec:
  description: reviews a document
  goals: [an author sees the findings]
  duties: [reads one document]
  not_duties: [does not change the document]
  persona: persona.md
  model: {class: fast}
  data_classes: [internal]
  tools: []
  budgets: {timeout: 60s, max_steps: 2, max_tokens_per_run: 8000, max_runs_per_day: 10, concurrency: 1}
  memory: none
  skills:
    - {source: team, path: skills/req-review, version: v1}
  scenarios: [{name: review}]
  fallback: people review
  review_every_days: 90
`,
		"persona.md":                        "You review documents.\n",
		"scenarios/review/scenario.yml":     "apiVersion: charter.dev/v1\nkind: Scenario\nmetadata: {name: review, description: reviews}\nspec:\n  triggers: [{type: event, source: docs}]\n  level: 1\n  input_schema: in.json\n  output_schema: out.json\n  instructions: instructions.md\n  autonomy: advise\n  idempotency: {key: [doc.id], on_repeat: skip}\n  on_failure: requester\n  eval: eval/\n",
		"scenarios/review/in.json":          `{"type":"object"}`,
		"scenarios/review/out.json":         `{"type":"object"}`,
		"scenarios/review/instructions.md":  "Review it.\n",
		"scenarios/review/eval/cases/a.yml": "id: a\ninput: {doc: {id: D}}\nexpected: {}\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)
	}
	archive, err := pkg.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	post := func(query string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/packages?owner="+owner.String()+"&"+query, bytes.NewReader(archive))
		req.Header.Set("Authorization", "Bearer ci-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	skillOf := func(out map[string]any) map[string]any {
		sk, _ := out["skills"].([]any)
		if len(sk) != 1 {
			t.Fatalf("skills %v", out)
		}
		return sk[0].(map[string]any)
	}
	code, out := post("dry_run=true")
	if code != http.StatusOK || out["dry_run"] != true || skillOf(out)["source"] != "team" || len(skillOf(out)["commit"].(string)) != 40 {
		t.Fatalf("dry run: %d %v", code, out)
	}
	var versions int
	_ = pool.QueryRow(tenant.Background(), `SELECT count(*) FROM agent_versions`).Scan(&versions)
	if versions != 0 {
		t.Fatal("a dry run stored a version")
	}
	code, out = post("git_sha=abc")
	if code != http.StatusOK || skillOf(out)["version"] != "v1" {
		t.Fatalf("publish: %d %v", code, out)
	}
	var instructions string
	_ = pool.QueryRow(tenant.Background(), `SELECT package -> 'scenarios' -> 'review' ->> 'instructions' FROM agent_versions`).Scan(&instructions)
	if !strings.Contains(instructions, "## Skills") || !strings.Contains(instructions, "Review requirements by six dimensions.") {
		t.Fatalf("instructions:\n%s", instructions)
	}
	// the same version again: git is not read
	r.up = false
	if code, out = post("git_sha=abc"); code != http.StatusOK || skillOf(out)["name"] != "req-review" {
		t.Fatalf("again with git down: %d %v", code, out)
	}
	r.up = true
	// a new version over a moved tag: a conflict with both commits
	r.commit(t, "Changed.\n")
	git(t, r.work, "tag", "-f", "v1")
	r.push(t)
	_ = os.WriteFile(filepath.Join(dir, "agent.yml"), []byte(strings.Replace(func() string { b, _ := os.ReadFile(filepath.Join(dir, "agent.yml")); return string(b) }(), "version: 1.0.0", "version: 1.1.0", 1)), 0o644)
	if archive, err = pkg.Pack(dir); err != nil {
		t.Fatal(err)
	}
	if code, out = post("git_sha=def"); code != http.StatusConflict || out["code"] != skills.CodeMoved || out["snapshot_commit"] == nil {
		t.Fatalf("moved tag: %d %v", code, out)
	}
}

// A skill from a source carries the owner's version of its SKILL.md; a version that is not a string is a
// warning of the publication.
func TestResolveOwnerVersion(t *testing.T) {
	r := newRepo(t)
	r.commit(t, "---\nmetadata:\n  version: 0.4.0\n---\nReview.\n")
	git(t, r.work, "tag", "v2")
	r.commit(t, "---\nmetadata:\n  version: 4\n---\nReview.\n")
	git(t, r.work, "tag", "v3")
	r.push(t)
	_, res := setup(t, r)
	ctx := tenant.Background()

	v2, v3 := ref, ref
	v2.Version, v3.Version = "v2", "v3"
	got, warnings, err := res.Resolve(ctx, "doc-review", []pkg.SkillRef{ref, v2, v3}, true)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].OwnerVersion != "" || got[1].OwnerVersion != "0.4.0" || got[1].Version != "v2" || got[2].OwnerVersion != "" {
		t.Fatalf("owner versions %q %q %q", got[0].OwnerVersion, got[1].OwnerVersion, got[2].OwnerVersion)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "skill req-review: metadata.version in SKILL.md is not a string") {
		t.Fatalf("warnings %v", warnings)
	}
}
