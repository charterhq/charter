package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/tenant"
)

// Roles on objects are on accounts: a person named before accounts sees the object after the first
// login; the owner of the agent sees every object of it; a role taken away ends the stream at once;
// a transfer takes the objects from the former owner.
func TestObjectStreamEnds(t *testing.T) {
	p := newIDP(t)
	base, _ := setupObjects(t)
	e := withOIDC(t, base, p)
	e.s.Heartbeat = 100 * time.Millisecond
	ctx := tenant.Background()
	jane := login(t, e, p, "jane.doe", "/")
	var janeID, svc string
	_ = e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'jane.doe'`).Scan(&janeID)
	_ = e.pool.QueryRow(ctx, `SELECT id FROM accounts WHERE username = 'platform'`).Scan(&svc)

	code, obj := call(t, e, http.MethodPost, "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform", "title": "a"})
	id, _ := obj["id"].(string)
	if code != http.StatusCreated {
		t.Fatalf("alice creates: %d %v", code, obj)
	}
	// carol was named on the object before accounts: the row has no account, she has not logged in
	if _, err := e.pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by) VALUES ($1, 'carol', 'member', 'alice')`, id); err != nil {
		t.Fatal(err)
	}
	// a person no account has is not added by name now
	members := []map[string]string{{"person": "alice", "role": "owner"}, {"person": "nobody", "role": "member"}}
	if code, out := call(t, e, http.MethodPut, "/v1/objects/"+id+"/members", "alice-token", members); code != http.StatusUnprocessableEntity ||
		out["code"] != "unknown_person" {
		t.Fatalf("an unknown person: %d %v", code, out)
	}
	carol := login(t, e, p, "carol", "/")
	if code, out := carol.do(t, "GET", "/v1/objects/"+id, nil, false); code != http.StatusOK {
		t.Fatalf("carol after her first login: %d %v", code, out)
	}
	// jane owns no agent and has no role
	if code, _ := jane.do(t, "GET", "/v1/objects/"+id, nil, false); code != http.StatusNotFound {
		t.Fatalf("jane: %d", code)
	}

	// carol watches the object; alice takes her role away: the stream ends
	events := streamAs(t, e, carol, "/v1/objects/"+id+"/events?after=0")
	members = []map[string]string{{"person": "alice", "role": "owner"}}
	if code, out := call(t, e, http.MethodPut, "/v1/objects/"+id+"/members", "alice-token", members); code != http.StatusOK {
		t.Fatalf("alice removes carol: %d %v", code, out)
	}
	ended := false
	for deadline := time.After(5 * time.Second); !ended; {
		select {
		case ev, ok := <-events:
			ended = !ok || ev.event == "end"
		case <-deadline:
			t.Fatal("carol's stream did not end")
		}
	}

	// the platform hands the builder to jane: she sees every object of it, alice keeps her role
	if code, out := call(t, e, http.MethodPost, "/v1/agents/builder/transfer", "platform-token", map[string]string{"account": janeID}); code != http.StatusOK {
		t.Fatalf("transfer: %d %v", code, out)
	}
	if code, out := jane.do(t, "GET", "/v1/agents/builder/objects?connection=platform", nil, false); code != http.StatusOK || len(out["objects"].([]any)) != 1 {
		t.Fatalf("jane's objects of her agent: %d %v", code, out)
	}
	if code, _ := call(t, e, http.MethodGet, "/v1/objects/"+id, "alice-token", nil); code != http.StatusOK {
		t.Fatalf("alice keeps her object: %d", code)
	}
	// back to the service account: jane, the former owner, loses the objects; her role rows go too
	if _, err := e.pool.Exec(ctx, `INSERT INTO object_members (object_id, person, role, added_by, account_id) VALUES ($1, 'jane.doe', 'member', 'x', $2)`,
		id, janeID); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, e, http.MethodPost, "/v1/agents/builder/transfer", "platform-token", map[string]string{"account": svc}); code != http.StatusOK {
		t.Fatalf("transfer back: %d %v", code, out)
	}
	if code, _ := jane.do(t, "GET", "/v1/objects/"+id, nil, false); code != http.StatusNotFound {
		t.Fatalf("jane after the transfer: %d", code)
	}
}

// streamAs reads the events of a stream with the cookies of a browser.
func streamAs(t *testing.T, e env, b *browser, path string) <-chan sse {
	t.Helper()
	jar := b.c.Jar
	for _, c := range jar.Cookies(mustURL(e.srv.URL)) {
		if c.Name == "charter_session" {
			e.people = map[string]string{"stream": c.Value}
		}
	}
	return stream(t, e, path, "stream", nil)
}
