package pkg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/driver"
)

// ScriptRef is the ref of package scripts in the tools of a scenario: script.<name> or script.*.
const ScriptRef = "script"

// CoreRef is the ref of functions of the core the model calls (charter.trial): no server serves it.
const CoreRef = "charter"

// MaxScriptFolder bounds the folder of a script a package may carry; the installation may set less.
const MaxScriptFolder = 2 << 20

var functionName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,55}$`)

// Function is a package script the model calls as a function (spec.functions).
type Function struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	InputSchema json.RawMessage   `json:"input_schema,omitempty"`
	Script      FunctionScript    `json:"script"`
	Runtime     string            `json:"runtime"`
	Argv        []string          `json:"argv,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Endpoints   []string          `json:"endpoints,omitempty"`
	Integration string            `json:"integration,omitempty"`
	Limits      *FunctionLimits   `json:"limits,omitempty"`
}

// FunctionScript names the script: a path in the package, or a path in the folder of a skill of the agent.
type FunctionScript struct {
	Skill string `json:"skill,omitempty"`
	Path  string `json:"path"`
}

// FunctionLimits are limits as written: durations (60s) and sizes (256Mi).
type FunctionLimits struct {
	Timeout string `json:"timeout,omitempty"`
	CPU     string `json:"cpu,omitempty"`
	Memory  string `json:"memory,omitempty"`
	Output  string `json:"output,omitempty"`
}

// checkFunctions checks spec.functions and reads the folders of scripts the package itself carries.
// Scripts of skills of skill sources are attached when the skills are fetched (AddSkills).
func checkFunctions(fsys fs.FS, p *Package, ps *Problems) {
	seen := map[string]bool{}
	for i, f := range p.Agent.Spec.Functions {
		where := fmt.Sprintf("agent.yml spec.functions[%d]", i)
		if !functionName.MatchString(f.Name) {
			ps.add(where, "function name %q: lower-case letters, digits and _, starting with a letter, at most 56", f.Name)
			continue
		}
		if seen[f.Name] {
			ps.add(where, "function %s is named twice", f.Name)
			continue
		}
		seen[f.Name] = true
		if strings.TrimSpace(f.Description) == "" {
			ps.add(where, "function %s needs a description: the model reads it", f.Name)
		}
		if f.Runtime == "" {
			ps.add(where, "function %s needs a runtime", f.Name)
		}
		if len(f.InputSchema) > 0 {
			var schema any
			if err := json.Unmarshal(f.InputSchema, &schema); err != nil {
				ps.add(where, "function %s: input_schema is not JSON: %v", f.Name, err)
			} else if _, problems := refArgs(schema); len(problems) > 0 {
				for _, pr := range problems {
					ps.add(where, "function %s: %s", f.Name, pr)
				}
			}
		}
		for k := range f.Env {
			if strings.HasPrefix(k, "CHARTER_") || k == "" || strings.ContainsAny(k, "=\x00") {
				ps.add(where, "function %s: env %q: names CHARTER_* belong to the core", f.Name, k)
			}
		}
		if _, err := f.limits(); err != nil {
			ps.add(where, "function %s: %v", f.Name, err)
		}
		if !cleanPath(f.Script.Path) {
			ps.add(where, "function %s: script path %q is not a clean relative path", f.Name, f.Script.Path)
			continue
		}
		if path.Dir(f.Script.Path) == "." {
			ps.add(where, "function %s: put the script in a folder (scripts/%s): the whole folder goes with it", f.Name, f.Script.Path)
			continue
		}
		dir := ""
		switch {
		case f.Script.Skill == "":
			dir = "."
		default:
			for _, sf := range p.SkillFiles {
				if sf.Name == f.Script.Skill {
					dir = sf.Path
				}
			}
			if dir == "" {
				if !slices.ContainsFunc(p.SkillRefs, func(r SkillRef) bool { return r.Name == f.Script.Skill }) {
					ps.add(where, "function %s: no skill %s in spec.skills", f.Name, f.Script.Skill)
				}
				continue // a skill of a skill source: its files come when it is fetched
			}
		}
		files, err := readFolder(fsys, path.Join(dir, path.Dir(f.Script.Path)))
		if err != nil {
			ps.add(where, "function %s: %v", f.Name, err)
			continue
		}
		if p.scriptFiles == nil {
			p.scriptFiles = map[string][]driver.ScriptFile{}
		}
		p.scriptFiles[f.Name] = files
	}
}

