// Package netguard is the HTTP client of the core for addresses an owner of an agent entered: it
// never reaches the internal network of the installation unless the installation allows it.
//
// The check runs on every connection, after the name is resolved, for every address tried: a name that
// resolves to a public address when the access is entered and to 127.0.0.1 later (DNS rebinding) is
// refused at the second connection. No proxy of the environment is used: through a proxy the check
// would see the proxy, not the target.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrPrivate is a connection to an address the policy keeps the core away from.
var ErrPrivate = errors.New("netguard: the address is in a private or internal network")

// Policy is what the installation allows owners to reach (section owners of the integrations file).
type Policy struct {
	// PrivateNetworks are networks allowed although they are private: CIDR.
	PrivateNetworks []string
	// Ports are allowed besides 443 (and 80 with AllowHTTP).
	Ports []int
	// AllowHTTP lets http:// addresses.
	AllowHTTP bool
}

// denied are the networks no access reaches unless the policy allows them.
var denied = func() []netip.Prefix {
	var out []netip.Prefix
	for _, c := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "64:ff9b::/96", "100::/64", "2001:db8::/32", "2001::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()

// Allowed says whether the policy lets the core connect to the address.
func (p Policy) Allowed(ip netip.Addr) bool {
	// ::ffff:127.0.0.1 is 127.0.0.1; a prefix never contains an address with a zone (fe80::1%eth0)
	ip = ip.Unmap().WithZone("")
	for _, c := range p.PrivateNetworks {
		if pre, err := netip.ParsePrefix(c); err == nil && pre.Contains(ip) {
			return true
		}
	}
	for _, d := range denied {
		if d.Contains(ip) {
			return false
		}
	}
	return ip.IsValid()
}

// PortAllowed says whether the policy lets the port of an address.
func (p Policy) PortAllowed(scheme string, port int) bool {
	switch {
	case scheme == "https" && port == 443, scheme == "http" && p.AllowHTTP && port == 80:
		return true
	}
	return slices.Contains(p.Ports, port)
}

// Problems of an address an owner enters.
var (
	ErrScheme   = errors.New("netguard: the address is not https")
	ErrUserinfo = errors.New("netguard: the address has a user name or password in it")
	ErrLiteral  = errors.New("netguard: the address is an IP address, not a name")
	ErrPort     = errors.New("netguard: the port is not allowed")
)

// Origin checks an address a person entered and gives its origin scheme://host[:port] and host. The
// address may carry a path (a page of the system the person copied from the browser); it is dropped.
func (p Policy) Origin(raw string) (origin, host string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("netguard: not an address: %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && p.AllowHTTP) {
		return "", "", ErrScheme
	}
	if u.User != nil {
		return "", "", ErrUserinfo
	}
	host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return "", "", ErrLiteral
	}
	port := 443
	if scheme == "http" {
		port = 80
	}
	if s := u.Port(); s != "" {
		if port, err = strconv.Atoi(s); err != nil || port < 1 || port > 65535 {
			return "", "", ErrPort
		}
	}
	if !p.PortAllowed(scheme, port) {
		return "", "", ErrPort
	}
	origin = scheme + "://" + host
	if (scheme == "https" && port != 443) || (scheme == "http" && port != 80) {
		origin += ":" + strconv.Itoa(port)
	}
	return origin, host, nil
}

// Resolve resolves a host and says whether the policy lets every address of it: an access is refused
// at once when its name points into a private network.
func (p Policy) Resolve(ctx context.Context, r *net.Resolver, host string) error {
	if r == nil {
		r = net.DefaultResolver
	}
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if !p.Allowed(a) {
			return ErrPrivate
		}
	}
	return nil
}

// Client is an HTTP client that checks every address it connects to and never follows a redirect.
// Resolver is for tests; nil is the system resolver.
func (p Policy) Client(timeout time.Duration, resolver *net.Resolver) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Resolver: resolver,
		ControlContext: func(_ context.Context, network, address string, _ syscall.RawConn) error {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !p.Allowed(ip) {
				return ErrPrivate
			}
			n, _ := strconv.Atoi(port)
			if !p.PortAllowed("https", n) && !p.PortAllowed("http", n) {
				return ErrPort
			}
			return nil
		}}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: tr, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
