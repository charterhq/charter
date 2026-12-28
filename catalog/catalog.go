// Package catalog is the list of MCP servers an administrator adds without looking up their address: which header takes
// the key, which key it is and where to get one. An entry is data, and adding by it goes the same way as adding a server
// by hand, with the same check. The core knows no server by name; one is added by a file here.
package catalog

import (
	"bytes"
	"embed"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/publicsuffix"
)

//go:embed *.yml
var files embed.FS

// Whether a server takes a key.
const (
	KeyRequired = "required"
	KeyOptional = "optional" // it lets in without one too, to less
	KeyNone     = "none"
	KeyPage     = "page" // people sign in on the page of the service, and nobody knows of a key it takes
)

// Words are one text in the languages of the interface.
type Words struct {
	En string `yaml:"en" json:"en"`
	Ru string `yaml:"ru" json:"ru"`
}

// Region is one of the addresses of a server that has several.
type Region struct {
	Title string `yaml:"title" json:"title"`
	URL   string `yaml:"url" json:"url"`
}

// Auth is the header that carries the key, after Prefix when there is one.
type Auth struct {
	Header string `yaml:"header" json:"header"`
	Prefix string `yaml:"prefix" json:"prefix"`
}

// Ask is a header besides the key, the same for everybody in the organization. It is no secret.
type Ask struct {
	Header string `yaml:"header" json:"header"`
	Label  Words  `yaml:"label" json:"label"`
	Hint   Words  `yaml:"hint" json:"hint"`
	// Options are what to choose from, the first one stands; without them the person writes.
	Options []Option `yaml:"options" json:"options,omitempty"`
}

// Option is one value of an Ask.
type Option struct {
	Value string `yaml:"value" json:"value"`
	Title Words  `yaml:"title" json:"title"`
}

// Call is a function of the server with its arguments.
type Call struct {
	Function string         `yaml:"function"`
	Args     map[string]any `yaml:"args"`
}

// How the service of an entry knows Charter when people sign in there.
const (
	AsSelf = "self" // Charter introduces itself
	AsApp  = "app"  // somebody of the organization makes an application there
)

// ReturnsHTTPS: the service sends a browser back to https only, on the computer of the person too.
const ReturnsHTTPS = "https"

// App is how to make an application at a service that lets in only those it knows.
type App struct {
	Steps []Step `yaml:"steps"`
}

// Step is one thing an administrator does there.
type Step struct {
	Text Words `yaml:"text"`
	Open *Link `yaml:"open"`
	// Callback: the address of Charter is entered at this step.
	Callback bool `yaml:"callback"`
}

// Link is a page of the service. {callback} in a value of Query is the address of Charter.
type Link struct {
	URL   string            `yaml:"url"`
	Query map[string]string `yaml:"query"`
}