// attachSkillScripts gives the functions of skills of skill sources the folders of their scripts from
// the fetched skills.
func attachSkillScripts(p *Package, ps *Problems) {
	for i, f := range p.Agent.Spec.Functions {
		if f.Script.Skill == "" || p.scriptFiles[f.Name] != nil {
			continue
		}
		where := fmt.Sprintf("agent.yml spec.functions[%d]", i)
		var sk *SkillFiles
		for j := range p.SkillFiles {
			if p.SkillFiles[j].Name == f.Script.Skill && p.SkillFiles[j].Source != "" {
				sk = &p.SkillFiles[j]
			}
		}
		if sk == nil {
			continue
		}
		dir := path.Dir(f.Script.Path) + "/"
		var files []driver.ScriptFile
		total := 0
		for _, sf := range sk.Folder {
			if !strings.HasPrefix(sf.Path, dir) {
				continue
			}
			if sf.Skipped {
				ps.add(where, "function %s: %s of skill %s is a binary file or a link: a script folder holds text files only", f.Name, sf.Path, sk.Name)
				continue
			}
			total += len(sf.Text)
			files = append(files, driver.ScriptFile{Path: strings.TrimPrefix(sf.Path, dir), Text: sf.Text})
		}
		if total > MaxScriptFolder {
			ps.add(where, "function %s: the folder of the script is larger than %d MiB", f.Name, MaxScriptFolder>>20)
			continue
		}
		if p.scriptFiles == nil {
			p.scriptFiles = map[string][]driver.ScriptFile{}
		}
		p.scriptFiles[f.Name] = files
	}
}

