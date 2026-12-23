package integration

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// MaxFileBytes bounds an integrations file.
const MaxFileBytes = 1 << 20

// Problem is one thing wrong with a file: where and what.
type Problem struct {
	Path string `json:"path"`
	Msg  string `json:"msg"`
}

// Error is a refusal of apply: an HTTP status, a code clients tell apart, the problems of the file and
// what else the caller should see (the objects a prune would remove).
type Error struct {
	Status   int
	Code     string
	Msg      string
	Problems []Problem
	Extra    map[string]any
}

func (e *Error) Error() string {
	if len(e.Problems) == 0 {
		return e.Msg
	}
	parts := make([]string, 0, len(e.Problems))
	for _, p := range e.Problems {
		parts = append(parts, p.Path+": "+p.Msg)
	}
	return e.Msg + ": " + strings.Join(parts, "; ")
}

func refuse(status int, code, msg string, problems ...Problem) *Error {
	return &Error{Status: status, Code: code, Msg: msg, Problems: problems}
}

// File is an integrations file as written.
type File struct {
	APIVersion string       `yaml:"apiVersion"`
	Kind       string       `yaml:"kind"`
	Metadata   FileMeta     `yaml:"metadata"`
	Secrets    []FileSecret `yaml:"secrets"`
	Servers    []FileServer `yaml:"mcp_servers"`
	Access     []FileAccess `yaml:"access"`
	// SkillSources are git repositories with skills packages name by tag.
	SkillSources []FileSkillSource `yaml:"skill_sources"`
	// Scripts are the pools of script runners.
	Scripts FileScripts `yaml:"scripts"`
	// Endpoints are HTTP systems package scripts read through the core.
	Endpoints []FileEndpoint `yaml:"http_endpoints"`
	// Owners is what owners of agents may do with integrations of their packages (spec 019).
	Owners *FileOwners `yaml:"owners"`
	// Systems are what owners connect their agents to with keys of their own.
	Systems []FileSystem `yaml:"systems"`
	// LinksFor are the agents that read links people give with the key of who gave them; without it the builder.
	LinksFor *[]string `yaml:"links_for"`
}

// FileOwners lets owners of agents enter accesses to integrations of their packages and bounds them.
type FileOwners struct {
	Enabled bool `yaml:"enabled"`
	Hosts   struct {
		Allow []string `yaml:"allow"`
		Deny  []string `yaml:"deny"`
	} `yaml:"hosts"`
	PrivateNetworks []string `yaml:"private_networks"`
	Ports           []int    `yaml:"ports"`
	AllowHTTP       bool     `yaml:"allow_http"`
	GeneratedPool   string   `yaml:"generated_pool"`
	Changes         bool     `yaml:"changes"`
}

// FileSkillSource is a skill source of the file: a git repository read over HTTP(S).
type FileSkillSource struct {
	Name   string        `yaml:"name"`
	URL    string        `yaml:"url"`
	Auth   FileSkillAuth `yaml:"auth"`
	Agents Agents        `yaml:"agents"`
}

// FileSkillAuth is how the core reads a skill source: none, or basic with a user name and a secret
// (a token of a git server goes as the password).
type FileSkillAuth struct {
	Type     string `yaml:"type"`
	Username string `yaml:"username"`
	Secret   string `yaml:"secret"`
}

// FileMeta names the source of the file.
type FileMeta struct {
	ID string `yaml:"id"`
}

// FileSecret is a secret of the file.
type FileSecret struct {
	Name   string `yaml:"name"`
	Ref    string `yaml:"ref"`
	Origin string `yaml:"origin"`
}

// FileServer is an MCP server of the file.
type FileServer struct {
	Name           string              `yaml:"name"`
	URL            string              `yaml:"url"`
	Refs           Refs                `yaml:"refs"`
	Naming         *FileNaming         `yaml:"naming"`
	Auth           FileAuth            `yaml:"auth"`
	Read           map[string][]string `yaml:"read"`
	Agents         Agents              `yaml:"agents"`
	CallTimeout    string              `yaml:"call_timeout"`
	MaxResultBytes *int                `yaml:"max_result_bytes"`
	ListTTL        string              `yaml:"list_ttl"`
}

// FileNaming is how a server names functions.
type FileNaming struct {
	Separator string `yaml:"separator"`
}

// FileAuth is the auth of a server as written.
type FileAuth struct {
	Type     string `yaml:"type"`
	Header   string `yaml:"header"`
	Scheme   string `yaml:"scheme"`
	Secret   string `yaml:"secret"`
	Fallback string `yaml:"fallback"`
}

// FileAccess is an access of the file.
type FileAccess struct {
	Agent     string   `yaml:"agent"`
	Server    string   `yaml:"server"`
	Ref       string   `yaml:"ref"`
	Functions []string `yaml:"functions"`
	Via       string   `yaml:"via"`
	Approval  string   `yaml:"approval"`
	InShadow  bool     `yaml:"in_shadow"`
}

// Refs is "*" (a gateway) or a list of refs.
type Refs struct {
	All  bool
	List []string
	Set  bool
}

func (r *Refs) UnmarshalYAML(n *yaml.Node) error {
	r.Set = true
	if n.Kind == yaml.ScalarNode {
		if n.Value != "*" {
			return fmt.Errorf(`line %d: refs is "*" or a list of refs`, n.Line)
		}
		r.All = true
		return nil
	}
	return n.Decode(&r.List)
}

// Agents is "*" (every agent, also when the key is missing) or a list ([] is nobody).
type Agents struct {
	Any  bool
	List []string
	Set  bool
}

func (a *Agents) UnmarshalYAML(n *yaml.Node) error {
	a.Set = true
	if n.Kind == yaml.ScalarNode {
		if n.Value != "*" {
			return fmt.Errorf(`line %d: agents is "*" or a list of agent names`, n.Line)
		}
		a.Any = true
		return nil
	}
	a.List = []string{}
	return n.Decode(&a.List)
}

// futureKeys are keys of later specs: refused before anything else, so nobody thinks they work.
var futureKeys = []string{"model_providers", "model_classes", "channels"}

// knownKeys are the top-level keys of this version.
var knownKeys = []string{"apiVersion", "kind", "metadata", "secrets", "mcp_servers", "access", "skill_sources", "scripts", "http_endpoints", "owners", "systems", "links_for"}

// ParseFile reads an integrations file strictly: a key of a later spec is "unsupported", an unknown key
// or a value of a wrong type is "invalid".
func ParseFile(body []byte) (*File, error) {
	if len(body) > MaxFileBytes {
		return nil, refuse(http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the file is larger than %d bytes", MaxFileBytes))
	}
	var top map[string]yaml.Node
	if err := yaml.Unmarshal(body, &top); err != nil {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "the file is not YAML", Problem{Path: "", Msg: yamlMsg(err)})
	}
	var future, unknown []Problem
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case slices.Contains(futureKeys, k):
			future = append(future, Problem{Path: k, Msg: "not supported by this core version"})
		case !slices.Contains(knownKeys, k):
			unknown = append(unknown, Problem{Path: k, Msg: "unknown key"})
		}
	}
	if len(future) > 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "unsupported", "the file has keys this core version does not support", future...)
	}
	if len(unknown) > 0 {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "the integrations file has problems", unknown...)
	}
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	var f File
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, refuse(http.StatusUnprocessableEntity, "invalid", "the integrations file has problems", Problem{Path: "", Msg: yamlMsg(err)})
	}
	return &f, nil
}

// yamlMsg is a YAML error without the prefix of the library.
func yamlMsg(err error) string {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	return strings.ReplaceAll(msg, "unmarshal errors:\n  ", "")
}
