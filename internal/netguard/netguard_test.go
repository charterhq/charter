package netguard_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/tenant"
)

func TestAllowed(t *testing.T) {
	var p netguard.Policy
	for addr, want := range map[string]bool{
		"93.184.215.14": true, "2606:2800:21f:cb07:6820:80da:af6b:8b2c": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.5.5": false, "192.168.1.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false, "::1": false, "fd00::1": false, "fe80::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "::": false,
		"fe80::1%eth0": false, "2002:a00:1::1": false, "2001:0:4136:e378::1": false,
	} {
		if got := p.Allowed(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
	p.PrivateNetworks = []string{"10.20.0.0/16"}
	if !p.Allowed(netip.MustParseAddr("10.20.3.4")) || p.Allowed(netip.MustParseAddr("10.21.0.1")) {
		t.Error("an allowed private network")
	}
}

func TestOrigin(t *testing.T) {
	var p netguard.Policy
	for raw, want := range map[string]string{
		"https://CRM.Example.com/app/deals?x=1": "https://crm.example.com",
		"https://crm.example.com:443/":          "https://crm.example.com",
		" https://crm.example.com. ":            "https://crm.example.com",
	} {
		if o, _, err := p.Origin(raw); err != nil || o != want {
			t.Errorf("%s: %q %v", raw, o, err)
		}
	}
	for raw, want := range map[string]error{
		"http://crm.example.com":        netguard.ErrScheme,
		"ftp://crm.example.com":         netguard.ErrScheme,
		"https://u:p@crm.example.com":   netguard.ErrUserinfo,
		"https://127.0.0.1/":            netguard.ErrLiteral,
		"https://[::1]/":                netguard.ErrLiteral,
		"https://crm.example.com:8443/": netguard.ErrPort,
		"https://crm.example.com:22/":   netguard.ErrPort,
	} {
		if _, _, err := p.Origin(raw); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", raw, err, want)
		}
	}
	p = netguard.Policy{AllowHTTP: true, Ports: []int{8443}}
	if o, _, err := p.Origin("http://crm.example.com/x"); err != nil || o != "http://crm.example.com" {
		t.Errorf("http allowed: %q %v", o, err)
	}
	if o, _, err := p.Origin("https://crm.example.com:8443"); err != nil || o != "https://crm.example.com:8443" {
		t.Errorf("port allowed: %q %v", o, err)
	}
}

// The client checks the address it connects to: a name of the loopback is refused at the connection,
// an allowed network gets through, a redirect is never followed.
func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/away" {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	byName := "http://localhost:" + port

	var p netguard.Policy
	p.AllowHTTP = true
	p.Ports = []int{atoi(port)}
	if _, err := p.Client(5*time.Second, nil).Get(byName + "/"); err == nil || !errors.Is(err, netguard.ErrPrivate) {
		t.Fatalf("loopback by name: %v", err)
	}
	if _, err := p.Client(5*time.Second, nil).Get(srv.URL + "/"); err == nil || !errors.Is(err, netguard.ErrPrivate) {
		t.Fatalf("loopback by address: %v", err)
	}
	p.PrivateNetworks = []string{"127.0.0.0/8", "::1/128"}
	c := p.Client(5*time.Second, nil)
	resp, err := c.Get(byName + "/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("allowed network: %v", err)
	}
	_ = resp.Body.Close()
	resp, err = c.Get(byName + "/away")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("a redirect was followed: %v", err)
	}
	_ = resp.Body.Close()
	p.Ports = nil
	if _, err := p.Client(5*time.Second, nil).Get(byName + "/"); err == nil || !errors.Is(err, netguard.ErrPort) {
		t.Fatalf("a port not allowed: %v", err)
	}
}

func TestResolve(t *testing.T) {
	var p netguard.Policy
	if err := p.Resolve(tenant.Background(), nil, "localhost"); !errors.Is(err, netguard.ErrPrivate) {
		t.Fatalf("localhost: %v", err)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// A server a person adds: a public name by https goes at once, on any port; the rest only once it is allowed.
func TestServer(t *testing.T) {
	for raw, tc := range map[string]struct {
		origin string
		err    error
	}{
		"https://mcp.example.com/mcp":      {"https://mcp.example.com", nil},
		"https://MCP.example.com:8443/mcp": {"https://mcp.example.com:8443", nil},
		"http://mcp.example.com/mcp":       {"http://mcp.example.com", netguard.ErrPlain},
		"http://mcp-tracker:8000/mcp":      {"http://mcp-tracker:8000", netguard.ErrLocal},
		"http://localhost:8000/mcp":        {"http://localhost:8000", netguard.ErrLocal},
		"http://192.168.1.5:8000":          {"http://192.168.1.5:8000", netguard.ErrLocal},
		"http://[::1]:8000":                {"http://[::1]:8000", netguard.ErrLocal},
	} {
		if o, _, _, err := netguard.Server(raw, false); !errors.Is(err, tc.err) || o != tc.origin {
			t.Errorf("%s: %q %v", raw, o, err)
		}
		if o, _, p, err := netguard.Server(raw, true); err != nil || o != tc.origin || !p.Private {
			t.Errorf("%s allowed: %q %v", raw, o, err)
		}
	}
	for raw, want := range map[string]error{
		"http://169.254.169.254/latest": netguard.ErrPrivate, "http://[fd00:ec2::254]/": netguard.ErrPrivate, "http://0.0.0.0:80": netguard.ErrPrivate,
		"http://[2002:7f00:1::]/": netguard.ErrPrivate, "ftp://mcp.example.com": netguard.ErrScheme, "https://u:p@mcp.example.com": netguard.ErrUserinfo,
	} {
		if _, _, _, err := netguard.Server(raw, true); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", raw, err, want)
		}
	}
}

// What nobody opens stays closed whatever is allowed, at the connection too: a name may lead there later.
func TestNever(t *testing.T) {
	for _, p := range []netguard.Policy{{Private: true}, {PrivateNetworks: []string{"0.0.0.0/0", "::/0"}}} {
		for _, addr := range []string{"169.254.169.254", "::ffff:169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "192.0.0.192", "168.63.129.16", "100.100.100.200", "0.0.0.0", "::", "fe80::1", "224.0.0.1"} {
			if p.Allowed(netip.MustParseAddr(addr)) {
				t.Errorf("%s is open", addr)
			}
		}
		for _, addr := range []string{"127.0.0.1", "::1", "10.1.2.3", "192.168.1.5", "fd00::1"} {
			if !p.Allowed(netip.MustParseAddr(addr)) {
				t.Errorf("%s is closed", addr)
			}
		}
	}
	for _, addr := range []string{"64:ff9b::a9fe:a9fe", "64:ff9b:1::a9fe:a9fe", "2002:a9fe:a9fe::1"} {
		if (netguard.Policy{Private: true}).Allowed(netip.MustParseAddr(addr)) {
			t.Errorf("%s carries another address and is open", addr)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	// a public name that leads to the loopback: not without a word of a person
	byName := "http://localhost" + srv.URL[strings.LastIndex(srv.URL, ":"):]
	if _, err := (netguard.Policy{AnyPort: true, AllowHTTP: true}).Client(5*time.Second, nil).Get(byName); !errors.Is(err, netguard.ErrPrivate) {
		t.Fatalf("a name that leads into the loopback: %v", err)
	}
	resp, err := (netguard.Policy{AnyPort: true, AllowHTTP: true, Private: true}).Client(5*time.Second, nil).Get(byName)
	if err != nil {
		t.Fatalf("an allowed address: %v", err)
	}
	_ = resp.Body.Close()
}
