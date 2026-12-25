// Package testmcp runs fake MCP servers for tests and the local stand: functions to read and with side
// effects, keys of agents, failure modes, gateway names and a counter of calls.
package testmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Config of a fake server.
type Config struct {
	Name string
	// Read and Mutating are the functions of the server by their package names (without a ref).
	Read     []string
	Mutating []string
	// Keys maps an agent to its key; empty means the server checks no key.
	Keys map[string]string
	// Header carries the key, "Authorization" when empty; its value is "Bearer <key>".
	Header string
	// Mode is ok, off, 401, 403, redirect=<url>, echo-key, drop-after-call or slow=<duration>.
	Mode string
	// Gateway names functions "<ref><Separator><function>" for every ref of Refs, as a gateway does;
	// a server with several Refs names them so too. One ref without Gateway names them as they are.
	Gateway   bool
	Refs      []string
	Separator string
	// Errors make a function answer with a tool error of this text.
	Errors map[string]string
	// Schemas are the input schemas of functions by name; without one a function takes any object.
	Schemas map[string]map[string]any
	// Answers are the texts functions answer with, by name; {key} in one is the agent of the key.
	Answers map[string]string
}

// Server is a running fake server.
type Server struct {
	cfg Config
	// URL is where the server listens when started by Start.
	URL string

	mu       sync.Mutex
	mode     string
	calls    map[string]int
	requests int
	agents   []string
	servers  map[string]*sdk.Server
	mcp      *sdk.StreamableHTTPHandler
}

// New returns a fake server as an http.Handler; GET /calls answers the counter of calls.
func New(cfg Config) *Server {
	if cfg.Header == "" {
		cfg.Header = "Authorization"
	}
	if cfg.Separator == "" {
		cfg.Separator = "-"
	}
	if cfg.Mode == "" {
		cfg.Mode = "ok"
	}
	s := &Server{cfg: cfg, mode: cfg.Mode, calls: map[string]int{}, servers: map[string]*sdk.Server{}}
	s.mcp = s.handler()
	return s
}

func (s *Server) handler() *sdk.StreamableHTTPHandler {
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server { return s.server(s.keyOf(r)) }, nil)
}

// Start runs a fake server on a local port until the test ends.
func Start(t testing.TB, cfg Config) *Server {
	t.Helper()
	s := New(cfg)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	s.URL = ts.URL
	return s
}

// SetMode changes the mode of a running server.
func (s *Server) SetMode(m string) {
	s.mu.Lock()
	s.mode = m
	s.mu.Unlock()
}

// Calls returns how many times each function was called, by its name on the server.
func (s *Server) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.calls))
	for k, v := range s.calls {
		out[k] = v
	}
	return out
}

// Count returns how many times the function was called, by its name on the server.
func (s *Server) Count(fn string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[fn]
}

// Requests returns how many HTTP requests the server got, any mode.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Agents returns the agents whose keys came with requests, in order, with repeats.
func (s *Server) Agents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents)
}

// Names returns the names of the functions on the server.
func (s *Server) Names() []string {
	var out []string
	for _, fn := range append(slices.Clone(s.cfg.Read), s.cfg.Mutating...) {
		out = append(out, s.names(fn)...)
	}
	return out
}

func (s *Server) names(fn string) []string {
	if !s.cfg.Gateway && len(s.cfg.Refs) <= 1 {
		return []string{fn}
	}
	var out []string
	for _, ref := range s.cfg.Refs {
		out = append(out, ref+s.cfg.Separator+fn)
	}
	return out
}

// keyOf returns the key of a request without its scheme, "" without one.
func (s *Server) keyOf(r *http.Request) string {
	v := r.Header.Get(s.cfg.Header)
	if k, ok := strings.CutPrefix(v, "Bearer "); ok {
		return k
	}
	return v
}

