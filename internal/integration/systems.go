package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/charterhq/charter/internal/eventmap"
)

// FileSystem is a system of the file: what an owner connects an agent to with a key of their own.
type FileSystem struct {
	Name  string `yaml:"name"`
	Title string `yaml:"title"`
	// Category and About are how people find the system in the list: what kind of system it is, and one line of what
	// agents do there.
	Category string `yaml:"category"`
	About    string `yaml:"about"`
	// Connector is a description of the system in the library, Variant which kind of it; without mcp the core
	// sends the requests of the functions itself.
	Connector string  `yaml:"connector"`
	Variant   string  `yaml:"variant"`
	MCP       FileMCP `yaml:"mcp"`
	// Tools: all – every function the server shows, besides those described; one that is not described changes the
	// system unless the server says it only reads, and a change always waits for a person.
	Tools     string   `yaml:"tools"`
	Addresses []string `yaml:"addresses"`
	// OwnAddress: an owner enters the address of their system, checked against private networks at every connection.
	OwnAddress bool `yaml:"own_address"`
	// IsolatedKeys: the platform checked that the server never uses the key of one session in another.
	IsolatedKeys bool `yaml:"isolated_keys"`
	// RetriesChanges: the server repeats a change by itself, so its changes stay closed.
	RetriesChanges bool                          `yaml:"retries_changes"`
	Orgs           Orgs                          `yaml:"orgs"`
	Auto           bool                          `yaml:"auto"`
	Auth           FileSystemAuth                `yaml:"auth"`
	Check          FileSystemCall                `yaml:"check"`
	ActsAs         *FileSystemRead               `yaml:"acts_as"`
	Functions      map[string]FileSystemFunction `yaml:"functions"`
	// Links are the addresses of the system the core reads when a person names one.
	Links []FileLink `yaml:"links"`
}

// FileMCP is where the MCP server of a system is. plain_http lets the address be http://: the server
// stands in a network of the installation.
type FileMCP struct {
	URL         string `yaml:"url"`
	PlainHTTP   bool   `yaml:"plain_http"`
	CallTimeout string `yaml:"call_timeout"`
	ListTTL     string `yaml:"list_ttl"`
	// MaxResultBytes bounds an answer the model sees.
	MaxResultBytes *int `yaml:"max_result_bytes"`
}

// FileSystemAuth is what the person enters and the headers it goes in: {key} is a field, {address} the
// address of the system.
type FileSystemAuth struct {
	// Type is header, the default, or none: the server asks for no key, and everybody acts there as one account.
	Type   string `yaml:"type"`
	Hint   string `yaml:"hint"`
	Fields []struct {
		Name   string `yaml:"name"`
		Label  string `yaml:"label"`
		Secret bool   `yaml:"secret"`
	} `yaml:"fields"`
	Headers []struct {
		Name  string `yaml:"name"`
		Value string `yaml:"value"`
		// Basic are the fields of the name and the password of basic authentication, instead of value.
		Basic []string `yaml:"basic"`
	} `yaml:"headers"`
}

// FileSystemCall is a call that proves a key: it works when expect is in the answer.
type FileSystemCall struct {
	Function string         `yaml:"function"`
	Args     map[string]any `yaml:"args"`
	Expect   string         `yaml:"expect"`
}

// FileSystemRead is a call that reads one value.
type FileSystemRead struct {
	Function string         `yaml:"function"`
	Args     map[string]any `yaml:"args"`
	Path     string         `yaml:"path"`
}

// FileSystemFunction is a function of a system: what it changes and what keeps it.
type FileSystemFunction struct {
	Title   string `yaml:"title"`
	Effect  string `yaml:"effect"`
	Undo    bool   `yaml:"undo"`
	Allowed *bool  `yaml:"allowed"`
	Reason  string `yaml:"reason"`
	// ClosedArgs are the arguments nobody may give: a model does not see them.
	ClosedArgs Names          `yaml:"closed_args"`
	Target     Names          `yaml:"target"`
	Expect     string         `yaml:"expect"`
	Recipient  *FileRecipient `yaml:"recipient"`
	// Args are the arguments worth knowing before the system is connected: name and what goes there.
	Args map[string]string `yaml:"args"`
	// Show says, by argument, how the core learns the name of a value people would see as a number.
	Show map[string]Show `yaml:"show"`
	// What the core sends by itself, for a system without mcp: the words and the arguments the model sees, the
	// request and what of the answer it gets.
	Description string                 `yaml:"description"`
	InputSchema map[string]any         `yaml:"input_schema"`
	Request     *SystemRequest         `yaml:"request"`
	Answer      map[string]AnswerField `yaml:"answer"`
	// Creates is the field of Answer with the id of what a change makes.
	Creates string `yaml:"creates"`
}

