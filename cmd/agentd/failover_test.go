package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/db"
	"github.com/charterhq/charter/internal/tenant"
	"github.com/charterhq/charter/internal/testmcp"
)

// road is the way to a server of the test: frozen, it carries nothing and says nothing, like a host that is off.
type road struct {
	addr   string
	frozen atomic.Bool
}

func newRoad(t *testing.T, to string) *road {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	r := &road{addr: ln.Addr().String()}
	carry := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			for r.frozen.Load() {
				time.Sleep(50 * time.Millisecond)
			}
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					err = werr
				}
			}
			if err != nil {
				_, _ = dst.Close(), src.Close()
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				for r.frozen.Load() {
					time.Sleep(50 * time.Millisecond)
				}
				out, err := net.Dial("tcp", to)
				if err != nil {
					_ = in.Close()
					return
				}
				go carry(out, in)
				carry(in, out)
			}()
		}
	}()
	return r
}

func dock(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// pair is a primary and a standby that confirms every write.
type pair struct {
	name    string
	one     *road
	two     *road
	url     string
	promote func()
}

func newPair(t *testing.T) *pair {
	t.Helper()
	p := &pair{name: fmt.Sprintf("charter-failover-%d", time.Now().UnixNano())}
	one, two := p.name+"-one", p.name+"-two"
	dock(t, "network", "create", p.name)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", one, two).Run()
		_ = exec.Command("docker", "network", "rm", p.name).Run()
	})
	port := func(c string) string {
		return strings.Split(dock(t, "port", c, "5432/tcp"), "\n")[0]
	}
	ready := func(c string) {
		t.Helper()
		for i := 0; exec.Command("docker", "exec", c, "psql", "-h", "127.0.0.1", "-U", "charter", "-c", "SELECT 1").Run() != nil; i++ {
			if i > 300 {
				t.Fatalf("%s does not start: %s", c, dock(t, "logs", "--tail", "20", c))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	sql := func(c, q string) { t.Helper(); dock(t, "exec", c, "psql", "-h", "127.0.0.1", "-U", "charter", "-c", q) }
	// a fixed port: a container started again would get another
	free := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		return ln.Addr().String()
	}
	dock(t, "run", "-d", "--name", one, "--network", p.name, "-p", free()+":5432", "-e", "POSTGRES_USER=charter", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:17", "-c", "max_connections=200")
	ready(one)
	dock(t, "exec", one, "sh", "-c", `echo 'host replication all all trust' >> "$PGDATA/pg_hba.conf"`)
	sql(one, "SELECT pg_reload_conf()")
	dock(t, "run", "-d", "--name", two, "--network", p.name, "-p", free()+":5432", "--user", "postgres", "--entrypoint", "bash", "postgres:17", "-c",
		`rm -rf "$PGDATA"/* && pg_basebackup -h `+one+` -U charter -D "$PGDATA" -R -X stream && chmod 700 "$PGDATA" && exec postgres -c max_connections=200`)
	ready(two)
	sql(one, "ALTER SYSTEM SET synchronous_standby_names = '*'")
	sql(one, "SELECT pg_reload_conf()")
	p.one, p.two = newRoad(t, port(one)), newRoad(t, port(two))
	p.url = fmt.Sprintf("postgres://charter@%s,%s/charter?sslmode=disable", p.one.addr, p.two.addr)
	p.promote = func() { sql(two, "SELECT pg_promote()") }
	return p
}

// The primary goes – killed, or silent like a host without power – and the standby becomes the primary; or a single
// server is started again, or the standby goes. The cores find the one that writes and go on by themselves: what was accepted is done,
// and every change is made once. CHARTER_TEST_FAILOVER=1 runs it: it needs docker.
func TestDatabaseFailover(t *testing.T) {
	if os.Getenv("CHARTER_TEST_FAILOVER") == "" {
		t.Skip("CHARTER_TEST_FAILOVER is not set")
	}
	const key = "a-key-of-the-tracker-0123"
	t.Setenv("CHARTER_SECRET_JIRA", key)
	bin := buildCore(t)
	for name, away := range map[string]func(t *testing.T, p *pair) (back func()){
		"killed": func(t *testing.T, p *pair) func() { dock(t, "kill", p.name+"-one"); return p.promote },
		"silent": func(_ *testing.T, p *pair) func() { p.one.frozen.Store(true); return p.promote },
		"started again": func(t *testing.T, p *pair) func() {
			dock(t, "kill", p.name+"-one")
			return func() { dock(t, "start", p.name+"-one") }
		},
		// every write waits for the standby that is gone, until the cluster stops asking for it
		"without its standby": func(t *testing.T, p *pair) func() {
			dock(t, "kill", p.name+"-two")
			return func() {
				for _, q := range []string{"ALTER SYSTEM SET synchronous_standby_names = ''", "SELECT pg_reload_conf()"} {
					dock(t, "exec", p.name+"-one", "psql", "-h", "127.0.0.1", "-U", "charter", "-c", q)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPair(t)
			pool, err := db.Open(context.Background(), p.url, 4)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			if err := db.Migrate(context.Background(), pool); err != nil {
				t.Fatal(err)
			}
			tracker := testmcp.Start(t, testmcp.Config{Mutating: []string{"create_issue"}, Keys: map[string]string{"s": key}, Mode: "slow=300ms"})
			applyTracker(t, pool, tracker.URL)
			model, calls := slowModel(t, 3*time.Second)
			env := []string{"CHARTER_DATABASE_URL=" + p.url, "CHARTER_API_TOKENS=ops:a-token-of-the-test", "CHARTER_PLATFORM=ops",
				"CHARTER_MODEL_URL=" + model, "CHARTER_MODEL_KEY=x", "CHARTER_MODEL=m"}
			var cores [2]*coreProcess
			var doors [2]proxy
			for i := range cores {
				cores[i] = startCore(t, bin, env...)
				doors[i].add(cores[i])
			}
			var accepted, refused atomic.Int64
			var n atomic.Int64
			send := func(i int) error {
				return doors[i].post("/v1/launches/raw?agent=alert-triage&scenario=triage&connection=sre", fmt.Sprintf(`{"n":%d}`, n.Add(1)))
			}
			feed, enough := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			for i := range cores {
				wg.Go(func() {
					for feed.Err() == nil {
						if send(i) == nil {
							accepted.Add(1)
						} else {
							refused.Add(1)
						}
						time.Sleep(300 * time.Millisecond)
					}
				})
			}
			time.Sleep(5 * time.Second)
			back := away(t, p)
			time.Sleep(12 * time.Second) // what a cluster takes to be sure
			back()
			began := time.Now()
			// from now on each core takes an event and is ready within half a minute
			for i := range cores {
				for !cores[i].ready() || send(i) != nil {
					if time.Since(began) > 60*time.Second {
						t.Fatalf("core %d does not come back:\n%s", i, tail(cores[i].text()))
					}
					time.Sleep(100 * time.Millisecond)
				}
				accepted.Add(1)
			}
			took := time.Since(began)
			time.Sleep(5 * time.Second)
			enough()
			wg.Wait()
			count := func(q string) (n int64) {
				t.Helper()
				if err := pool.QueryRow(tenant.Background(), q).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			for end := time.Now().Add(2 * time.Minute); count(`SELECT count(*) FROM runs WHERE state <> 'done'`) > 0 && time.Now().Before(end); {
				time.Sleep(200 * time.Millisecond)
			}
			all := time.Since(began)
			runs, ok := count(`SELECT count(*) FROM runs`), count(`SELECT count(*) FROM runs WHERE status = 'ok'`)
			unknown := count(`SELECT count(*) FROM runs WHERE status = 'failed' AND error LIKE '%unknown%'`)
			changes := int64(tracker.Count("create_issue"))
			t.Logf("both cores work %s after the database is back, every run is over after %s: %d accepted, %d refused, %d runs, %d ok, %d unknown, %d changes, %d calls of the model",
				took.Round(time.Second/10), all.Round(time.Second), accepted.Load(), refused.Load(), runs, ok, unknown, changes, calls.Load())
			if took > 30*time.Second {
				t.Errorf("the cores came back after %s", took)
			}
			if runs < accepted.Load() || ok+unknown != runs {
				var why string
				_ = pool.QueryRow(tenant.Background(), `SELECT coalesce(string_agg(DISTINCT state || ' ' || status || ' ' || error, '; '), '') FROM runs WHERE status <> 'ok'`).Scan(&why)
				t.Errorf("an event was lost or a run did not end well: %s\n%s", why, tail(cores[0].text()))
			}
			if changes < ok || changes > runs {
				t.Errorf("%d changes for %d runs, %d of them ok", changes, runs, ok)
			}
			for i, c := range cores {
				if name == "silent" && !strings.Contains(c.text(), "the connections to the database are cut") {
					t.Errorf("core %d kept its connections to the server that is silent", i)
				}
				select {
				case err := <-c.done:
					t.Errorf("core %d ended: %v", i, err)
				default:
				}
			}
		})
	}
}

func tail(s string) string { return s[max(0, len(s)-3000):] }

var _ = []any{(*pgxpool.Pool)(nil), io.EOF}