// At is the link for an address of Charter.
func (l *Link) At(callback string) string {
	if len(l.Query) == 0 {
		return l.URL
	}
	q := url.Values{}
	for k, v := range l.Query {
		q.Set(k, strings.ReplaceAll(v, "{callback}", callback))
	}
	return l.URL + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

// SignIn is a page of the service where a person lets Charter in, instead of a key.
type SignIn struct {
	// Issuer and Resource are what the server says of itself: anything else is another server. Of an entry with several
	// addresses they may be left out where each has its own: they are found out when it is added.
	Issuer   string `yaml:"issuer" json:"-"`
	Resource string `yaml:"resource" json:"-"`
	// Scopes are the rights to ask for, empty – those the server names.
	Scopes []string `yaml:"scopes" json:"-"`
	As     string   `yaml:"as" json:"as"`
	App    *App     `yaml:"app" json:"-"`
	// Returns is what the service wants of the address a browser comes back to, empty – nothing.
	Returns string `yaml:"returns" json:"-"`
	// OwnReturn: the service lets a browser come back to any address under the one the application has, and gives a code for
	// that address only. Each sign-in has its own then.
	OwnReturn bool `yaml:"own_return" json:"-"`
	// Revoke is where the service takes back a token when it does not say so itself: it wants the token of now and nothing else.
	Revoke string `yaml:"revoke" json:"-"`
	// Errors are the words of its own the service refuses with, and what they are in the protocol.
	Errors map[string]string `yaml:"errors" json:"-"`
	// Only: there is no key to paste (KeyPage).
	Only bool `yaml:"-" json:"only,omitempty"`
	// EndsAfter is how many days a sign-in lasts however often it is renewed, 0 – nobody says.
	EndsAfter int `yaml:"ends_after" json:"ends_after,omitempty"`
	// Disconnect is the page of the service where a person takes the access back.
	Disconnect string `yaml:"disconnect" json:"disconnect,omitempty"`
}

// Entry is one server.
type Entry struct {
	Name     string `yaml:"-" json:"name"`
	Title    string `yaml:"title" json:"title"`
	Category string `yaml:"category" json:"category"`
	About    Words  `yaml:"about" json:"about"`
	URL      string `yaml:"url" json:"url,omitempty"`
	// Path is of a server that is inside the product: the person enters the address of theirs, like Example, and the path
	// goes after it. There is no URL then.
	Path    string `yaml:"path" json:"path,omitempty"`
	Example string `yaml:"example" json:"example,omitempty"`
	// Several: one organization may well add it more than once.
	Several bool     `yaml:"several" json:"several,omitempty"`
	Regions []Region `yaml:"regions" json:"regions,omitempty"`
	Key     string   `yaml:"key" json:"key"`
	Auth    *Auth    `yaml:"auth" json:"auth,omitempty"`
	Hint    *Words   `yaml:"hint" json:"hint,omitempty"`
	SignIn  *SignIn  `yaml:"sign_in" json:"sign_in,omitempty"`
	// Note is what has to be done at the service before it lets anybody in.
	Note *Words `yaml:"note" json:"note,omitempty"`
	Asks []Ask  `yaml:"asks" json:"asks,omitempty"`
	// Check is a function that reads, needs no arguments and no rights of its own, and refuses a wrong key: for a server
	// that shows its list to any.
	Check string `yaml:"check" json:"check,omitempty"`
	// Reads is a call that reads and fails when an answer to Asks is wrong: the key says nothing of those.
	Reads *Call `yaml:"reads" json:"-"`
	// Docs is the page of the vendor about the server and its key.
	Docs string `yaml:"docs" json:"docs"`
}

// Entries are the servers of this release by name.
var Entries = sync.OnceValues(read)

// Find is the entry of the name that has the address, nil when there is none.
func Find(name, address string) (*Entry, error) {
	list, err := Entries()
	if err != nil {
		return nil, err
	}
	for i, e := range list {
		if e.Name == name && (e.URL == address || slices.ContainsFunc(e.Regions, func(r Region) bool { return r.URL == address })) {
			return &list[i], nil
		}
	}
	return nil, nil
}

// At is the entry whose server has the address, whatever the system is called: nil when there is none.
func At(address string) (*Entry, error) {
	list, err := Entries()
	if err != nil {
		return nil, err
	}
	for i, e := range list {
		if address != "" && (e.URL == address || slices.ContainsFunc(e.Regions, func(r Region) bool { return r.URL == address })) {
			return &list[i], nil
		}
	}
	return nil, nil
}

// Foreign says that a system sends people to a page of a service of the catalogue and is not of that service: they would see
// a name they know, and what they allow there would go to somebody else. at are the server it names and its page.
func Foreign(system string, at ...string) (bool, error) {
	list, err := Entries()
	if err != nil {
		return false, err
	}
	for _, e := range list {
		if e.SignIn == nil || e.SignIn.Issuer == "" || !slices.ContainsFunc(at, func(a string) bool { return hostOf(a) == hostOf(e.SignIn.Issuer) }) {
			continue
		}
		own := []string{e.URL, e.SignIn.Issuer}
		for _, r := range e.Regions {
			own = append(own, r.URL)
		}
		if !slices.ContainsFunc(own, func(o string) bool { return domainOf(o) == domainOf(system) }) {
			return true, nil
		}
	}
	return false, nil
}

func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// domainOf is what the owner of a host has registered: mcp.example.com and api.example.com are of one owner.
func domainOf(address string) string {
	h := hostOf(address)
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return d
	}
	return h
}

func read() ([]Entry, error) {
	list, err := files.ReadDir(".")
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(list))
	for _, f := range list {
		b, err := files.ReadFile(f.Name())
		if err != nil {
			return nil, err
		}
		e := Entry{Name: strings.TrimSuffix(f.Name(), ".yml")}
		d := yaml.NewDecoder(bytes.NewReader(b))
		d.KnownFields(true)
		if err := d.Decode(&e); err != nil {
			return nil, fmt.Errorf("catalog: %s: %w", f.Name(), err)
		}
		if e.SignIn != nil {
			e.SignIn.Only = e.Key == KeyPage
		}
		out = append(out, e)
	}
	return out, nil
}