// FileRecipient is the argument that says who gets a message, and how the core reads its name.
type FileRecipient struct {
	Arg    string `yaml:"arg"`
	Lookup *struct {
		Function string `yaml:"function"`
		Arg      string `yaml:"arg"`
		Path     string `yaml:"path"`
	} `yaml:"lookup"`
}

// Names is one name or a list of them.
type Names []string

func (l *Names) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = Names{n.Value}
		return nil
	}
	return n.Decode((*[]string)(l))
}

// Orgs is "*" (every organization) or a list of slugs; without the key only the default organization.
type Orgs struct {
	Any  bool
	List []string
	Set  bool
}

func (o *Orgs) UnmarshalYAML(n *yaml.Node) error {
	o.Set = true
	if n.Kind == yaml.ScalarNode {
		if n.Value != "*" {
			return fmt.Errorf(`line %d: orgs is "*" or a list of organizations`, n.Line)
		}
		o.Any = true
		return nil
	}
	return n.Decode(&o.List)
}

// What a function does in its system.
const (
	EffectRead   = "read"
	EffectChange = "change"
)

// ReasonRetriesChanges closes the changes of a server that repeats them by itself.
const ReasonRetriesChanges = "retries_changes"

// defaultOrgSlug is the organization a system without orgs is open to.
const defaultOrgSlug = "default"

// System is a system owners connect their agents to. It holds no key and no organization data.
type System struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Title string `json:"title"`
	// Category and About are for the list people choose from.
	Category string `json:"category,omitempty"`
	About    string `json:"about,omitempty"`
	// URL is the MCP server, Origin where the keys may go.
	URL            string        `json:"url"`
	Origin         string        `json:"origin"`
	CallTimeout    time.Duration `json:"call_timeout"`
	ListTTL        time.Duration `json:"list_ttl"`
	MaxResultBytes int           `json:"max_result_bytes"`
	Addresses      []string      `json:"addresses"`
	OwnAddress     bool          `json:"own_address,omitempty"`
	IsolatedKeys   bool          `json:"isolated_keys"`
	RetriesChanges bool          `json:"retries_changes,omitempty"`
	// AnyTool: the functions the server shows are of the system too, described or not.
	AnyTool bool       `json:"any_tool,omitempty"`
	AnyOrg  bool       `json:"any_org"`
	Orgs    []string   `json:"orgs"`
	Auto    bool       `json:"auto"`
	Auth    SystemAuth `json:"auth"`
	Check   SystemCall `json:"check"`
	// ActsAs reads whose key it is; nil – the system does not tell.
	ActsAs    *SystemCall               `json:"acts_as,omitempty"`
	Functions map[string]SystemFunction `json:"functions"`
	// Links are the kinds of addresses the core reads for a person.
	Links []SystemLink `json:"links,omitempty"`
	// Stopped is why people stopped the system for the organization that asks (SystemsOf); nil – it works.
	Stopped *string `json:"-"`
	// Canaries are the reads a package gives to try the system with.
	Canaries []SystemCanary `json:"canaries,omitempty"`
	// Added is set for a system an administrator added for the organization (org_systems).
	Added *OrgSystem `json:"-"`
}

// SystemAuth is what the owner enters and the headers the core puts it in.
type SystemAuth struct {
	// None: the server asks for no key, nobody enters one.
	None    bool           `json:"none,omitempty"`
	Hint    string         `json:"hint,omitempty"`
	Fields  []SystemField  `json:"fields"`
	Headers []SystemHeader `json:"headers"`
}

// SystemField is a field the owner enters.
type SystemField struct {
	Name   string `json:"name"`
	Label  string `json:"label,omitempty"`
	Secret bool   `json:"secret"`
}

// SystemHeader is a header with the fields in braces.
type SystemHeader struct {
	Name  string   `json:"name"`
	Value string   `json:"value,omitempty"`
	Basic []string `json:"basic,omitempty"`
}

// SystemCall is a call of the core to a function that reads, and the path of what it looks for.
type SystemCall struct {
	Function string         `json:"function"`
	Args     map[string]any `json:"args,omitempty"`
	Path     string         `json:"path"`
}

