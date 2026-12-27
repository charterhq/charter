// Package mcp is a client of one MCP server (Streamable HTTP): it lists the functions of the server and
// calls them with the key of an agent. Which server, which key and what an agent may call is decided by
// the core; this package knows only an address and a function that gives the header of a request.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/charterhq/charter/internal/driver"
)

// HardResultLimit bounds a raw answer: the core masks it, then clips it to the limit of the server.
const HardResultLimit = 16 << 20

// BackendConfig of a client of one server.
type BackendConfig struct {
	URL string
	// MaxResultBytes bounds a raw answer, at most 16 MiB; the core clips it further after masking.
	MaxResultBytes int
	// Header gives the key header of a request of an agent (empty agent: the shared key): its name,
	// value and the origin it may go to. A name "" sends no key.
	Header func(ctx context.Context, agent string) (name, value, origin string, err error)
	// Headers are every header of a request instead of Header and the origin they may go to: the key of one
	// connection, the same as long as the client lives. With it a call with side effects that left counts as
	// made whatever the server answered: a refusal of the key or a redirect is no proof that nothing was done.
	Headers map[string]string
	Origin  string
	// HTTP is the base client; its transport carries the requests, and Close ends its idle connections.
	HTTP    *http.Client
	Version string
}

// Backend is a client of one MCP server. Sessions open lazily, one per agent.
type Backend struct {
	cfg BackendConfig
	// ownHTTP: the client came with the config and is of this backend alone
	ownHTTP bool
	origin  string

	mu       sync.Mutex
	sessions map[string]*sdk.ClientSession
}

// NewBackend returns a client of the server at cfg.URL.
func NewBackend(cfg BackendConfig) (*Backend, error) {
	if cfg.URL == "" {
		return nil, errors.New("mcp: a server needs an address")
	}
	if cfg.MaxResultBytes <= 0 || cfg.MaxResultBytes > HardResultLimit {
		cfg.MaxResultBytes = HardResultLimit
	}
	ownHTTP := cfg.HTTP != nil
	if !ownHTTP {
		cfg.HTTP = &http.Client{}
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	b := &Backend{cfg: cfg, ownHTTP: ownHTTP, sessions: map[string]*sdk.ClientSession{}}
	if u, err := parseURL(cfg.URL); err == nil {
		b.origin = originOf(u)
	}
	return b, nil
}

// session returns the agent's open session, connecting if needed.
func (b *Backend) session(ctx context.Context, agent string) (*sdk.ClientSession, error) {
	b.mu.Lock()
	cs := b.sessions[agent]
	b.mu.Unlock()
	if cs != nil {
		return cs, nil
	}
	base := b.cfg.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	hc := *b.cfg.HTTP
	hc.Transport = keyed{base: base, agent: agent, header: b.cfg.Header, headers: b.cfg.Headers, bound: b.cfg.Origin}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }
	ctx, h := listening(ctx)
	client := sdk.NewClient(&sdk.Implementation{Name: "charter", Version: b.cfg.Version}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: b.cfg.URL, HTTPClient: &hc, MaxRetries: 1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, b.clean("connect", err, h)
	}
	b.mu.Lock()
	if old := b.sessions[agent]; old != nil {
		b.mu.Unlock()
		_ = cs.Close()
		return old, nil
	}
	b.sessions[agent] = cs
	b.mu.Unlock()
	return cs, nil
}

// drop forgets a broken session so the next call reconnects.
func (b *Backend) drop(agent string, cs *sdk.ClientSession) {
	b.mu.Lock()
	if b.sessions[agent] == cs {
		delete(b.sessions, agent)
	}
	b.mu.Unlock()
	_ = cs.Close()
}

