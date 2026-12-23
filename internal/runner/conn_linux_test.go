//go:build linux

package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/charterhq/charter/internal/runnerproto"
	"github.com/charterhq/charter/internal/tenant"
)

// fakeCore accepts one runner, gives it one call and returns the hello and the exit it got.
func fakeCore(t *testing.T, token string, start runnerproto.Frame) (url string, got <-chan [2]runnerproto.Frame) {
	t.Helper()
	ch := make(chan [2]runnerproto.Frame, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		ctx := r.Context()
		read := func() runnerproto.Frame {
			_, b, err := c.Read(ctx)
			if err != nil {
				return runnerproto.Frame{}
			}
			f, _ := runnerproto.Decode(b)
			return f
		}
		hello := read()
		b, _ := runnerproto.Encode(start)
		_ = c.Write(ctx, websocket.MessageText, b)
		exit := read()
		_ = c.Close(websocket.StatusNormalClosure, "")
		select {
		case ch <- [2]runnerproto.Frame{hello, exit}:
		default:
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + runnerproto.Path, ch
}

func TestClientServesACall(t *testing.T) {
	c := inContainer(t)
	start := runnerproto.Frame{T: runnerproto.TStart, Call: "c1", Runtime: "python3", Entry: "main.py",
		Files: []runnerproto.File{{Path: "main.py", Data: "import sys\nprint(sys.stdin.read())\n"}},
		Stdin: []byte(`{"ok":true}`), Limits: &testLimits}
	url, got := fakeCore(t, "pool-token-0123456789", start)
	ctx, cancel := context.WithCancel(tenant.Background())
	cl := &Client{URL: url, Token: "pool-token-0123456789", Insecure: true, Version: "test", Egress: runnerproto.EgressClosed, Config: *c}
	served := make(chan struct{})
	go func() { _ = cl.Serve(ctx); close(served) }()
	// the runner cleans with kill(-1): the next test starts only when it is gone
	defer func() { cancel(); <-served }()
	select {
	case fr := <-got:
		hello, exit := fr[0], fr[1]
		if hello.T != runnerproto.THello || hello.Instance == "" || len(hello.Runtimes) != 1 || hello.Egress != "closed" {
			t.Fatalf("hello: %+v", hello)
		}
		if exit.T != runnerproto.TExit || exit.Code != 0 || strings.TrimSpace(string(exit.Stdout)) != `{"ok":true}` {
			t.Fatalf("exit: %+v", exit)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no call served")
	}
}

// A runner told to stop ends the call it has taken, and takes no other.
func TestClientEndsItsCall(t *testing.T) {
	c := inContainer(t)
	start := runnerproto.Frame{T: runnerproto.TStart, Call: "c1", Runtime: "python3", Entry: "main.py",
		Files: []runnerproto.File{{Path: "main.py", Data: "import time\ntime.sleep(1)\nprint('done')\n"}}, Stdin: []byte(`{}`), Limits: &testLimits}
	url, got := fakeCore(t, "pool-token-0123456789", start)
	ctx, cancel := context.WithCancel(tenant.Background())
	cl := &Client{URL: url, Token: "pool-token-0123456789", Insecure: true, Version: "test", Egress: runnerproto.EgressClosed, Config: *c}
	served := make(chan struct{})
	go func() { _ = cl.Serve(ctx); close(served) }()
	time.Sleep(500 * time.Millisecond)
	cancel()
	select {
	case fr := <-got:
		if fr[1].T != runnerproto.TExit || fr[1].Code != 0 || strings.TrimSpace(string(fr[1].Stdout)) != "done" {
			t.Fatalf("exit: %+v", fr[1])
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the call was cut")
	}
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner does not stop")
	}
}

func TestClientRefusesPlainWS(t *testing.T) {
	cl := &Client{URL: "ws://core:8090" + runnerproto.Path, Token: "x"}
	if err := cl.Serve(tenant.Background()); err == nil || !strings.Contains(err.Error(), "wss") {
		t.Fatalf("ws:// without INSECURE: %v", err)
	}
}