// SystemFunction is a function of a system as the platform marked it.
type SystemFunction struct {
	Title  string `json:"title"`
	Effect string `json:"effect"`
	// Undo: a person easily puts the result back.
	Undo bool `json:"undo,omitempty"`
	// Closed: the installation knows the function and does not let agents call it, for Reason.
	Closed bool   `json:"closed,omitempty"`
	Reason string `json:"reason,omitempty"`
	// ClosedArgs are arguments no call may have.
	ClosedArgs []string `json:"closed_args,omitempty"`
	// Target are the arguments that say what is changed: joined with a slash they are the key of an event.
	Target []string `json:"target,omitempty"`
	// Expect is a path of an answer that says the change is done.
	Expect    string     `json:"expect,omitempty"`
	Recipient *Recipient `json:"recipient,omitempty"`
	// Args are the arguments, by name, and what goes there: a scenario with this action is written by them.
	Args map[string]string `json:"args,omitempty"`
	// Show are the arguments people see by a name: a number says nothing to who is asked.
	Show map[string]Show `json:"show,omitempty"`
	// Request is what the core sends itself; nil – the MCP server of the system does. Description and Schema are
	// what the model sees then, Answer what of the answer it gets.
	Description string                 `json:"description,omitempty"`
	Schema      json.RawMessage        `json:"schema,omitempty"`
	Request     *SystemRequest         `json:"request,omitempty"`
	Answer      map[string]AnswerField `json:"answer,omitempty"`
	// Creates is the field of Answer with the id of what the change makes: a change after it may be of that thing. For a
	// function of a server Answer only names values for the changes after it, the model sees the whole answer.
	Creates string `json:"creates,omitempty"`
	// Listed: only the server names the function; Words are its first words of it and ListedDigest what it showed
	// last. None of them is of the file.
	Listed       bool   `json:"-"`
	Words        string `json:"-"`
	ListedDigest string `json:"-"`
}

// Show is a call that reads and where in its answer the name of a value is: among Items the one whose Match is the value
// has it at Title. A value "{name}" of Args is the argument name of the change. It only shows: what goes to the system
// stays as it is.
type Show struct {
	Function string         `yaml:"function" json:"function"`
	Args     map[string]any `yaml:"args" json:"args,omitempty"`
	Items    string         `yaml:"items" json:"items"`
	Match    string         `yaml:"match" json:"match"`
	Title    string         `yaml:"title" json:"title"`
}

// Call is the arguments of the call for a change with args; false – the change lacks one of them.
func (w Show) Call(args map[string]any) (json.RawMessage, bool) {
	out := make(map[string]any, len(w.Args))
	for k, v := range w.Args {
		if s, ok := v.(string); ok {
			if name, whole := wholeArg(s); whole {
				if v = args[name]; v == nil {
					return nil, false
				}
			}
		}
		out[k] = v
	}
	b, err := json.Marshal(out)
	return b, err == nil
}

// Name is the name of value in an answer of the call; "" – it is not there, or there are several.
func (w Show) Name(answer json.RawMessage, value any) string {
	name := ""
	for _, it := range eventmap.SelectAll(AnswerOf(answer), w.Items) {
		if id, ok := eventmap.Select(it, w.Match); !ok || plainValue(id) == "" || plainValue(id) != plainValue(value) {
			continue
		}
		got, _ := eventmap.Select(it, w.Title)
		s, _ := got.(string)
		s = strings.Join(strings.Fields(s), " ")
		if s == "" || len([]rune(s)) > maxShown || name != "" && name != s {
			return ""
		}
		name = s
	}
	return name
}

// maxShown bounds a name, in runes.
const maxShown = 200

// plainValue is a string or a number as text: a system writes the same id both ways.
func plainValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

// Recipient is the argument with who gets a message; Lookup reads its name, LookupArg takes the value.
type Recipient struct {
	Arg       string      `json:"arg"`
	Lookup    *SystemCall `json:"lookup,omitempty"`
	LookupArg string      `json:"lookup_arg,omitempty"`
}

// Keyless says whether the system is used without a key.
func (s *System) Keyless() bool { return s.Auth.None }

// Allowed says whether owners may let an agent call the function, and why not.
func (s *System) Allowed(function string) (bool, string) {
	f, ok := s.Functions[function]
	if !ok {
		return false, ""
	}
	return s.Open(f)
}

// Open is Allowed of a function that is known.
func (s *System) Open(f SystemFunction) (bool, string) {
	switch {
	case f.Closed:
		return false, f.Reason
	case f.Effect == EffectChange && s.RetriesChanges:
		return false, ReasonRetriesChanges
	}
	return true, ""
}

// AutoAllowed says whether an owner may let the agent make the change without asking: it is easily put
// back and the core can tell its target, or it is a message whose recipient the owner names.
func (s *System) AutoAllowed(function string) bool {
	f := s.Functions[function]
	ok, _ := s.Allowed(function)
	return ok && s.Auto && f.Effect == EffectChange && (f.Undo && len(f.Target) > 0 || f.Recipient != nil)
}

// AutoAllowedAs is AutoAllowed for a function the owner agreed to with a digest: the word of an administrator is about the
// arguments they saw, and another key may be shown others.
func (s *System) AutoAllowedAs(function, digest string) bool {
	return s.AutoAllowed(function) && (!s.OfOrg() || !s.Functions[function].Listed || s.Functions[function].ListedDigest == digest)
}

