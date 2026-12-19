// Command cmd runs a fake MCP server for the local stand.
//
//	go run ./internal/testmcp/cmd -addr 127.0.0.1:8701 -name jira -read get_issue,search \
//	   -mutating create_issue,delete_issue -keys ticket-triage=tt-key-0123456789 -mode echo-key
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/testmcp"
)

func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8701", "address to listen on")
	name := flag.String("name", "fake", "server name")
	read := flag.String("read", "", "functions to read, comma separated")
	mutating := flag.String("mutating", "", "functions with side effects, comma separated")
	keys := flag.String("keys", "", "agent=key,…; empty checks no key")
	mode := flag.String("mode", "ok", "ok | off | 401 | 403 | redirect=<url> | echo-key | drop-after-call | slow=<duration>")
	gateway := flag.Bool("gateway", false, "name functions <ref><separator><function>, as a gateway does")
	refs := flag.String("refs", "", "refs of the gateway, comma separated")
	sep := flag.String("separator", "-", "separator of gateway names")
	calls := flag.Bool("calls", true, "answer the counter of calls on GET /calls")
	flag.Parse()

	k := map[string]string{}
	for _, pair := range list(*keys) {
		a, v, ok := strings.Cut(pair, "=")
		if !ok {
			fmt.Fprintln(os.Stderr, "-keys: each entry is agent=key")
			os.Exit(2)
		}
		k[a] = v
	}
	s := testmcp.New(testmcp.Config{Name: *name, Read: list(*read), Mutating: list(*mutating), Keys: k, Mode: *mode,
		Gateway: *gateway, Refs: list(*refs), Separator: *sep})
	h := http.Handler(s)
	if !*calls {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/calls" {
				http.NotFound(w, r)
				return
			}
			s.ServeHTTP(w, r)
		})
	}
	log.Printf("fake MCP server %s on http://%s, functions %v", *name, *addr, s.Names())
	srv := &http.Server{Addr: *addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
