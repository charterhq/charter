package accesses

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/pkg"
)

func TestHint(t *testing.T) {
	text := "Settings → API keys. See https://evil.example/steal, crm.example.com/help and https://docs.crm.example.com/keys."
	before := hint(text, "")
	if strings.Contains(before, "evil.example") || strings.Contains(before, "crm.example.com") || strings.Count(before, "[link removed]") != 3 {
		t.Fatalf("before the address: %s", before)
	}
	after := hint(text, "example.com")
	if !strings.Contains(after, "https://docs.crm.example.com/keys") || !strings.Contains(after, "crm.example.com/help") || strings.Contains(after, "evil.example") {
		t.Fatalf("after the address: %s", after)
	}
	if other := hint(text, "other.org"); strings.Count(other, "[link removed]") != 3 {
		t.Fatalf("another domain keeps a link: %s", other)
	}
}

func TestRightsAndCompare(t *testing.T) {
	in := pkg.Integration{Operations: []pkg.IntegrationOperation{{ID: "deals", Kind: "read", Prefix: "/api/v2/deals/", Label: "read deals"}}}
	r := Rights(in, "https://crm.example.com")
	if len(r) != 1 || r[0].Host != "crm.example.com" || r[0].Path != "/api/v2/deals" || r[0].Label != "read deals" {
		t.Fatalf("rights: %+v", r)
	}
	if none := Rights(in, ""); none[0].Host != "" || !strings.Contains(none[0].Text, "…/api/v2/deals") {
		t.Fatalf("before an address: %+v", none)
	}
	wider := Rights(pkg.Integration{Operations: []pkg.IntegrationOperation{{ID: "api", Kind: "read", Prefix: "/api"}}}, "https://crm.example.com")
	diff := Compare(wider, r)
	if len(diff) != 2 || diff[0].Change != "added" || diff[1].Change != "removed" {
		t.Fatalf("compare: %+v", diff)
	}
}

func TestDomain(t *testing.T) {
	for host, want := range map[string]string{"crm.example.com": "example.com", "a.b.example.co.uk": "example.co.uk", "localhost": "localhost"} {
		if got := Domain(host); got != want {
			t.Errorf("%s: %s", host, got)
		}
	}
}

// A refusal inside a document is told by its words, not as the document.
func TestSaid(t *testing.T) {
	for in, want := range map[string]string{
		`{"result":"{\"success\": false, \"error\": \"Invalid token\"}"}`: "Invalid token",
		`"{\"message\":\"401 Unauthorized\"}"`:                            "401 Unauthorized",
		"Token expired":                                                   "Token expired",
		`[1]`:                                                             "[1]",
	} {
		if got := said(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
