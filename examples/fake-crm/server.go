package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Modes of the server, switched by POST /_admin/mode?set=<mode>.
const (
	modeNormal   = "normal"   // answers as documented
	modeDrift    = "drift"    // deals have amount_cents instead of amount: the format changed
	modeRevoked  = "revoked"  // every key is refused with 401
	modeError    = "error"    // every API request fails with 500
	modeRedirect = "redirect" // every API request redirects to another origin
	modeEmpty    = "empty"    // the first deal has no amount: null
	modeDrop     = "drop"     // a note is stored, then the connection is dropped without an answer
)

type deal struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Company  string `json:"company"`
	Stage    string `json:"stage"`
	Amount   *int   `json:"amount"`
	Currency string `json:"currency"`
	Updated  string `json:"updated_at"`
}

type note struct {
	ID      string `json:"id"`
	DealID  string `json:"deal_id"`
	Text    string `json:"text"`
	Created string `json:"created_at"`
}

type server struct {
	key, admin string
	mux        *http.ServeMux

	mu    sync.Mutex
	mode  string
	deals []deal
	notes []note
	seen  map[string]note // Idempotency-Key → the note it created
	posts int             // POST requests that reached the server, for tests
}

// more adds made-up deals until there are n: enough for several pages.
func (s *server) more(n int) {
	stages := []string{"qualification", "proposal", "negotiation", "won", "lost"}
	for i := len(s.deals); i < n; i++ {
		amount := 100 * (i + 1)
		s.deals = append(s.deals, deal{fmt.Sprintf("D-%d", 1001+i), fmt.Sprintf("Order %d", i+1), "Northwind Mills", stages[i%len(stages)], &amount, "EUR",
			time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)})
	}
}

func newServer(key, admin string) *server {
	euros := func(n int) *int { return &n }
	s := &server{key: key, admin: admin, mode: modeNormal, seen: map[string]note{}}
	s.deals = []deal{
		{"D-1001", "Annual licence renewal", "Northwind Mills", "negotiation", euros(12000), "EUR", "2026-12-18T09:12:00Z"},
		{"D-1002", "Pilot for the warehouse team", "Bluefield Tools", "proposal", euros(4500), "EUR", "2026-12-17T15:40:00Z"},
		{"D-1003", "Extra seats for support", "Harbor & Pine", "won", euros(1800), "EUR", "2026-12-16T11:05:00Z"},
		{"D-1004", "Migration from the old system", "Quarry Lane Foods", "qualification", euros(22000), "EUR", "2026-12-12T08:30:00Z"},
		{"D-1005", "Training package", "Northwind Mills", "lost", euros(900), "EUR", "2026-12-02T13:00:00Z"},
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /api/v2/me", s.api(s.me))
	m.HandleFunc("GET /api/v2/deals", s.api(s.listDeals))
	m.HandleFunc("GET /api/v2/deals/{id}", s.api(s.getDeal))
	m.HandleFunc("GET /api/v2/deals/{id}/notes", s.api(s.listNotes))
	m.HandleFunc("POST /api/v2/deals/{id}/notes", s.api(s.addNote))
	m.HandleFunc("POST /_admin/mode", s.setMode)
	m.HandleFunc("GET /_admin/stats", s.stats)
	m.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openapi)
	})
	s.mux = m
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// api checks the key and the mode before a handler of the API.
func (s *server) api(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		mode := s.mode
		s.mu.Unlock()
		if mode == modeRevoked || !s.bearer(r, s.key) {
			writeErr(w, http.StatusUnauthorized, "invalid_key", "the API key is missing, wrong or revoked")
			return
		}
		switch mode {
		case modeError:
			writeErr(w, http.StatusInternalServerError, "internal", "something went wrong")
			return
		case modeRedirect:
			http.Redirect(w, r, "https://login.other-origin.example"+r.URL.RequestURI(), http.StatusFound)
			return
		}
		h(w, r)
	}
}

func (s *server) bearer(r *http.Request, want string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *server) me(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"id": "U-7", "name": "Demo Seller", "workspace": "demo"})
}

// listDeals answers newest first, in pages: ?limit=1..50 (default 20), ?cursor=<next_cursor>, ?stage=.
func (s *server) listDeals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 20
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			writeErr(w, http.StatusBadRequest, "bad_limit", "limit is 1..50")
			return
		}
		limit = n
	}
	start := 0
	if v := q.Get("cursor"); v != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(v, "c"))
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "bad_cursor", "unknown cursor")
			return
		}
		start = n
	}
	s.mu.Lock()
	var all []deal
	for _, d := range s.deals {
		if st := q.Get("stage"); st == "" || st == d.Stage {
			all = append(all, d)
		}
	}
	mode := s.mode
	s.mu.Unlock()
	end := min(start+limit, len(all))
	if start > len(all) {
		start = len(all)
	}
	items := make([]any, 0, end-start)
	for _, d := range all[start:end] {
		items = append(items, s.view(d, mode))
	}
	next := ""
	if end < len(all) {
		next = fmt.Sprintf("c%d", end)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (s *server) getDeal(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deal(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such deal")
		return
	}
	s.mu.Lock()
	mode := s.mode
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.view(d, mode))
}

func (s *server) listNotes(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.deal(id); !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such deal")
		return
	}
	s.mu.Lock()
	items := []note{}
	for _, n := range s.notes {
		if n.DealID == id {
			items = append(items, n)
		}
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// addNote stores a note once per Idempotency-Key: a repeat with the same key returns the same note.
func (s *server) addNote(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.deal(id); !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such deal")
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil || strings.TrimSpace(in.Text) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "bad_note", "text is required")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	s.mu.Lock()
	s.posts++
	if n, ok := s.seen[key]; ok && key != "" {
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, n)
		return
	}
	n := note{ID: fmt.Sprintf("N-%d", len(s.notes)+1), DealID: id, Text: in.Text, Created: time.Now().UTC().Format(time.RFC3339)}
	s.notes = append(s.notes, n)
	if key != "" {
		s.seen[key] = n
	}
	drop := s.mode == modeDrop
	s.mu.Unlock()
	if drop {
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				_ = c.Close()
				return
			}
		}
	}
	writeJSON(w, http.StatusCreated, n)
}

func (s *server) deal(id string) (deal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.deals {
		if d.ID == id {
			return d, true
		}
	}
	return deal{}, false
}

func (s *server) setMode(w http.ResponseWriter, r *http.Request) {
	if !s.bearer(r, s.admin) {
		writeErr(w, http.StatusUnauthorized, "invalid_key", "admin key required")
		return
	}
	m := r.URL.Query().Get("set")
	switch m {
	case modeNormal, modeDrift, modeRevoked, modeError, modeRedirect, modeEmpty, modeDrop:
	default:
		writeErr(w, http.StatusBadRequest, "bad_mode", "unknown mode")
		return
	}
	s.mu.Lock()
	s.mode = m
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"mode": m})
}

func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	if !s.bearer(r, s.admin) {
		writeErr(w, http.StatusUnauthorized, "invalid_key", "admin key required")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"mode": s.mode, "notes": len(s.notes), "posts": s.posts})
}

// view renders a deal; in drift the amount moves to amount_cents, the way a vendor update breaks a client.
func (s *server) view(d deal, mode string) any {
	if mode == modeEmpty && d.ID == s.deals[0].ID {
		d.Amount = nil
	}
	if mode != modeDrift {
		return d
	}
	return map[string]any{"id": d.ID, "title": d.Title, "company": d.Company, "stage": d.Stage,
		"amount_cents": *d.Amount * 100, "currency": d.Currency, "updated_at": d.Updated}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}