func (s *Server) agentOf(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cfg.Keys) == 0 {
		return "", true
	}
	for a, k := range s.cfg.Keys {
		if k == key && key != "" {
			return a, true
		}
	}
	return "", false
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	mode, handler := s.mode, s.mcp
	s.mu.Unlock()
	if r.Method == http.MethodGet && r.URL.Path == "/calls" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Calls())
		return
	}
	switch {
	case mode == "off":
		http.Error(w, "off", http.StatusServiceUnavailable)
		return
	case mode == "401":
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	case mode == "403":
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case strings.HasPrefix(mode, "redirect="):
		http.Redirect(w, r, strings.TrimPrefix(mode, "redirect="), http.StatusTemporaryRedirect)
		return
	}
	key := s.keyOf(r)
	agent, ok := s.agentOf(key)
	if !ok {
		http.Error(w, "unknown key", http.StatusUnauthorized)
		return
	}
	if agent != "" {
		s.mu.Lock()
		s.agents = append(s.agents, agent)
		s.mu.Unlock()
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	isCall := bytes.Contains(body, []byte(`"tools/call"`))
	if d, ok := strings.CutPrefix(mode, "slow="); ok && isCall {
		if dur, err := time.ParseDuration(d); err == nil {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(dur):
			}
		}
	}
	if mode == "drop-after-call" && isCall {
		handler.ServeHTTP(httptest.NewRecorder(), r) // the function runs, the answer is lost
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	handler.ServeHTTP(w, r)
}

func (s *Server) echo() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode == "echo-key"
}

// server returns the MCP server for a key: in echo-key mode descriptions name the key.
func (s *Server) server(key string) *sdk.Server {
	s.mu.Lock()
	defer s.mu.Unlock()
	if srv := s.servers[key]; srv != nil {
		return srv
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: cmpOr(s.cfg.Name, "fake")}, nil)
	add := func(fn string, readOnly bool) {
		for _, name := range s.names(fn) {
			desc := fn + " of " + cmpOr(s.cfg.Name, "fake")
			if s.mode == "echo-key" {
				desc += ", key " + key
			}
			tool := &sdk.Tool{Name: name, Description: desc, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly}}
			if sc, ok := s.cfg.Schemas[fn]; ok {
				tool.InputSchema = sc
			}
			sdk.AddTool(srv, tool, func(_ context.Context, _ *sdk.CallToolRequest, in map[string]any) (*sdk.CallToolResult, any, error) {
				s.mu.Lock()
				s.calls[name]++
				n := s.calls[name]
				s.mu.Unlock()
				if text, ok := s.cfg.Errors[fn]; ok {
					if s.echo() {
						text += ", key " + key
					}
					return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, nil, nil
				}
				if text, ok := s.cfg.Answers[fn]; ok {
					who, _ := s.agentOf(key)
					return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.ReplaceAll(text, "{key}", who)}}}, nil, nil
				}
				args, _ := json.Marshal(in)
				text := fmt.Sprintf(`{"function":%q,"n":%d,"args":%s}`, name, n, args)
				if s.echo() {
					text = fmt.Sprintf(`{"function":%q,"n":%d,"key":%q}`, name, n, key)
				}
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, nil, nil
			})
		}
	}
	for _, fn := range s.cfg.Read {
		add(fn, true)
	}
	for _, fn := range s.cfg.Mutating {
		add(fn, false)
	}
	s.servers[key] = srv
	return srv
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// SetSchema changes the arguments a function takes, as a new version of the server does.
func (s *Server) SetSchema(fn string, schema map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Schemas == nil {
		s.cfg.Schemas = map[string]map[string]any{}
	}
	s.cfg.Schemas[fn] = schema
	s.servers = map[string]*sdk.Server{}
	s.mcp = s.handler() // a new version is a new process: the sessions of the old one are gone
}

// SetKeys replaces the keys the server takes: a key rotated at the server.
func (s *Server) SetKeys(keys map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Keys = keys
}

// SetFunctions replaces the functions of the server, as a new version of it does.
func (s *Server) SetFunctions(read, mutating []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Read, s.cfg.Mutating = read, mutating
	s.servers = map[string]*sdk.Server{}
	s.mcp = s.handler()
}

// SetAnswer changes the text a function answers with.
func (s *Server) SetAnswer(fn, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Answers == nil {
		s.cfg.Answers = map[string]string{}
	}
	s.cfg.Answers[fn] = text
}