// clean replaces an error of the client with one that names no path, query or header: what the
// transport classified, else the operation, the origin and a class. A connect that failed sent nothing.
func (b *Backend) clean(op string, err error, h *heard) error {
	if h.tooBig.Load() {
		return &Error{Op: op, Origin: b.origin, Class: classTooBig, notSent: op == "connect"}
	}
	var te *Error
	if errors.As(err, &te) {
		return te
	}
	if _, ok := serverError(err); ok {
		return err
	}
	class := "failure"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		class = "timeout"
	case errors.Is(err, context.Canceled):
		class = "cancelled"
	case errors.Is(err, sdk.ErrConnectionClosed):
		class = "connection closed"
	case errors.Is(err, sdk.ErrSessionMissing):
		class = "session gone"
	}
	if op == "connect" && (class == "failure" || class == "connection closed") && answered(int(h.status.Load())) {
		class = classNotMCP
	}
	return &Error{Op: op, Origin: b.origin, Class: class, notSent: op == "connect"}
}

// answered says the status is of something that works and does not talk the protocol: a page, no such path or method.
// A server that is down or busy (429, 5xx) may be one that does.
func answered(status int) bool {
	return status >= 200 && status < 300 || status == http.StatusBadRequest || status == http.StatusNotFound ||
		status == http.StatusMethodNotAllowed || status == http.StatusNotAcceptable || status == http.StatusUnsupportedMediaType
}

// retry runs f on the agent's session and once more on a fresh one if the first attempt failed at the
// transport level (server restart, expired session). A call with side effects goes through once.
func (b *Backend) retry(ctx context.Context, agent string, f func(*sdk.ClientSession) error) error {
	if driver.IsAtMostOnce(ctx) {
		return b.once(ctx, agent, f)
	}
	cs, err := b.session(ctx, agent)
	if err != nil {
		return err
	}
	if err = f(cs); err == nil || ctx.Err() != nil || !transportError(err) || tooBig(ctx) {
		return err
	}
	b.drop(agent, cs)
	if cs, err = b.session(ctx, agent); err != nil {
		return err
	}
	return f(cs)
}

// tooBig says an answer of this operation was cut for its size: asking again brings the same.
func tooBig(ctx context.Context) bool {
	h, _ := ctx.Value(heardKey{}).(*heard)
	return h != nil && h.tooBig.Load()
}

// once runs a call that must not repeat when its outcome is unknown. A stale session is found by a
// ping before the call, not by the call itself. A closed connection during the call may have run the
// function, so it is returned as is; a session the server does not know never ran it.
func (b *Backend) once(ctx context.Context, agent string, f func(*sdk.ClientSession) error) error {
	cs, err := b.session(ctx, agent)
	if err != nil {
		return err
	}
	if err := cs.Ping(ctx, nil); err != nil {
		var te *Error
		if errors.As(err, &te) && te.notSent {
			return te
		}
		b.drop(agent, cs)
		if cs, err = b.session(ctx, agent); err != nil {
			return err
		}
	}
	err = f(cs)
	if err == nil || ctx.Err() != nil || !errors.Is(err, sdk.ErrSessionMissing) {
		return err
	}
	b.drop(agent, cs)
	if cs, err = b.session(ctx, agent); err != nil {
		return err
	}
	return f(cs)
}

// serverError is a JSON-RPC error the server answered with: not a failure of the transport, which the
// client also reports with codes of its own.
func serverError(err error) (*jsonrpc.Error, bool) {
	var te *Error
	if err == nil || errors.As(err, &te) {
		return nil, false
	}
	var we *jsonrpc.Error
	if !errors.As(err, &we) {
		return nil, false
	}
	switch we.Code {
	case -32001, -32003, -32004, -32005: // unknown, client closing, server closing, rejected by transport
		return nil, false
	}
	return we, true
}

// transportError says the session is gone and a fresh one may succeed.
func transportError(err error) bool {
	return errors.Is(err, sdk.ErrConnectionClosed) || errors.Is(err, sdk.ErrSessionMissing)
}

// Bounds of a list: a server gives it in pages and says itself whether there is one more.
const (
	maxPages = 50
	maxTools = 2000
)

// cachesLists is the first version of the protocol whose lists the client keeps as long as the server says.
const cachesLists = "2026-07-28"

