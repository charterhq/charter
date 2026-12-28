package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
)

// Every entry is a system the core takes as it is: public addresses, a header that may carry a key, words in both
// languages.
func TestEntries(t *testing.T) {
	list, err := catalog.Entries()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		t.Fatal("no entries")
	}
	categories := []string{"tasks", "docs", "code", "chat", "monitoring", "testing", "data", "infrastructure", "search", "business", "automation", "marketing", "design", "people"}
	urls := map[string]string{}
	for _, e := range list {
		said := func(what string, w *catalog.Words) {
			if w == nil || w.En == "" || w.Ru == "" {
				t.Errorf("%s: %s in both languages", e.Name, what)
			}
		}
		said("about", &e.About)
		if !integration.OrgSystemName(e.Name) || !slices.Contains(categories, e.Category) || !strings.HasPrefix(e.Docs, "https://") {
			t.Errorf("%s: the name, the category %q or the docs %q", e.Name, e.Category, e.Docs)
		}
		d := integration.OrgDraft{Name: e.Name, Title: e.Title, Category: e.Category, NoKey: e.Key == catalog.KeyNone, CheckFunction: e.Check, Fixed: map[string]string{}}
		switch e.Key {
		case catalog.KeyNone:
			if e.Auth != nil || e.Hint != nil {
				t.Errorf("%s: a key it does not take", e.Name)
			}
		case catalog.KeyPage:
			if e.Auth != nil || e.Hint != nil || e.SignIn == nil || e.SignIn.As != catalog.AsSelf {
				t.Errorf("%s: people get in by the page alone", e.Name)
			}
		case catalog.KeyRequired, catalog.KeyOptional:
			said("hint", e.Hint)
			if e.Auth == nil {
				t.Errorf("%s: no header for the key", e.Name)
				continue
			}
			d.Header, d.Prefix = e.Auth.Header, e.Auth.Prefix
		default:
			t.Errorf("%s: key %q", e.Name, e.Key)
		}
		if in := e.SignIn; in != nil {
			// the token goes to the server of the entry, and a person sees who asks for it
			one := len(e.Regions) == 0
			if !strings.HasPrefix(in.Issuer, "https://") && (one || in.Issuer != "") || one != (in.Resource != "") || !strings.HasPrefix(e.URL+"/", strings.TrimSuffix(in.Resource, "/")+"/") && one ||
				in.As != catalog.AsSelf && in.As != catalog.AsApp || in.Disconnect != "" && !strings.HasPrefix(in.Disconnect, "https://") || in.EndsAfter < 0 {
				t.Errorf("%s: sign_in %+v", e.Name, *in)
			}
		}
		if e.Note != nil {
			said("note", e.Note)
		}
		if e.Reads != nil && (len(e.Asks) == 0 || e.Reads.Function == "") {
			t.Errorf("%s: a call proves what it asks for besides the key", e.Name)
		}
		for _, a := range e.Asks {
			said("label", &a.Label)
			said("hint", &a.Hint)
			d.Fixed[a.Header] = "acme"
			for _, o := range a.Options {
				said("option", &o.Title)
				d.Fixed[a.Header] = o.Value
			}
		}
		at := []string{e.URL}
		if e.Path != "" {
			if e.URL != "" || len(e.Regions) > 0 || !strings.HasPrefix(e.Path, "/") || strings.HasSuffix(e.Example, "/") {
				t.Errorf("%s: a path after an address like %q, and no address of its own", e.Name, e.Example)
			}
			at[0] = e.Example + e.Path
		}
		for i, r := range e.Regions {
			if i == 0 && r.URL != e.URL {
				t.Errorf("%s: the first region is the address", e.Name)
			}
			if i > 0 {
				at = append(at, r.URL)
			}
		}
		for _, u := range at {
			if by := urls[u]; by != "" {
				t.Errorf("%s: the address of %s", e.Name, by)
			}
			urls[u] = e.Name
			origin, _, _, err := netguard.Server(u, false)
			if err != nil || !strings.HasPrefix(origin, "https://") {
				t.Errorf("%s: %s: %v", e.Name, u, err)
			}
			for _, about := range []string{e.About.En, e.About.Ru} {
				d.URL, d.About = u, about
				if _, field, problem := integration.NewOrgSystem(d, origin); problem != "" {
					t.Errorf("%s: %s: %s", e.Name, field, problem)
				}
			}
		}
	}
}

func TestAt(t *testing.T) {
	e, err := catalog.At("https://mcp.linear.app/mcp")
	if err != nil || e == nil || e.Name != "linear" || e.SignIn == nil {
		t.Fatalf("%+v, %v", e, err)
	}
	for _, u := range []string{"", "https://mcp.linear.app/mcp/", "https://mcp.example.com"} {
		if e, _ := catalog.At(u); e != nil {
			t.Errorf("%q is %s", u, e.Name)
		}
	}
}
