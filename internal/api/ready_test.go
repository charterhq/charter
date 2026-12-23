package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/testdb"
)

// Ready is about requests, healthy about the process: without its database a core lives and takes none.
func TestReady(t *testing.T) {
	pool := testdb.New(t)
	leaving := ""
	h := (&Server{Pool: pool, Leaving: func() string { return leaving }}).Handler()
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, why := get("/readyz"); code != 200 {
		t.Fatalf("%d %s", code, why)
	}
	leaving = "draining"
	if code, why := get("/readyz"); code != 503 || why != "draining" {
		t.Fatalf("%d %s", code, why)
	}
	leaving = ""
	pool.Close()
	if code, why := get("/readyz"); code != 503 || why != "database_unavailable" {
		t.Fatalf("%d %s", code, why)
	}
	if code, _ := get("/healthz"); code != 200 {
		t.Fatalf("health %d", code)
	}
}
