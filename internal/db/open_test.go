package db_test

import (
	"os"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/tenant"
)

// The main pool is big enough for the workers, unless the URL sizes it.
func TestOpenAtLeast(t *testing.T) {
	url := os.Getenv("CHARTER_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CHARTER_TEST_DATABASE_URL is not set")
	}
	ctx := tenant.Background()
	for _, tc := range []struct {
		url     string
		atLeast int
		want    func(int32) bool
	}{
		{url, 0, func(n int32) bool { return n >= 4 && n < 1000 }},
		{url, 1000, func(n int32) bool { return n == 1000 }},
		{url + map[bool]string{true: "&", false: "?"}[strings.Contains(url, "?")] + "pool_max_conns=3", 1000, func(n int32) bool { return n == 3 }},
	} {
		pool, err := db.Open(ctx, tc.url, tc.atLeast)
		if err != nil {
			t.Fatal(err)
		}
		if n := pool.Config().MaxConns; !tc.want(n) {
			t.Errorf("atLeast %d, %s: MaxConns %d", tc.atLeast, tc.url, n)
		}
		pool.Close()
	}
}