// List lists every function of the server the agent's key shows, by their names on the server. With driver.Fresh it is
// what the server says now and not what it said to keep.
func (b *Backend) List(ctx context.Context, agent string) ([]driver.ToolDef, error) {
	ctx, h := listening(ctx)
	if driver.IsFresh(ctx) {
		b.mu.Lock()
		cs := b.sessions[agent]
		b.mu.Unlock()
		if cs != nil && cs.InitializeResult() != nil && cs.InitializeResult().ProtocolVersion >= cachesLists {
			b.drop(agent, cs)
		}
	}
	var all []*sdk.Tool
	err := b.retry(ctx, agent, func(cs *sdk.ClientSession) error {
		all = all[:0]
		params := &sdk.ListToolsParams{}
		seen := map[string]bool{}
		for {
			res, err := cs.ListTools(ctx, params)
			if err != nil {
				return err
			}
			all = append(all, res.Tools...)
			if res.NextCursor == "" {
				return nil
			}
			seen[params.Cursor] = true
			if seen[res.NextCursor] || len(seen) >= maxPages || len(all) > maxTools {
				return &Error{Op: "list", Origin: b.origin, Class: classLongList}
			}
			params = &sdk.ListToolsParams{Cursor: res.NextCursor}
		}
	})
	if err != nil {
		return nil, b.clean("list", err, h)
	}
	out := make([]driver.ToolDef, 0, len(all))
	for _, tl := range all {
		schema, _ := json.Marshal(tl.InputSchema)
		if len(schema) == 0 || string(schema) == "null" {
			schema = []byte(`{"type":"object"}`)
		}
		d := driver.ToolDef{Name: tl.Name, Description: tl.Description, InputSchema: schema}
		d.Title = tl.Title
		if tl.Annotations != nil {
			d.ReadOnlyHint = tl.Annotations.ReadOnlyHint
			if d.Title == "" {
				d.Title = tl.Annotations.Title
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// ToolError is a function that ran and reported a failure, or a server that answered the call with a
// protocol error (unknown tool, invalid params) and did nothing: a definite answer, never a lost one.
type ToolError = driver.ToolError

// Call calls a function by its name on the server and returns its raw answer as JSON: structured content
// when the function gives it, otherwise its text joined, as a JSON string.
func (b *Backend) Call(ctx context.Context, agent, function string, args json.RawMessage) (json.RawMessage, error) {
	var a map[string]any
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, &ToolError{Text: "arguments are not a JSON object: " + err.Error()}
		}
	}
	if a == nil {
		a = map[string]any{} // some servers take no arguments as an empty object only, never as null
	}
	ctx, h := listening(ctx)
	var res *sdk.CallToolResult
	err := b.retry(ctx, agent, func(cs *sdk.ClientSession) error {
		var err error
		res, err = cs.CallTool(b.calling(ctx), &sdk.CallToolParams{Name: function, Arguments: a})
		return err
	})
	if we, ok := serverError(err); ok {
		return nil, &ToolError{Text: we.Message}
	}
	if err != nil {
		return nil, b.clean("call", err, h)
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if res.IsError {
		return nil, &ToolError{Text: clip(text, b.cfg.MaxResultBytes)}
	}
	if res.StructuredContent != nil {
		if out, err := json.Marshal(res.StructuredContent); err == nil && len(out) <= b.cfg.MaxResultBytes {
			return out, nil
		}
	}
	out, _ := json.Marshal(clip(text, b.cfg.MaxResultBytes))
	return out, nil
}

// callKey marks the context of a call that must not be told as not sent once it left.
type callKey struct{}

func (b *Backend) calling(ctx context.Context) context.Context {
	if b.cfg.Headers == nil || !driver.IsAtMostOnce(ctx) {
		return ctx
	}
	return context.WithValue(ctx, callKey{}, true)
}

// Close ends all sessions.
func (b *Backend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for agent, cs := range b.sessions {
		_ = cs.Close()
		delete(b.sessions, agent)
	}
	if b.ownHTTP {
		b.cfg.HTTP.CloseIdleConnections()
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n[cut: %d of %d bytes]", cut, len(s))
}