// readFolder reads every file of a folder of the package: text files only, no links, within the size.
func readFolder(fsys fs.FS, dir string) ([]driver.ScriptFile, error) {
	var files []driver.ScriptFile
	total := 0
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is a link or a special file: a script folder holds text files only", p)
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			return fmt.Errorf("%s is not UTF-8 text: a script folder holds text files only", p)
		}
		total += len(b)
		if total > MaxScriptFolder {
			return fmt.Errorf("the folder %s is larger than %d MiB", dir, MaxScriptFolder>>20)
		}
		files = append(files, driver.ScriptFile{Path: strings.TrimPrefix(p, dir+"/"), Text: string(b)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// ScriptDigest is the sha256 of a script folder: lines "<path>\0<sha256 hex>\n" in byte order of paths.
func ScriptDigest(files []driver.ScriptFile) string {
	fs := slices.Clone(files)
	sort.Slice(fs, func(i, j int) bool { return fs[i].Path < fs[j].Path })
	h := sha256.New()
	for _, f := range fs {
		s := sha256.Sum256([]byte(f.Text))
		fmt.Fprintf(h, "%s\x00%s\n", f.Path, hex.EncodeToString(s[:]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// compileFunctions are the functions of a scenario: those its tools name (script.<name> or script.*).
func (p *Package) compileFunctions(tools []string) []driver.ScriptFunction {
	var out []driver.ScriptFunction
	for _, f := range p.Agent.Spec.Functions {
		if !slices.Contains(tools, ScriptRef+".*") && !slices.Contains(tools, ScriptRef+"."+f.Name) {
			continue
		}
		files := p.scriptFiles[f.Name]
		if files == nil {
			continue
		}
		lim, _ := f.limits()
		sf := driver.ScriptFunction{Name: f.Name, Description: f.Description, InputSchema: f.InputSchema, Runtime: f.Runtime,
			Argv: f.Argv, Env: f.Env, Endpoints: f.Endpoints, Integration: f.Integration, Limits: lim, Skill: f.Script.Skill, Path: f.Script.Path,
			Entry: path.Base(f.Script.Path), Files: files, Digest: ScriptDigest(files)}
		sf.FromPackage = true
		var schema any
		if json.Unmarshal(f.InputSchema, &schema) == nil {
			sf.Refs, _ = refArgs(schema)
		}
		for _, in := range p.Agent.Spec.Integrations {
			if in.Name == f.Integration {
				auth, _ := json.Marshal(in.Auth)
				si := &driver.ScriptIntegration{Name: in.Name, Auth: auth, OpsDigest: OpsDigest(in)}
				for _, op := range in.Operations {
					if op.Kind == "read" {
						si.Prefixes = append(si.Prefixes, op.Prefix)
					}
				}
				sf.Access = si
			}
		}
		for _, sk := range p.SkillFiles {
			if sk.Name == f.Script.Skill && sk.Source != "" {
				sf.FromPackage, sf.Commit = false, sk.Commit
			}
		}
		out = append(out, sf)
	}
	return out
}

// limits reads the limits as written.
func (f Function) limits() (driver.ScriptLimits, error) {
	var l driver.ScriptLimits
	if f.Limits == nil {
		return l, nil
	}
	for _, d := range []struct {
		name, v string
		into    *int64
	}{{"timeout", f.Limits.Timeout, &l.TimeoutMS}, {"cpu", f.Limits.CPU, &l.CPUMS}} {
		if d.v == "" {
			continue
		}
		v, err := time.ParseDuration(d.v)
		if err != nil || v < time.Second {
			return l, fmt.Errorf("limits.%s %q: a duration of at least 1s", d.name, d.v)
		}
		*d.into = v.Milliseconds()
	}
	for _, z := range []struct {
		name, v string
		into    *int64
	}{{"memory", f.Limits.Memory, &l.MemoryBytes}, {"output", f.Limits.Output, &l.OutputBytes}} {
		if z.v == "" {
			continue
		}
		n, err := parseSize(z.v)
		if err != nil || n <= 0 {
			return l, fmt.Errorf("limits.%s %q: a size like 256Mi", z.name, z.v)
		}
		*z.into = n
	}
	return l, nil
}

func parseSize(v string) (int64, error) {
	mul := int64(1)
	for _, u := range []struct {
		s string
		m int64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}} {
		if strings.HasSuffix(v, u.s) {
			v, mul = strings.TrimSuffix(v, u.s), u.m
			break
		}
	}
	var n int64
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || fmt.Sprint(n) != v {
		return 0, fmt.Errorf("not a size")
	}
	return n * mul, nil
}

func cleanPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || path.Clean(p) != p {
		return false
	}
	for _, s := range strings.Split(p, "/") {
		if s == ".." || s == "." {
			return false
		}
	}
	return true
}

// hasKey says whether a JSON document has the key at any depth.
// refArgs are the arguments of the input schema of a function that take a reference (spec 017): a
// top-level string property with x-charter-ref: true, named as a file can be. x-charter-ref anywhere
// else is a problem.
func refArgs(schema any) ([]string, []string) {
	var refs, problems []string
	m, _ := schema.(map[string]any)
	props, _ := m["properties"].(map[string]any)
	for _, name := range sortedKeys(props) {
		prop, _ := props[name].(map[string]any)
		v, marked := prop["x-charter-ref"]
		rest := map[string]any{}
		for k, e := range prop {
			if k != "x-charter-ref" {
				rest[k] = e
			}
		}
		if hasKey(rest, "x-charter-ref") {
			problems = append(problems, fmt.Sprintf("x-charter-ref: only on an argument itself, not inside %s", name))
		}
		switch {
		case !marked:
			continue
		case v != true:
			problems = append(problems, fmt.Sprintf("x-charter-ref of %s: only true", name))
		case prop["type"] != "string":
			problems = append(problems, fmt.Sprintf("x-charter-ref of %s: the argument takes a string, the reference s<n>", name))
		case !functionName.MatchString(name):
			problems = append(problems, fmt.Sprintf("x-charter-ref of %s: the name of the file inputs/%s: lower-case letters, digits and _", name, name))
		default:
			refs = append(refs, name)
		}
	}
	others := map[string]any{}
	for k, e := range m {
		if k != "properties" {
			others[k] = e
		}
	}
	if hasKey(others, "x-charter-ref") {
		problems = append(problems, "x-charter-ref: only on an argument of the function")
	}
	return refs, problems
}

func hasKey(v any, key string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if k == key || hasKey(e, key) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if hasKey(e, key) {
				return true
			}
		}
	}
	return false
}
