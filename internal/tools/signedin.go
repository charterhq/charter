package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// Token is what a request goes with where a person signed in instead of entering a key. It ends in hours, and the store of
// keys renews it.
type Token struct {
	Value string
	// Rev grows with every renewal: a server refuses one revision, and by then there may be another.
	Rev int64
	// Until is when to ask for it again, zero – it does not end as far as anybody knows.
	Until time.Time
}

// TokenFunc gives the token of now. refused is the revision the server has just refused, 0 – none: a token of that
// revision or of one before is not given again. An error that is driver.Unauthorized says that the person has to sign in
// again, any other that it cannot be told now.
type TokenFunc func(ctx context.Context, refused int64) (Token, error)

// Dial builds the client of a system for the values of a key: with the key in the headers, or, where the person signed in,
// with a token that is renewed while the client lives.
func Dial(systems SystemFactory, y *integration.System, address string, values map[string]string, token func(key string) TokenFunc) (Backend, error) {
	open := func(v map[string]string) (Backend, error) {
		headers, err := y.Headers(address, v)
		if err != nil {
			return nil, err
		}
		return systems(y, address, headers)
	}
	key := values[integration.SignInKey]
	if key == "" {
		return open(values)
	}
	return &signedIn{open: func(t string) (Backend, error) { return open(map[string]string{integration.TokenField: t}) }, token: token(key), now: time.Now}, nil
}

// signedIn is a client whose token changes. A read the server refuses goes once more with a new token. A change does only
// when it is known that it has not left: the server may have done it before it said no.
type signedIn struct {
	open  func(token string) (Backend, error)
	token TokenFunc
	now   func() time.Time

	mu     sync.Mutex
	cur    *withToken
	closed bool
}

type withToken struct {
	Backend
	rev   int64
	until time.Time
	busy  int
	gone  bool
}

// of gives the client with a token later than refused; done lets it be closed.
func (s *signedIn) of(ctx context.Context, refused int64) (*withToken, error) {
	take := func() *withToken {
		if c := s.cur; c != nil && c.rev > refused && (c.until.IsZero() || s.now().Before(c.until)) {
			c.busy++
			return c
		}
		return nil
	}
	s.mu.Lock()
	c := take()
	s.mu.Unlock()
	if c != nil {
		return c, nil
	}
	t, err := s.token(ctx, refused)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur != nil && s.cur.rev >= t.Rev {
		s.cur.until = t.Until
		s.cur.busy++
		return s.cur, nil
	}
	b, err := s.open(t.Value)
	if err != nil {
		return nil, err
	}
	old := s.cur
	s.cur = &withToken{Backend: b, rev: t.Rev, until: t.Until, busy: 1, gone: s.closed}
	if old != nil {
		old.gone = true
		if old.busy == 0 {
			_ = old.Close()
		}
	}
	return s.cur, nil
}

func (s *signedIn) done(c *withToken) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.busy--
	if c.gone && c.busy == 0 {
		_ = c.Close()
	}
}

// do makes the request, and again after a refusal: the token there is by then may be one that another core renewed and
// the server has ended too, so the second refusal is not the last word, and that of a third one is.
func (s *signedIn) do(ctx context.Context, f func(Backend) error) (err error) {
	refused := int64(0)
	for range 3 {
		c, terr := s.of(ctx, refused)
		if terr != nil {
			return terr
		}
		err = f(c.Backend)
		refused = c.rev
		s.done(c)
		var u driver.Unauthorized
		if !errors.As(err, &u) || !u.Unauthorized() || driver.IsAtMostOnce(ctx) && !errors.Is(err, driver.ErrNotSent) {
			return err
		}
	}
	return err
}

func (s *signedIn) List(ctx context.Context, agent string) (defs []driver.ToolDef, err error) {
	err = s.do(ctx, func(b Backend) error {
		defs, err = b.List(ctx, agent)
		return err
	})
	return defs, err
}

func (s *signedIn) Call(ctx context.Context, agent, function string, args json.RawMessage) (res json.RawMessage, err error) {
	err = s.do(ctx, func(b Backend) error {
		res, err = b.Call(ctx, agent, function, args)
		return err
	})
	return res, err
}

func (s *signedIn) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if c := s.cur; c != nil && !c.gone {
		c.gone = true
		if c.busy == 0 {
			return c.Close()
		}
	}
	return nil
}
