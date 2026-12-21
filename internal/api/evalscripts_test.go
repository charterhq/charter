package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/pkg"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/secret"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
	"github.com/charterhq/charter/internal/tools"
)

// fakeScripts answers every script call with the count of the example case.
type fakeScripts struct {
	mu    sync.Mutex
	calls []driver.ToolScope
}

func (f *fakeScripts) Call(_ context.Context, s driver.ToolScope, _ driver.ScriptFunction, _ json.RawMessage, _ []tools.ScriptInput) (tools.ScriptOutcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
	return tools.ScriptOutcome{Output: json.RawMessage(`{"words": 9, "longest": "quick"}`)}, nil
}

func (f *fakeScripts) MaxArgs() int64 { return 1 << 20 }

func (f *fakeScripts) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// Scripts in an evaluation run for the platform and for the owner of an agent of a pool; the call names
// the package by its digest and goes to the audit as scripts.eval. Another account does not see the
// agent, and a new name a pool already names is not given out: it would reach the pool's runners.
func TestEvalScripts(t *testing.T) {
	pool := testdb.New(t)
	ctx := tenant.Background()
	jane := testdb.Account(t, pool, "https://idp.example.com", "jane-sub", "jane.doe")
	john := testdb.Account(t, pool, "https://idp.example.com", "john-sub", "john.roe")
	testdb.Agent(t, pool, "scripts-demo", jane)

	mask := secret.NewSet(nil)
	store, err := secret.NewStore(secret.StoreConfig{Masker: mask})
	if err != nil {
		t.Fatal(err)
	}
	file := "apiVersion: charter.dev/v1\nkind: Integrations\nmetadata: {id: test}\nscripts:\n  pools:\n" +
		"    - {name: demo, agents: [scripts-demo, words-new]}\n"
	if _, err := integration.Apply(ctx, pool, []byte(file), integration.Caller{Name: "ops", Platform: true}, integration.Options{},
		integration.Env{Store: store}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	live, err := integration.NewLive(ctx, pool, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeScripts{}
	guard := tools.New(tools.Config{Live: live, Store: store, Masker: mask, Scripts: fake})

	answer := `{"words": 9, "longest": "quick"}`
	call := []stub.ToolCall{{Tool: "script.wordcount", Args: `{"text": "the quick brown fox jumps over the lazy dog"}`}}
	model := &stub.Model{}
	drv, _, _, _ := stub.Set(model)
	drv.Tools = guard
	eng, err := run.New(pool, drv, run.Config{FetchPollInterval: 50 * time.Millisecond, FetchCooldown: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	s := &api.Server{Pool: pool, Engine: eng, Log: slog.Default(),
		Tokens:   map[string]string{"ops-token": "ops", "jane-token": "jane-ci", "john-token": "john-ci"},
		Platform: map[string]bool{"ops": true},
		ToolKeys: func(ctx context.Context, name string) (bool, error) { return live.Snapshot().HasKeys(ctx, store, name) }}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	send := func(token, path string, body []byte) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return resp.StatusCode, out
	}
	for tok, id := range map[string]uuid.UUID{"jane-ci": jane, "john-ci": john} {
		b, _ := json.Marshal(map[string]any{"account": id.String()})
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/tokens/"+tok+"/owner", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer ops-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("bind %s: %v %v", tok, resp, err)
		}
		_ = resp.Body.Close()
	}
	var owners int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'token.owner' AND actor_kind = 'operator' AND actor_token = 'ops'`).
		Scan(&owners); err != nil || owners != 2 {
		t.Fatalf("owners of tokens in the log: %d %v", owners, err)
	}
	dir := "../../examples/scripts-demo"
	archive, err := pkg.Pack(dir)
	if err != nil {
		t.Fatal(err)
	}
	fsys, err := pkg.Unpack(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := pkg.SourceDigest(fsys)
	if err != nil {
		t.Fatal(err)
	}
	const evalPath = "/v1/eval?scenario=count&case=short"

	// the owner: the script runs, names the package by its digest, the audit tells who ran which
	model.ToolCalls, model.Outputs = [][]stub.ToolCall{call}, []string{answer}
	if code, out := send("jane-token", evalPath, archive); code != http.StatusOK || out["pass"] != true {
		t.Fatalf("the owner: %d %v", code, out)
	}
	if fake.count() != 1 || fake.calls[0].Version != "eval:"+digest || fake.calls[0].Via != driver.ViaEval || fake.calls[0].RunID != "" {
		t.Fatalf("calls of the owner's case: %+v", fake.calls)
	}
	var by string
	var details map[string]any
	if err := pool.QueryRow(ctx, `SELECT actor_token, details FROM audit_log WHERE action = 'scripts.eval' AND target = 'scripts-demo'`).
		Scan(&by, &details); err != nil || by != "jane-ci" || details["function"] != "wordcount" || details["package"] != digest ||
		details["digest"] == "" || details["case"] != "short" {
		t.Fatalf("audit of the script: %q %v %v", by, details, err)
	}

	// the platform runs the case too
	model.Calls, model.ToolCalls, model.Outputs = 0, [][]stub.ToolCall{call}, []string{answer}
	if code, out := send("ops-token", evalPath, archive); code != http.StatusOK || out["pass"] != true || fake.count() != 2 {
		t.Fatalf("the platform: %d %v, calls %d", code, out, fake.count())
	}

	// another account does not see the agent: nothing runs
	model.Calls, model.ToolCalls, model.Outputs = 0, [][]stub.ToolCall{call}, []string{answer}
	if code, out := send("john-token", evalPath, archive); code != http.StatusNotFound || fake.count() != 2 {
		t.Fatalf("another account: %d %v, calls %d", code, out, fake.count())
	}

	// a new name a pool names is taken: a package of that name does not reach the pool's runners
	renamed := t.TempDir()
	if err := os.CopyFS(renamed, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(renamed, "agent.yml")
	b, _ := os.ReadFile(manifest)
	if err := os.WriteFile(manifest, bytes.Replace(b, []byte("name: scripts-demo"), []byte("name: words-new"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	conn := filepath.Join(renamed, "connections", "demo.yml")
	b, _ = os.ReadFile(conn)
	if err := os.WriteFile(conn, bytes.Replace(b, []byte("name: scripts-demo"), []byte("name: words-new"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	other, err := pkg.Pack(renamed)
	if err != nil {
		t.Fatal(err)
	}
	model.Calls, model.ToolCalls, model.Outputs = 0, [][]stub.ToolCall{call}, []string{answer}
	if code, out := send("john-token", evalPath, other); code != http.StatusConflict || out["code"] != "tool_key" || fake.count() != 2 {
		t.Fatalf("a new name of a pool: %d %v, calls %d", code, out, fake.count())
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'scripts.eval'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit rows of scripts: %d %v", audits, err)
	}
}