// FunctionNames are the names of the functions, sorted.
func (s *System) FunctionNames() []string {
	out := make([]string, 0, len(s.Functions))
	for n := range s.Functions {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// OpenTo says whether the organization with the slug may use the system.
func (s *System) OpenTo(slug string) bool { return s.AnyOrg || slices.Contains(s.Orgs, slug) }

// SystemReport is a system of the file as apply reports it.
type SystemReport struct {
	Name    string   `json:"name"`
	Orgs    []string `json:"orgs"`
	Reads   []string `json:"reads"`
	Changes []string `json:"changes"`
	// Auto are the changes an owner may let an agent make without asking.
	Auto   []string `json:"auto"`
	Closed []string `json:"closed"`
	// AllTools: besides these, every function the server shows.
	AllTools bool `json:"all_tools,omitempty"`
}

func (s *System) report() SystemReport {
	r := SystemReport{Name: s.Name, Orgs: s.Orgs, Reads: []string{}, Changes: []string{}, Auto: []string{}, Closed: []string{}, AllTools: s.AnyTool}
	if s.AnyOrg {
		r.Orgs = []string{"*"}
	}
	for _, n := range s.FunctionNames() {
		ok, _ := s.Allowed(n)
		switch {
		case !ok:
			r.Closed = append(r.Closed, n)
		case s.Functions[n].Effect == EffectRead:
			r.Reads = append(r.Reads, n)
		default:
			r.Changes = append(r.Changes, n)
			if s.AutoAllowed(n) {
				r.Auto = append(r.Auto, n)
			}
		}
	}
	return r
}

var (
	fieldRe    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	templateRe = regexp.MustCompile(`\{[^{}]*\}`)
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$`)
)

// DefaultSystemResultBytes bounds an answer of a system: a page of a wiki is larger than an issue.
const DefaultSystemResultBytes = 256 << 10

// AddressField is the name of the address of the system in a header.
const AddressField = "address"

// maxSystemFunctions bounds the functions of a system: the catalog goes into the knowledge of a model.
const maxSystemFunctions = 60

// The bounds of what the list of systems says about each.
const (
	maxCategory = 40
	maxAbout    = 160
)

// validateSystems checks the systems of the file and adds them to the desired registry.
func validateSystems(f *File, d *Desired, maxCall time.Duration, add func(string, string, ...any)) {
	seen := map[string]bool{}
	for i, fs := range f.Systems {
		p := fmt.Sprintf("systems[%d]", i)
		switch {
		case !nameRe.MatchString(fs.Name):
			add(p+".name", "must be [a-z][a-z0-9-]*")
		case fs.Name == ScriptRef || fs.Name == CoreRef:
			add(p+".name", "%s is reserved for the core", fs.Name)
		case seen[fs.Name]:
			add(p+".name", "system %s is named twice", fs.Name)
		}
		seen[fs.Name] = true
		if fs.Connector != "" {
			useConnector(p, &fs, add)
		}
		direct := fs.MCP.URL == ""
		s := &System{Name: fs.Name, Owner: OwnerFile, Title: strings.TrimSpace(fs.Title), URL: fs.MCP.URL, CallTimeout: DefaultCallTimeout,
			ListTTL: DefaultListTTL, MaxResultBytes: DefaultSystemResultBytes, Addresses: []string{}, IsolatedKeys: fs.IsolatedKeys, RetriesChanges: fs.RetriesChanges, Auto: fs.Auto,
			Orgs: []string{}, Functions: map[string]SystemFunction{}}
		if s.Title == "" {
			add(p+".title", "name the system the way people do")
		}
		s.Category, s.About = strings.TrimSpace(fs.Category), strings.TrimSpace(fs.About)
		if utf8.RuneCountInString(s.Category) > maxCategory || strings.ContainsAny(s.Category, "\r\n") {
			add(p+".category", "one line of up to %d characters", maxCategory)
		}
		if utf8.RuneCountInString(s.About) > maxAbout || strings.ContainsAny(s.About, "\r\n") {
			add(p+".about", "one line of up to %d characters", maxAbout)
		}
		s.OwnAddress = fs.OwnAddress
		switch s.AnyTool = fs.Tools == AllTools; {
		case fs.Tools != "" && !s.AnyTool:
			add(p+".tools", "only all, or leave it out")
		case s.AnyTool && direct:
			add(p+".tools", "only with mcp: without a server nothing shows its functions")
		}
		systemServer(p+".mcp", fs.MCP, s, maxCall, add)
		if direct {
			// no server between: a key is in the request of its connection and nowhere else
			s.IsolatedKeys = true
			if len(fs.Addresses) == 0 && !fs.OwnAddress {
				add(p+".addresses", "say where the system is, or own_address: true for owners to enter theirs")
			}
		} else if fs.OwnAddress {
			add(p+".own_address", "an address an owner enters goes with a connector: a server between reaches any network")
		}
		for j, a := range fs.Addresses {
			if u, err := url.Parse(a); err != nil || u.RawQuery != "" || u.Fragment != "" {
				add(fmt.Sprintf("%s.addresses[%d]", p, j), "an address without a query or fragment")
			} else if _, err := Origin(a); err != nil {
				add(fmt.Sprintf("%s.addresses[%d]", p, j), "%v", err)
			} else if a = strings.TrimRight(a, "/"); !slices.Contains(s.Addresses, a) {
				s.Addresses = append(s.Addresses, a)
			}
		}
		switch {
		case !fs.Orgs.Set:
			s.Orgs = []string{defaultOrgSlug}
		case fs.Orgs.Any:
			s.AnyOrg = true
		default:
			for j, o := range fs.Orgs.List {
				if !slugRe.MatchString(o) {
					add(fmt.Sprintf("%s.orgs[%d]", p, j), "the address of an organization: lower-case letters, digits and dashes")
				} else if !slices.Contains(s.Orgs, o) {
					s.Orgs = append(s.Orgs, o)
				}
			}
			sort.Strings(s.Orgs)
		}
		systemAuth(p+".auth", fs.Auth, s, add)
		systemFunctions(p+".functions", fs.Functions, s, add)
		if direct {
			for n, fn := range fs.Functions {
				if len(fn.ClosedArgs) > 0 {
					add(p+".functions."+n+".closed_args", "only with mcp: leave the argument out of input_schema")
				}
			}
			systemRequests(p+".functions", fs.Functions, s, add)
		} else {
			for n, fn := range fs.Functions {
				for _, a := range fn.ClosedArgs {
					if _, named := fn.Args[a]; a == "" || named || slices.Contains(fn.Target, a) || fn.Recipient != nil && fn.Recipient.Arg == a {
						add(p+".functions."+n+".closed_args", "name arguments the function does without: not %q", a)
					}
				}
				if fn.Request != nil || fn.InputSchema != nil {
					add(p+".functions."+n, "request and input_schema are of a system without mcp")
				}
				if fn.Answer != nil && fn.Effect != EffectChange {
					add(p+".functions."+n+".answer", "with mcp only of a change: it names what the changes after it may take")
				} else if fn.Answer != nil {
					checkAnswer(p+".functions."+n+".answer", fn.Answer, add)
					for k, a := range fn.Answer {
						if a.List || a.Fields != nil {
							add(p+".functions."+n+".answer."+k, "with mcp one value: another change cannot take a list")
						}
					}
					f := s.Functions[n]
					f.Answer = fn.Answer
					s.Functions[n] = f
				}
			}
		}
		for n, fn := range s.Functions {
			switch at := p + ".functions." + n + ".creates"; {
			case fn.Creates == "":
			case fn.Effect != EffectChange:
				add(at, "is of a change")
			case !fn.plainAnswer(fn.Creates):
				add(at, "%q is not one value of answer", fn.Creates)
			}
		}
		reads := func(at, function string) {
			if fn, ok := s.Functions[function]; !ok || fn.Effect != EffectRead || fn.Closed {
				add(at, "%q is not an open function to read of the system", function)
			}
		}
		path := func(at, v string) {
			if err := eventmap.CheckPath(v); err != nil {
				add(at, "%v", err)
			}
		}
		if !s.Keyless() || direct || fs.Check.Function != "" || fs.Check.Expect != "" || len(fs.Check.Args) > 0 {
			// without a key the list of the server is enough: there is nothing to prove
			reads(p+".check.function", fs.Check.Function)
			path(p+".check.expect", fs.Check.Expect)
		}
		s.Check = SystemCall{Function: fs.Check.Function, Args: fs.Check.Args, Path: fs.Check.Expect}
		if a := fs.ActsAs; a != nil {
			reads(p+".acts_as.function", a.Function)
			path(p+".acts_as.path", a.Path)
			s.ActsAs = &SystemCall{Function: a.Function, Args: a.Args, Path: a.Path}
		}
		for n, fn := range fs.Functions {
			if fn.Recipient != nil && fn.Recipient.Lookup != nil {
				at := p + ".functions." + n + ".recipient.lookup"
				reads(at+".function", fn.Recipient.Lookup.Function)
				path(at+".path", fn.Recipient.Lookup.Path)
				if fn.Recipient.Lookup.Arg == "" {
					add(at+".arg", "name the argument that takes the recipient")
				}
			}
			for a, w := range fn.Show {
				at := p + ".functions." + n + ".show." + a
				reads(at+".function", w.Function)
				path(at+".items", w.Items)
				path(at+".match", w.Match)
				path(at+".title", w.Title)
				for k, v := range w.Args {
					if s, ok := v.(string); ok && len(fn.Args) > 0 {
						if name, whole := wholeArg(s); whole && fn.Args[name] == "" {
							add(at+".args."+k, "%s is not among args", name)
						}
					}
				}
			}
		}
		validateLinks(p+".links", fs.Links, s, add)
		d.Systems = append(d.Systems, s)
	}
}

func systemServer(p string, m FileMCP, s *System, maxCall time.Duration, add func(string, string, ...any)) {
	u, err := url.Parse(m.URL)
	if m.URL == "" {
		if m.PlainHTTP {
			add(p+".plain_http", "only with url")
		}
	} else if err != nil || u.RawQuery != "" || u.Fragment != "" {
		add(p+".url", "an address without a query or fragment")
	} else if o, err := origin(m.URL, m.PlainHTTP); err != nil {
		add(p+".url", "%v", err)
	} else {
		s.Origin = o
		if m.PlainHTTP && strings.EqualFold(u.Scheme, "https") {
			add(p+".plain_http", "the address is https:// already")
		}
	}
	if m.CallTimeout != "" {
		if dur, err := time.ParseDuration(m.CallTimeout); err != nil || dur < MinCallTimeout || dur > maxCall {
			add(p+".call_timeout", "a duration from 1s to %s (a minute less than a step)", maxCall)
		} else {
			s.CallTimeout = dur
		}
	}
	if n := m.MaxResultBytes; n != nil {
		if *n < MinResultBytes || *n > MaxResultBytes {
			add(p+".max_result_bytes", "from %d to %d", MinResultBytes, MaxResultBytes)
		} else {
			s.MaxResultBytes = *n
		}
	}
	if m.ListTTL != "" {
		if dur, err := time.ParseDuration(m.ListTTL); err != nil || dur < MinListTTL || dur > MaxListTTL {
			add(p+".list_ttl", "a duration from 10s to 1h")
		} else {
			s.ListTTL = dur
		}
	}
}

func systemAuth(p string, a FileSystemAuth, s *System, add func(string, string, ...any)) {
	s.Auth = SystemAuth{Hint: strings.TrimSpace(a.Hint), Fields: []SystemField{}, Headers: []SystemHeader{}}
	switch a.Type {
	case "", AuthHeader:
	case AuthNone:
		if len(a.Fields) > 0 || len(a.Headers) > 0 || a.Hint != "" {
			add(p, "type none: nobody enters a key, so leave out hint, fields and headers")
		}
		// no keys, none to mix
		s.Auth.None, s.Auth.Hint, s.IsolatedKeys = true, "", true
		return
	default:
		add(p+".type", "header or none")
	}
	secrets, used := map[string]bool{}, map[string]bool{}
	for i, fd := range a.Fields {
		at := fmt.Sprintf("%s.fields[%d].name", p, i)
		_, twice := secrets[fd.Name]
		switch {
		case !fieldRe.MatchString(fd.Name) || fd.Name == AddressField:
			add(at, "a field is [a-z][a-z0-9_]*, not %s", AddressField)
		case twice:
			add(at, "field %s is named twice", fd.Name)
		}
		secrets[fd.Name] = fd.Secret
		s.Auth.Fields = append(s.Auth.Fields, SystemField{Name: fd.Name, Label: fd.Label, Secret: fd.Secret})
	}
	key := false
	for i, h := range a.Headers {
		at := fmt.Sprintf("%s.headers[%d]", p, i)
		low := strings.ToLower(h.Name)
		if !tokenRe.MatchString(h.Name) || slices.Contains(badHeads, low) || strings.HasPrefix(low, "proxy-") {
			add(at+".name", "header %q cannot carry a key", h.Name)
		}
		if slices.ContainsFunc(s.Auth.Headers, func(o SystemHeader) bool { return strings.EqualFold(o.Name, h.Name) }) {
			add(at+".name", "header %s is named twice", h.Name)
		}
		if strings.ContainsFunc(h.Value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			add(at+".value", "a header has no control characters")
		}
		for _, n := range h.Basic {
			sec, ok := secrets[n]
			if !ok {
				add(at+".basic", "no field %q", n)
			}
			used[n], key = true, key || sec
		}
		if len(h.Basic) != 0 && (len(h.Basic) != 2 || h.Value != "") {
			add(at+".basic", "the fields of the name and the password, and no value")
		}
		for _, m := range templateRe.FindAllString(h.Value, -1) {
			name := m[1 : len(m)-1]
			sec, ok := secrets[name]
			switch {
			case name == AddressField:
				if len(s.Addresses) == 0 {
					add(at+".value", "{address} needs addresses of the system")
				}
			case !ok:
				add(at+".value", "no field %q", name)
			default:
				used[name], key = true, key || sec
			}
		}
		if strings.ContainsAny(templateRe.ReplaceAllString(h.Value, ""), "{}") {
			add(at+".value", "a field stands in braces: {key}")
		}
		s.Auth.Headers = append(s.Auth.Headers, SystemHeader{Name: h.Name, Value: h.Value, Basic: h.Basic})
	}
	if !key {
		add(p+".headers", "no header carries a secret field")
	}
	for _, f := range s.Auth.Fields {
		if !used[f.Name] {
			add(p+".fields", "field %s is in no header: a person would enter it for nothing", f.Name)
		}
	}
}

func systemFunctions(p string, fns map[string]FileSystemFunction, s *System, add func(string, string, ...any)) {
	if len(fns) == 0 {
		add(p, "name the functions agents may use")
	}
	if len(fns) > maxSystemFunctions {
		add(p, "more than %d functions: name the ones agents need", maxSystemFunctions)
	}
	for n, f := range fns {
		at := p + "." + n
		if !fnRe.MatchString(n) {
			add(at, "%q is not a function name", n)
		}
		if strings.TrimSpace(f.Title) == "" {
			add(at+".title", "say what the function does: people agree to it by these words")
		}
		out := SystemFunction{Title: strings.TrimSpace(f.Title), Effect: f.Effect, Undo: f.Undo, Closed: f.Allowed != nil && !*f.Allowed,
			Reason: strings.TrimSpace(f.Reason), Target: f.Target, Expect: f.Expect, Args: f.Args, ClosedArgs: f.ClosedArgs, Show: f.Show, Creates: f.Creates}
		if out.Reason != "" && !out.Closed {
			add(at+".reason", "only with allowed: false")
		}
		if out.Closed && out.Reason == "" {
			add(at+".reason", "say why agents may not call it: people see it")
		}
		switch f.Effect {
		case EffectRead:
			if f.Undo || len(f.Target) > 0 || f.Expect != "" || f.Recipient != nil || len(f.Show) > 0 {
				add(at, "undo, target, expect, recipient and show are of a change")
			}
		case EffectChange:
			if !out.Closed {
				if f.Expect == "" && f.Request != nil {
					// the status of the answer says that it is done
				} else if f.Expect == "" {
					add(at+".expect", "a path of the answer that says the change is done")
				} else if err := eventmap.CheckPath(f.Expect); err != nil {
					add(at+".expect", "%v", err)
				}
			}
			if len(f.Target) > 0 && f.Recipient != nil {
				add(at, "target and recipient do not go together")
			}
			if slices.Contains(f.Target, "") {
				add(at+".target", "name the arguments that say what is changed")
			}
		default:
			add(at+".effect", "read or change")
		}
		named := func(arg string) bool { _, ok := f.Args[arg]; return len(f.Args) == 0 || ok }
		for a := range f.Show {
			if !named(a) {
				add(at+".show", "%s is not among args", a)
			}
		}
		for _, a := range f.Target {
			if a != "" && !named(a) {
				add(at+".target", "%s is not among args", a)
			}
		}
		if f.Recipient != nil && f.Recipient.Arg != "" && !named(f.Recipient.Arg) {
			add(at+".recipient.arg", "%s is not among args", f.Recipient.Arg)
		}
		if r := f.Recipient; r != nil {
			if r.Arg == "" {
				add(at+".recipient.arg", "name the argument with who gets the message")
			}
			out.Recipient = &Recipient{Arg: r.Arg}
			if r.Lookup != nil {
				out.Recipient.LookupArg = r.Lookup.Arg
				out.Recipient.Lookup = &SystemCall{Function: r.Lookup.Function, Path: r.Lookup.Path}
			}
		}
		s.Functions[n] = out
	}
}

// systemWarnings are what an apply says of systems without stopping it.
func systemWarnings(d *Desired) []string {
	var out []string
	for _, s := range d.Systems {
		if !s.IsolatedKeys {
			out = append(out, fmt.Sprintf("system %s: without isolated_keys only one owner of the installation connects it", s.Name))
		}
		if len(s.Links) > 0 && s.MaxResultBytes < warnLinkBytes {
			out = append(out, fmt.Sprintf("system %s: a text behind a link is cut at max_result_bytes, %d: give it 1 MiB", s.Name, s.MaxResultBytes))
		}
		for _, n := range s.FunctionNames() {
			if f := s.Functions[n]; s.Auto && f.Undo && len(f.Target) == 0 && f.Recipient == nil {
				out = append(out, fmt.Sprintf("system %s: %s names no target, so an agent always asks before it", s.Name, n))
			}
		}
	}
	return out
}

// diffSystems compares the systems of the file with those of the registry.
func diffSystems(d *Desired, cur []*System, res *Result) {
	dx := &res.Diff.Systems
	dx.Added, dx.Changed, dx.Removed = []string{}, []string{}, []string{}
	want := map[string]bool{}
	for _, s := range d.Systems {
		want[s.Name] = true
		i := slices.IndexFunc(cur, func(c *System) bool { return c.Name == s.Name })
		switch {
		case i < 0:
			dx.Added = append(dx.Added, s.Name)
		case systemJSON(cur[i]) != systemJSON(s):
			dx.Changed = append(dx.Changed, s.Name)
		}
	}
	for _, c := range cur {
		if c.Owner == OwnerFile && !want[c.Name] {
			dx.Removed = append(dx.Removed, c.Name)
		}
	}
}

func systemJSON(s *System) string {
	b, _ := json.Marshal(s) // maps marshal with sorted keys
	return string(b)
}

// oneOwner refuses to say of a server that it may mix keys while several owners have it connected.
func oneOwner(ctx context.Context, tx pgx.Tx, d *Desired) error {
	names := []string{}
	for _, s := range d.Systems {
		if !s.IsolatedKeys {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	var mode string
	if err := tx.QueryRow(ctx, `SELECT coalesce(current_setting('charter.mode', true), '')`).Scan(&mode); err != nil {
		return err
	}
	set := func(m string) error {
		_, err := tx.Exec(ctx, `SELECT set_config('charter.mode', $1, true)`, m)
		return err
	}
	if err := set("system"); err != nil { // the rows of every organization, for this one look
		return err
	}
	var taken []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(system), '{}') FROM (SELECT system FROM (
			SELECT system, owner_account, org_id FROM system_connections WHERE state <> 'revoked' UNION SELECT system, account_id, org_id FROM system_keys WHERE state <> 'revoked') o
		WHERE system = ANY($1) AND NOT EXISTS (SELECT 1 FROM org_systems y WHERE y.org_id = o.org_id AND y.name = o.system) GROUP BY system HAVING count(DISTINCT owner_account) > 1) x`, names).Scan(&taken); err != nil {
		return err
	}
	if err := set(mode); err != nil {
		return err
	}
	if len(taken) > 0 {
		return refuse(http.StatusConflict, "several_owners", "several owners have "+strings.Join(taken, ", ")+" connected or keep a key for it: a server that may mix their keys serves one, so all but one delete theirs first")
	}
	return nil
}

func writeSystems(ctx context.Context, tx pgx.Tx, d *Desired, by string) error {
	names := make([]string, 0, len(d.Systems))
	for _, s := range d.Systems {
		names = append(names, s.Name)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM integration_systems WHERE owner = 'file' AND NOT (name = ANY($1))`, names); err != nil {
		return err
	}
	if err := oneOwner(ctx, tx, d); err != nil {
		return err
	}
	for _, s := range d.Systems {
		var orgs []string
		if !s.AnyOrg {
			orgs = append([]string{}, s.Orgs...)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO integration_systems (name, owner, spec, orgs, updated_by) VALUES ($1, 'file', $2, $3, $4)
			ON CONFLICT (name) DO UPDATE SET owner = 'file', spec = $2, orgs = $3, updated_by = $4, updated_at = now()`,
			s.Name, []byte(systemJSON(s)), orgs, by); err != nil {
			return err
		}
	}
	return nil
}

