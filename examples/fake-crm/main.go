// Command fake-crm is a made-up CRM for tests and the stand: deals and notes behind a bearer key.
//
// It stands in for a system Charter has never seen, so an integrator can be checked end to end without
// a real service. Modes switched through /_admin/mode break it the ways real systems break: a field
// renamed or empty, the key revoked, a server error, a redirect to another origin, a connection dropped after the
// request was taken.
//
//	FAKE_CRM_KEY=demo-key-0123456789 go run ./examples/fake-crm -listen :8099
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
)

func main() {
	listen := flag.String("listen", ":8099", "address to listen on")
	deals := flag.Int("deals", 5, "how many deals it has, 5 at least")
	flag.Parse()
	key := os.Getenv("FAKE_CRM_KEY")
	if key == "" {
		key = "demo-key-0123456789"
	}
	admin := os.Getenv("FAKE_CRM_ADMIN_KEY")
	if admin == "" {
		admin = "admin-key-0123456789"
	}
	s := newServer(key, admin)
	s.more(*deals)
	log.Printf("fake-crm on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, s))
}
