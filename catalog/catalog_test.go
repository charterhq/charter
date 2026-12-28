package catalog_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/charterhq/charter/catalog"
	"github.com/charterhq/charter/internal/integration"
	"github.com/charterhq/charter/internal/netguard"
	"github.com/charterhq/charter/internal/oauth"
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
			if e.Auth != nil || e.Hint != nil || e.SignIn == nil {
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
			if in.Returns != "" && in.Returns != catalog.ReturnsHTTPS || in.Revoke != "" && !strings.HasPrefix(in.Revoke, "https://") || (in.As == catalog.AsApp) != (in.App != nil) {
				t.Errorf("%s: returns %q, as %s, app %v", e.Name, in.Returns, in.As, in.App)
			}
			for own, word := range in.Errors {
				if oauth.Code(word) == "" {
					t.Errorf("%s: %s is %s, which the protocol has not", e.Name, own, word)
				}
			}
			if in.App != nil {
				// the application has to know the address of Charter and the rights that are asked for
				knows := false
				for _, st := range in.App.Steps {
					said("step", &st.Text)
					knows = knows || st.Callback
					if st.Open == nil {
						continue
					}
					u, err := url.Parse(st.Open.At("https://charter.example.com/back"))
					if err != nil || u.Scheme != "https" {
						t.Errorf("%s: %v %v", e.Name, u, err)
						continue
					}
					if filled := u.Query().Encode(); strings.Contains(filled, url.QueryEscape("https://charter.example.com/back")) {
						knows = true
						for _, right := range in.Scopes {
							if !strings.Contains(filled, url.QueryEscape(`"`+right+`"`)) {
								t.Errorf("%s: the application is made without %s", e.Name, right)
							}
						}
					}
				}
				if !knows {
					t.Errorf("%s: no step gives the address of Charter", e.Name)
				}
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

func TestForeign(t *testing.T) {
	for _, c := range []struct {
		system, issuer, page string
		want                 bool
	}{
		{"https://mcp.linear.app/mcp", "https://mcp.linear.app", "https://linear.app/authorize", false},
		{"https://eu.linear.app/mcp", "https://mcp.linear.app", "https://mcp.linear.app/authorize", false}, // another address of the same owner
		{"https://ai.todoist.net/mcp", "https://todoist.com", "https://todoist.com/oauth", false},
		{"https://evil.example/mcp", "https://mcp.linear.app", "https://mcp.linear.app/authorize", true},
		{"https://evil.example/mcp", "https://evil.example", "https://MCP.linear.app./authorize", true}, // its own server, the page of another
		{"https://mcp.linear.app.evil.example/mcp", "https://mcp.linear.app/", "", true},
		{"https://own.example/mcp", "https://login.own.example", "https://login.own.example/authorize", false},
		{"http://127.0.0.1:1/mcp", "http://127.0.0.1:1", "http://127.0.0.1:1/authorize", false},
	} {
		if got, err := catalog.Foreign(c.system, c.issuer, c.page); err != nil || got != c.want {
			t.Errorf("%s at %s, %s: %v %v", c.system, c.issuer, c.page, got, err)
		}
	}
}

// An entry is not foreign to its own server.
func TestEntriesAreNotForeign(t *testing.T) {
	list, err := catalog.Entries()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.SignIn == nil || e.SignIn.Issuer == "" {
			continue
		}
		if bad, _ := catalog.Foreign(e.URL, e.SignIn.Issuer); bad {
			t.Errorf("%s", e.Name)
		}
	}
}
