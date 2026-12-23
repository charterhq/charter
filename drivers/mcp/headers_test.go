package mcp_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/charterhq/charter/drivers/mcp"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// front refuses tools/call with a status after the server behind it did the work, as a proxy that loses an
// answer does, and counts the calls that came.
func front(t *testing.T, to *testmcp.Server, status *atomic.Int32) (string, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := int(status.Load()); st != 0 {
			buf := make([]byte, 64<<10)
			n, _ := r.Body.Read(buf)
			if strings.Contains(string(buf[:n]), `"tools/call"`) {
				calls.Add(1)
				if st >= 300 && st < 400 {
					w.Header().Set("Location", "https://elsewhere.example.com/")
				}
				w.WriteHeader(st)
				return
			}
			r.Body = http.MaxBytesReader(w, readCloser{strings.NewReader(string(buf[:n]))}, 1<<20)
		}
		to.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, calls
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

// The headers of a connection go on every request, only to its origin.
func TestHeaders(t *testing.T) {
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Header: "X-Tracker-Token", Keys: map[string]string{"anna": "key-anna-0123"}})
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Headers: map[string]string{"X-Tracker-Token": "key-anna-0123", "X-Tracker-Url": "https://tracker.example.com"}, Origin: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if out, err := b.Call(tenant.Background(), "", "get_issue", json.RawMessage(`{"key":"OPS-1"}`)); err != nil || !strings.Contains(string(out), "OPS-1") {
		t.Fatalf("call: %s %v", out, err)
	}
	away, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL, Headers: map[string]string{"X-Tracker-Token": "key-anna-0123"}, Origin: "https://other.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer away.Close()
	before := srv.Requests()
	if _, err := away.Call(tenant.Background(), "", "get_issue", nil); !errors.Is(err, driver.ErrNotSent) || srv.Requests() != before {
		t.Fatalf("a key of another origin: %v, %d requests", err, srv.Requests()-before)
	}
	if strings.Contains(err2s(away.Call(tenant.Background(), "", "get_issue", nil)), "key-anna") {
		t.Fatal("the key is in an error")
	}
}

func err2s(_ json.RawMessage, err error) string { return err.Error() }

// A change that left is never told as not sent: the engine would send it again. A read may be.
func TestCallThatLeft(t *testing.T) {
	srv := testmcp.Start(t, testmcp.Config{Read: []string{"get_issue"}, Mutating: []string{"assign_issue"}})
	for _, status := range []int32{401, 403, 307, 500} {
		st := &atomic.Int32{}
		url, calls := front(t, srv, st)
		b, err := mcp.NewBackend(mcp.BackendConfig{URL: url, Headers: map[string]string{"X-Key": "k"}, Origin: url})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.List(tenant.Background(), ""); err != nil {
			t.Fatal(err)
		}
		st.Store(status)
		_, err = b.Call(driver.AtMostOnce(tenant.Background()), "", "assign_issue", nil)
		if err == nil || errors.Is(err, driver.ErrNotSent) || calls.Load() != 1 {
			t.Errorf("a change answered with %d: %v, sent %d times", status, err, calls.Load())
		}
		_ = b.Close()
	}
	// nothing listens: nothing left
	b, _ := mcp.NewBackend(mcp.BackendConfig{URL: "http://127.0.0.1:1", Headers: map[string]string{"X-Key": "k"}, Origin: "http://127.0.0.1:1"})
	if _, err := b.Call(driver.AtMostOnce(tenant.Background()), "", "assign_issue", nil); !errors.Is(err, driver.ErrNotSent) {
		t.Errorf("no connection: %v", err)
	}
}

// A function without arguments gets an empty object: a server may refuse null.
func TestNoArguments(t *testing.T) {
	var body string
	inner := testmcp.New(testmcp.Config{Read: []string{"whoami"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if bytes.Contains(b, []byte("tools/call")) {
			body = string(b)
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	b, err := mcp.NewBackend(mcp.BackendConfig{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	for _, args := range []string{"", "null"} {
		if _, err := b.Call(tenant.Background(), "", "whoami", json.RawMessage(args)); err != nil || !strings.Contains(body, `"arguments":{}`) {
			t.Errorf("%q: %s %v", args, body, err)
		}
	}
}
