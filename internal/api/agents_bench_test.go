package api_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/api"
	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/journal"
	"github.com/charterhq/charter/internal/tenant"
)

// BenchmarkAgentsList measures GET /v1/agents (spec 012, T011) on a stand filled by journalgen:
//
//	journalgen -url $URL -runs 50000 -agents 50 -days 30 -section examples/ticket-triage
//	CHARTER_BENCH_DATABASE_URL=$URL go test ./internal/api -run '^$' -bench AgentsList -benchtime 200x
//
// It hands agent-01 to one account and the next 40 agents to another, as journalgen -measure -owners
// does, and reports the p95 of the platform and of an owner of 1 and of 40 agents (the bar: 150 ms) and
// of the page of one agent with its nodes (the bar: 100 ms).
func BenchmarkAgentsList(b *testing.B) {
	url := os.Getenv("CHARTER_BENCH_DATABASE_URL")
	if url == "" {
		b.Skip("CHARTER_BENCH_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, url, 8)
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()
	jp, err := db.OpenJournal(ctx, url)
	if err != nil {
		b.Fatal(err)
	}
	defer jp.Close()
	owners := map[string]uuid.UUID{}
	for _, name := range []string{"bench-one", "bench-many"} {
		var id uuid.UUID
		if err := pool.QueryRow(tenant.System(ctx, tenant.Login), `INSERT INTO accounts (issuer, subject, username) VALUES ('bench', $1, $1)
			ON CONFLICT (issuer, subject) DO UPDATE SET username = excluded.username RETURNING id`, name).Scan(&id); err != nil {
			b.Fatal(err)
		}
		owners[name] = id
	}
	if _, err := pool.Exec(ctx, `
		UPDATE agents a SET owner_id = CASE WHEN o.k = 1 THEN $1::uuid WHEN o.k <= 41 THEN $2::uuid ELSE a.owner_id END
		FROM (SELECT name, row_number() OVER (ORDER BY name) AS k FROM agents) o WHERE o.name = a.name`,
		owners["bench-one"], owners["bench-many"]); err != nil {
		b.Fatal(err)
	}
	tokens := map[string]string{"platform-token": "ops", "one-token": "bench-one-ci", "many-token": "bench-many-ci"}
	for tok, owner := range map[string]string{"bench-one-ci": "bench-one", "bench-many-ci": "bench-many"} {
		if _, err := pool.Exec(ctx, `INSERT INTO api_token_owners (name, account_id, bound_by)
			VALUES ($1, $2, $2) ON CONFLICT (name) DO UPDATE SET account_id = excluded.account_id`, tok, owners[owner]); err != nil {
			b.Fatal(err)
		}
	}
	s := &api.Server{Pool: pool, Journal: journal.New(jp, journal.Options{}), Tokens: tokens,
		Platform: map[string]bool{"ops": true}, Log: slog.New(slog.DiscardHandler)}
	h := s.Handler()
	for _, who := range []struct{ name, token, path string }{{"platform", "platform-token", "/v1/agents"}, {"owner-1", "one-token", "/v1/agents"},
		{"owner-40", "many-token", "/v1/agents"}, {"page", "platform-token", "/v1/agents/agent-02"}} {
		b.Run(who.name, func(b *testing.B) {
			var ms []float64
			for b.Loop() {
				req := httptest.NewRequest("GET", who.path, nil)
				req.Header.Set("Authorization", "Bearer "+who.token)
				rec := httptest.NewRecorder()
				t := time.Now()
				h.ServeHTTP(rec, req)
				ms = append(ms, float64(time.Since(t).Microseconds())/1000)
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state"`) {
					b.Fatalf("%s: %d %.200s", who.name, rec.Code, rec.Body.String())
				}
			}
			slices.Sort(ms)
			b.ReportMetric(ms[len(ms)*95/100], "p95_ms")
		})
	}
}
