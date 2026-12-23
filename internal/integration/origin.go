package integration

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Origin normalizes the origin of an address: scheme and host in lower case, the host without a
// trailing dot, the port always named. https://x and https://x:443 are one origin. http:// is only for
// localhost and 127.0.0.1. The path of the address is not part of the origin.
func Origin(raw string) (string, error) { return origin(raw, false) }

// origin is Origin; plain lets http:// go to any host: an address the platform marked so.
func origin(raw string, plain bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute http(s) address", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("%q carries a user name or password: keys go in secrets", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	switch scheme {
	case "https":
		if port == "" {
			port = "443"
		}
	case "http":
		if !plain && host != "localhost" && host != "127.0.0.1" {
			return "", fmt.Errorf("%q: http:// is only for localhost and 127.0.0.1, use https://", raw)
		}
		if port == "" {
			port = "80"
		}
	default:
		return "", fmt.Errorf("%q: the scheme is https:// (http:// for localhost)", raw)
	}
	if host == "" {
		return "", fmt.Errorf("%q has no host", raw)
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}

// OriginOnly normalizes an origin written alone: an address without a path, a query or a fragment.
func OriginOnly(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err == nil && (strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "") {
		return "", fmt.Errorf("%q: an origin has no path, query or fragment", raw)
	}
	return Origin(raw)
}
