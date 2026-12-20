package scripts

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// A path the proxy lets through, decoded once, is valid UTF-8 and has no dot segments, also before path
// parameters ("..;"), no empty segment but a trailing
// slash, no backslash or control character and nothing left to decode; the URL the core builds from it
// stays on the origin.
func FuzzCheckPath(f *testing.F) {
	for _, s := range []string{"/api/ok", "/a/../b", "/a/%2e%2e/b", "/a/%252e%252e/b", "/a/..;/b", "/a/%2e%2e;x/b", "/a/%c0%ae%c0%ae/b", "//x", "/a%2fb", "/a/./b", "/a//b", "/a/", "/%41", "/a%20b", "/@evil.example.com", "/a?b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		path, reason := checkPath(raw)
		if reason != "" {
			return
		}
		segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
		for i, s := range segs {
			if s, _, _ = strings.Cut(s, ";"); s == "." || s == ".." || (s == "" && i != len(segs)-1) {
				t.Fatalf("%q passed as %q", raw, path)
			}
		}
		if !utf8.ValidString(path) || strings.ContainsAny(path, "\\") || hasControl(path) || stillEncoded(path) || !strings.HasPrefix(path, "/") {
			t.Fatalf("%q passed as %q", raw, path)
		}
		u, err := url.Parse("https://wiki.example.com:443" + raw)
		if err == nil && u.Host != "wiki.example.com:443" {
			t.Fatalf("%q moves the request to %q", raw, u.Host)
		}
	})
}
