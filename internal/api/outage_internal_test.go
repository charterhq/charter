package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// While the database is away an event is not taken and its sender is asked to come again; a stream of events
// stays open, because nobody has said that its reader may not see it any more.
func TestWhileTheDatabaseIsAway(t *testing.T) {
	away := &pgconn.PgError{Code: "57P01"}
	w := httptest.NewRecorder()
	writeAcceptErr(w, away)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("an event: %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	w = httptest.NewRecorder()
	if writeAcceptErr(w, errors.New("boom")); w.Code != http.StatusInternalServerError {
		t.Errorf("any other error: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(t.Context(), ctxKey{}, Caller{Name: "ops", Kind: KindSystem}))
	s := &Server{}
	for err, want := range map[error]bool{nil: true, error(away): true, errors.New("not found"): false} {
		if got := s.stillVisible(r, "x", func(context.Context, string) error { return err }); got != want {
			t.Errorf("a stream after %v: %v", err, got)
		}
	}
}
