package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func call(t *testing.T, ts *httptest.Server, method, path, key, body string, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestFakeCRM(t *testing.T) {
	ts := httptest.NewServer(newServer("k", "a"))
	defer ts.Close()

	if st, _ := call(t, ts, "GET", "/api/v2/me", "", "", nil); st != 401 {
		t.Fatalf("no key: %d", st)
	}
	st, page := call(t, ts, "GET", "/api/v2/deals?limit=3", "k", "", nil)
	if st != 200 || len(page["items"].([]any)) != 3 || page["next_cursor"] != "c3" {
		t.Fatalf("page: %d %v", st, page)
	}
	_, rest := call(t, ts, "GET", "/api/v2/deals?limit=3&cursor=c3", "k", "", nil)
	if len(rest["items"].([]any)) != 2 || rest["next_cursor"] != "" {
		t.Fatalf("last page: %v", rest)
	}
	if st, _ := call(t, ts, "GET", "/api/v2/deals?limit=99", "k", "", nil); st != 400 {
		t.Fatalf("bad limit: %d", st)
	}

	// a note once per Idempotency-Key
	h := map[string]string{"Idempotency-Key": "x1", "Content-Type": "application/json"}
	st1, n1 := call(t, ts, "POST", "/api/v2/deals/D-1001/notes", "k", `{"text":"call back"}`, h)
	st2, n2 := call(t, ts, "POST", "/api/v2/deals/D-1001/notes", "k", `{"text":"call back"}`, h)
	if st1 != 201 || st2 != 200 || n1["id"] != n2["id"] {
		t.Fatalf("idempotency: %d %d %v %v", st1, st2, n1, n2)
	}

	mode := func(m string) {
		if st, _ := call(t, ts, "POST", "/_admin/mode?set="+m, "a", "", nil); st != 200 {
			t.Fatalf("mode %s: %d", m, st)
		}
	}
	if st, _ := call(t, ts, "POST", "/_admin/mode?set=drift", "k", "", nil); st != 401 {
		t.Fatal("admin needs its own key")
	}
	mode(modeDrift)
	_, d := call(t, ts, "GET", "/api/v2/deals/D-1002", "k", "", nil)
	if _, ok := d["amount"]; ok || d["amount_cents"] == nil {
		t.Fatalf("drift: %v", d)
	}
	mode(modeRevoked)
	if st, _ := call(t, ts, "GET", "/api/v2/me", "k", "", nil); st != 401 {
		t.Fatalf("revoked: %d", st)
	}
	mode(modeError)
	if st, _ := call(t, ts, "GET", "/api/v2/me", "k", "", nil); st != 500 {
		t.Fatalf("error: %d", st)
	}
	mode(modeRedirect)
	if st, _ := call(t, ts, "GET", "/api/v2/me", "k", "", nil); st != 302 {
		t.Fatalf("redirect: %d", st)
	}
	mode(modeDrop)
	if st, _ := call(t, ts, "POST", "/api/v2/deals/D-1003/notes", "k", `{"text":"x"}`, nil); st != 0 { // with an Idempotency-Key the Go transport retries and gets the stored note
		t.Fatalf("drop: %d", st)
	}
	mode(modeNormal)
	_, s := call(t, ts, "GET", "/_admin/stats", "a", "", nil)
	if s["notes"].(float64) != 2 {
		t.Fatalf("the dropped note is stored: %v", s)
	}
}

// A deal without an amount says null, and there are as many deals as asked for.
func TestEmptyAndMore(t *testing.T) {
	s := newServer("k", "a")
	s.more(340)
	ts := httptest.NewServer(s)
	defer ts.Close()
	if st, _ := call(t, ts, "POST", "/_admin/mode?set=empty", "a", "", nil); st != 200 {
		t.Fatal(st)
	}
	seen, cursor := map[any]bool{}, ""
	for {
		_, page := call(t, ts, "GET", "/api/v2/deals?limit=50&cursor="+cursor, "k", "", nil)
		for _, it := range page["items"].([]any) {
			d := it.(map[string]any)
			if v, ok := d["amount"]; !ok || (v == nil) != (d["id"] == "D-1001") {
				t.Fatalf("amount of %v: %v", d["id"], v)
			}
			seen[d["id"]] = true
		}
		if cursor, _ = page["next_cursor"].(string); cursor == "" {
			break
		}
	}
	if len(seen) != 340 {
		t.Errorf("%d deals", len(seen))
	}
}
