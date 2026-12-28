package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/tools"
)

// refusal is a server that says no to a token; left – the request had gone.
type refusal struct{ left bool }

func (refusal) Error() string      { return "unauthorized" }
func (refusal) Unauthorized() bool { return true }
func (r refusal) Unwrap() error {
	if r.left {
		return driver.ErrOutcomeUnknown
	}
	return driver.ErrNotSent
}

// tokened is a service that takes one token.
type tokened struct {
	mu     sync.Mutex
	good   string
	left   bool
	sent   []string
	open   int
	during func()
}

type tokenedClient struct {
	s     *tokened
	token string
}

func (c tokenedClient) List(context.Context, string) ([]driver.ToolDef, error) { return nil, c.ask() }
func (c tokenedClient) Call(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`"` + c.token + `"`), c.ask()
}
func (c tokenedClient) Close() error { c.s.mu.Lock(); defer c.s.mu.Unlock(); c.s.open--; return nil }
func (c tokenedClient) ask() error {
	if c.s.during != nil {
		c.s.during()
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.sent = append(c.s.sent, c.token)
	if c.token != c.s.good {
		return refusal{c.s.left}
	}
	return nil
}

func TestSignedIn(t *testing.T) {
	s := &tokened{good: "t1"}
	y := &integration.System{Auth: integration.SystemAuth{Headers: []integration.SystemHeader{{Name: "X-Key", Value: "{key}"}, {Name: "X-Org", Value: "acme"}}}}
	var headers map[string]string
	var asked []int64
	rev, gone := int64(1), false
	var until time.Time
	b, err := tools.Dial(func(_ *integration.System, _ string, h map[string]string) (tools.Backend, error) {
		headers = h
		s.mu.Lock()
		defer s.mu.Unlock()
		s.open++
		tok, _ := strings.CutPrefix(h["Authorization"], "Bearer ")
		return tokenedClient{s, tok}, nil
	}, y, "", map[string]string{integration.SignInKey: "k"}, func(key string) tools.TokenFunc {
		return func(_ context.Context, refused int64) (tools.Token, error) {
			asked = append(asked, refused)
			if gone {
				return tools.Token{}, refusal{}
			}
			if refused >= rev {
				rev = refused + 1
			}
			return tools.Token{Value: fmt.Sprintf("t%d", rev), Rev: rev, Until: until}, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(ctx context.Context) error { _, err := b.Call(ctx, "", "f", nil); return err }
	said := func(what, sent string, n int) {
		t.Helper()
		if got := strings.Join(s.sent, " "); got != sent || len(asked) != n {
			t.Fatalf("%s: sent %q, want %q; asked %v", what, got, sent, asked)
		}
	}
	if err := call(t.Context()); err != nil || len(headers) != 2 || headers["X-Org"] != "acme" {
		t.Fatalf("%v, %v", err, headers)
	}
	_ = call(t.Context())
	said("one token for all", "t1 t1", 1)

	s.good = "t2"
	if err := call(t.Context()); err != nil {
		t.Fatal(err)
	}
	said("a read goes again", "t1 t1 t1 t2", 2)
	if s.open != 1 {
		t.Fatalf("%d clients are open", s.open)
	}

	// a change that may have been done does not
	s.good, s.left = "t3", true
	if err := call(driver.AtMostOnce(t.Context())); !errors.Is(err, driver.ErrOutcomeUnknown) {
		t.Fatalf("a change: %v", err)
	}
	said("a change that left", "t1 t1 t1 t2 t2", 2)
	s.left = false
	if err := call(driver.AtMostOnce(t.Context())); err != nil {
		t.Fatal(err)
	}
	said("a change that did not leave", "t1 t1 t1 t2 t2 t2 t3", 3)

	// refused with every new one: not for ever
	s.good = "none"
	if err := call(t.Context()); err == nil || len(s.sent) != 10 {
		t.Fatalf("again and again: %v %v", err, s.sent)
	}
	// nobody can renew it: nothing goes
	gone = true
	if err := call(t.Context()); err == nil {
		t.Fatal("it went")
	}

	// a client closed under a call closes after it
	gone, s.good = false, fmt.Sprintf("t%d", rev)
	s.during = func() { _ = b.Close() }
	if err := call(t.Context()); err != nil || s.open != 0 {
		t.Fatalf("closed: %v, %d open", err, s.open)
	}
}
