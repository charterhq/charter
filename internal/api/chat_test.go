package api_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/access"
	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testdb"
)

type chatList struct {
	builder       any
	drafts, talks []map[string]any
	next          string
}

func readChat(t *testing.T, e env, who, query string) chatList {
	t.Helper()
	code, out := call(t, e, "GET", "/v1/chat"+query, who, nil)
	if code != http.StatusOK {
		t.Fatalf("chat as %s: %d %v", who, code, out)
	}
	l := chatList{builder: out["builder"]}
	for _, d := range out["drafts"].([]any) {
		l.drafts = append(l.drafts, d.(map[string]any))
	}
	for _, c := range out["conversations"].([]any) {
		l.talks = append(l.talks, c.(map[string]any))
	}
	l.next, _ = out["next"].(string)
	return l
}

// The list of the chat (spec 025, S1): the caller's drafts with their conversations, page by page.
func TestChat(t *testing.T) {
	e, s := setupObjects(t)
	if l := readChat(t, e, "alice-token", ""); l.builder != nil || len(l.drafts) != 0 || len(l.talks) != 0 {
		t.Fatalf("without a builder: %+v", l)
	}
	s.Builder = &api.Builder{Agent: "builder", Connection: "platform"}

	var ids []string
	for _, title := range []string{"one", "two", "three"} {
		code, o := call(t, e, "POST", "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform", "title": title})
		if code != http.StatusCreated {
			t.Fatalf("%s: %d %v", title, code, o)
		}
		id := o["id"].(string)
		ids = append(ids, id)
		if code, c := call(t, e, "POST", "/v1/objects/"+id+"/conversations", "alice-token", map[string]any{}); code != http.StatusCreated {
			t.Fatalf("conversation: %d %v", code, c)
		}
	}
	l := readChat(t, e, "alice-token", "")
	if b, _ := l.builder.(map[string]any); b["agent"] != "builder" || b["connection"] != "platform" {
		t.Fatalf("builder: %v", l.builder)
	}
	if len(l.drafts) != 3 || len(l.talks) != 3 || l.next != "" || l.drafts[0]["id"] != ids[2] || l.drafts[0]["agent"] != nil ||
		l.talks[0]["object"] != ids[2] || l.talks[0]["running"] != false {
		t.Fatalf("alice: %+v", l)
	}
	if l := readChat(t, e, "bob-token", ""); l.builder == nil || len(l.drafts) != 0 || len(l.talks) != 0 {
		t.Fatalf("bob sees someone else's drafts: %+v", l)
	}

	// pages: every draft once, conversations only of the drafts of the page
	seen, before := map[any]bool{}, ""
	for i := 0; i < 5; i++ {
		l := readChat(t, e, "alice-token", "?limit=1"+before)
		if len(l.drafts) != 1 || len(l.talks) != 1 || l.talks[0]["object"] != l.drafts[0]["id"] || seen[l.drafts[0]["id"]] {
			t.Fatalf("page %d: %+v", i, l)
		}
		seen[l.drafts[0]["id"]] = true
		if l.next == "" {
			break
		}
		before = "&before=" + url.QueryEscape(l.next)
	}
	if len(seen) != 3 {
		t.Fatalf("pages gave %d drafts", len(seen))
	}
	for _, q := range []string{"?limit=0", "?limit=x", "?limit=201", "?before=x"} {
		if code, out := call(t, e, "GET", "/v1/chat"+q, "alice-token", nil); code != http.StatusBadRequest || out["code"] != "invalid" {
			t.Errorf("%s: %d %v", q, code, out)
		}
	}

	// an archived draft leaves the list with its conversations
	if code, out := call(t, e, "DELETE", "/v1/objects/"+ids[0], "alice-token", nil); code >= 300 {
		t.Fatalf("archive: %d %v", code, out)
	}
	if l := readChat(t, e, "alice-token", ""); len(l.drafts) != 2 || len(l.talks) != 2 {
		t.Fatalf("after the archive: %+v", l)
	}

	// the agent of a draft: named to who sees the agent, while its current version came from the draft
	ctx := tenant.Background()
	publish := func(version, source string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO agent_versions (id, agent, version, git_sha, digest, package, applied_at, source_object)
			SELECT gen_random_uuid(), 'made', $1::text, '', $1::text, '{}', clock_timestamp(), nullif($2::text, '')::uuid`, version, source); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO agents (name, team, owner_id) SELECT 'made', 't', id FROM accounts WHERE username = 'alice'`); err != nil {
		t.Fatal(err)
	}
	publish("0.1.0", ids[1])
	agentOf := func(id string) any {
		for _, d := range readChat(t, e, "alice-token", "").drafts {
			if d["id"] == id {
				return d["agent"]
			}
		}
		t.Fatalf("no draft %s", id)
		return nil
	}
	if a := agentOf(ids[1]); a != "made" {
		t.Fatalf("the agent of the draft: %v", a)
	}
	publish("0.2.0", "")
	if a := agentOf(ids[1]); a != nil {
		t.Fatalf("a version from elsewhere is current, the draft still names %v", a)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE agents SET owner_id = (SELECT id FROM accounts WHERE username = 'bob') WHERE name = 'made'`); err != nil {
		t.Fatal(err)
	}
	publish("0.3.0", ids[1])
	if a := agentOf(ids[1]); a != nil {
		t.Fatalf("alice does not see the agent of bob, the draft names %v", a)
	}
}

// The list costs as many queries for one draft as for many.
func TestChatQueries(t *testing.T) {
	e, _ := setupObjects(t)
	drv, _, _, _ := stub.Set(&stub.Model{})
	var c testdb.Counter
	eng, err := run.New(testdb.Counted(t, e.pool, &c), drv, run.Config{ScheduleInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := tenant.Background()
	var alice uuid.UUID
	if err := e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'alice'`).Scan(&alice); err != nil {
		t.Fatal(err)
	}
	read := func(more, want int) int64 {
		t.Helper()
		for range more {
			if code, o := call(t, e, "POST", "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform"}); code != http.StatusCreated {
				t.Fatalf("a draft: %d %v", code, o)
			}
		}
		page := func() int {
			drafts, _, err := eng.ChatPage(ctx, access.ForAccount(alice).In(access.DefaultOrg),
				run.ChatFilter{Agent: "builder", Connection: "platform", Member: alice, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			return len(drafts)
		}
		page() // the label of the connection goes first
		mark := c.N()
		if n := page(); n != want {
			t.Fatalf("%d drafts, want %d", n, want)
		}
		return c.Since(mark)
	}
	if one, many := read(1, 1), read(9, 10); one != many {
		t.Fatalf("%d queries for one draft, %d for ten", one, many)
	}
}