func loadSystems(ctx context.Context, q querier, where string) ([]*System, error) {
	rows, err := q.Query(ctx, `SELECT s.name, s.spec FROM integration_systems s `+where+` ORDER BY s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*System{}
	for rows.Next() {
		var name string
		var spec []byte
		if err := rows.Scan(&name, &spec); err != nil {
			return nil, err
		}
		var s System
		if err := json.Unmarshal(spec, &s); err != nil {
			return nil, fmt.Errorf("system %s: %w", name, err)
		}
		out = append(out, &s)
	}
	return out, rows.Err()
}

// SystemsOf are the systems open to the organization of ctx: its own and those of the file with other names.
func SystemsOf(ctx context.Context, q querier) ([]*System, error) {
	out, err := loadSystems(ctx, q, `WHERE s.orgs IS NULL OR EXISTS (
		SELECT 1 FROM organizations o WHERE o.id = charter_org() AND o.slug = ANY(s.orgs))`)
	if err != nil {
		return nil, err
	}
	if err := attachListed(ctx, q, out); err != nil {
		return nil, err
	}
	own, err := loadOrgSystems(ctx, q, `WHERE o.org_id = charter_org()`)
	if err != nil {
		return nil, err
	}
	if len(own) > 0 {
		out = slices.DeleteFunc(out, func(y *System) bool {
			return slices.ContainsFunc(own, func(o *System) bool { return o.Name == y.Name })
		})
		out = append(out, own...)
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (system) system, reason FROM system_stops s WHERE org = charter_org()
		OR org IS NULL AND NOT EXISTS (SELECT 1 FROM org_systems o WHERE o.org_id = charter_org() AND o.name = s.system) ORDER BY system, org NULLS FIRST`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, why string
		if err := rows.Scan(&name, &why); err != nil {
			return nil, err
		}
		for _, y := range out {
			if y.Name == name {
				y.Stopped = &why
			}
		}
	}
	return out, rows.Err()
}
