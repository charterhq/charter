package db

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/outage"
	"github.com/charterhq/charter/internal/tenant"
)

const (
	// connectTimeout bounds an attempt to reach one server when the URL sets no connect_timeout: one of several
	// may be off, and the next is asked after it.
	connectTimeout = 3 * time.Second
	// pingTimeout bounds the check of a connection that was idle.
	pingTimeout = 3 * time.Second
	// lookEvery and lookTimeout are how a core notices a server that went silent.
	lookEvery   = 3 * time.Second
	lookTimeout = 4 * time.Second
)

// Link is the way of a core to its database: every connection of its pools. A server that is off without a word
// leaves them hanging for many minutes, each with a step behind it; the link cuts them all at once.
type Link struct {
	mu    sync.Mutex
	conns map[*linked]struct{}
}

type linked struct {
	net.Conn
	l    *Link
	made time.Time
}

func (c *linked) Close() error {
	c.l.mu.Lock()
	delete(c.l.conns, c)
	c.l.mu.Unlock()
	return c.Conn.Close()
}

func (l *Link) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{KeepAlive: 5 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	c := &linked{Conn: conn, l: l, made: time.Now()}
	l.mu.Lock()
	if l.conns == nil {
		l.conns = map[*linked]struct{}{}
	}
	l.conns[c] = struct{}{}
	l.mu.Unlock()
	return c, nil
}

// Cut closes the connections made before a moment: what waits for an answer fails now, and new connections look for a
// server that writes.
func (l *Link) Cut(before time.Time) int {
	l.mu.Lock()
	conns := make([]*linked, 0, len(l.conns))
	for c := range l.conns {
		if c.made.Before(before) {
			conns = append(conns, c)
		}
	}
	l.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	return len(conns)
}

// config is what every pool of a core has: the label of organizations, a server that takes writes, and no wait
// without an end.
func (l *Link) config(url string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cc := cfg.ConnConfig
	if !strings.Contains(url, "connect_timeout") {
		cc.ConnectTimeout = connectTimeout
	}
	cc.DialFunc = l.dial
	if cc.ValidateConnect == nil { // the URL has no target_session_attrs: a standby answers, and takes nothing
		cc.ValidateConnect = pgconn.ValidateConnectTargetSessionAttrsReadWrite
	}
	cfg.PingTimeout = pingTimeout
	cfg.AfterConnect = letGo
	Label(cfg)
	return cfg, nil
}

// look is what one look at the database found.
type look struct {
	server string // when the server that answered began: another one is another primary, or the same started again
	err    error
}

// watcher decides from the looks when the connections are to be cut.
type watcher struct {
	server string
	missed time.Time // when the last look found nobody; what is connected after it is connected to who is there now
	silent int       // looks in a row nobody answered
	pause  time.Time // no cut for silence before it: a server that is only slow gets time to do what it has
	wait   time.Duration
}

const (
	// silentLooks without an answer make a server silent.
	silentLooks = 3
	// firstWait and longestWait are between the cuts of one silence.
	firstWait, longestWait = 30 * time.Second, 5 * time.Minute
)

// after says why the connections are to be cut after a look, and which: those made before a moment. "" – none.
func (w *watcher) after(l look, now time.Time) (string, time.Time) {
	var pg *pgconn.PgError
	switch {
	case l.err == nil:
		was := w.server
		w.server, w.silent, w.wait, w.pause = l.server, 0, 0, time.Time{}
		if was != "" && was != l.server {
			before := w.missed
			w.missed = time.Time{}
			if before.IsZero() {
				before = now // it was there at the look before: nobody knows when it changed
			}
			return "another server takes the writes", before
		}
		w.missed = time.Time{}
		return "", now
	case errors.Is(l.err, outage.ErrReadOnly):
		w.silent = 0
		return "the server takes no writes any more", now
	case errors.As(l.err, &pg):
		w.silent = 0 // it refuses, so it is there: its connections end by themselves
		return "", now
	}
	w.missed = now
	if w.silent++; w.silent < silentLooks || now.Before(w.pause) {
		return "", now
	}
	w.wait = min(max(firstWait, 2*w.wait), longestWait)
	w.pause = now.Add(w.wait)
	return "the server does not answer", now
}

// Watch looks at the database until ctx ends and cuts the link when the server is silent, is another one, or no
// longer takes writes. A connection to the server before hangs also when the new one answers at once. pool is of
// the watch alone: a look that waits for a place says nothing of the server.
func (l *Link) Watch(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	t := time.NewTicker(lookEvery)
	defer t.Stop()
	var w watcher
	for {
		var seen look
		lctx, cancel := context.WithTimeout(tenant.Infra(ctx), lookTimeout)
		seen.server, seen.err = outage.Primary(lctx, pool)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if why, before := w.after(seen, time.Now()); why != "" {
			log.Warn("the connections to the database are cut", "why", why, "connections", l.Cut(before), "err", seen.err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
