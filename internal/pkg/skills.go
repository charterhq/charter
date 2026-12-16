package pkg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// SkillRef is a skill of a skill source at a tag: the core fetches it when the package is published.
type SkillRef struct {
	Index   int
	Name    string
	Source  string
	Path    string
	Version string
	Files   []string
}

// SkillFiles is a skill of the agent with the files the model gets.
type SkillFiles struct {
	// Index is the place of the skill in spec.skills.
	Index   int
	Name    string
	Path    string
	Source  string // empty: a folder of the package
	Version string
	Commit  string
	// OwnerVersion is metadata.version of the skill's SKILL.md: the version its owner gives it, apart
	// from the version of the package or the tag.
	OwnerVersion string
	// Digest is the SHA-256 of the paths and contents of Files.
	Digest string
	Files  []SkillFile
	// Folder is the whole folder of a skill of a skill source: the scripts of spec.functions come from it.
	Folder []SkillFile `json:"-"`
}

// SkillFile is a file of a skill the model gets.
type SkillFile struct {
	Path string
	Text string
	// Skipped: the file is binary or a link; its text is not kept.
	Skipped bool `json:",omitempty"`
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// scriptExt are the files a skill may carry that a model would run; the core does not run them.
var scriptExt = map[string]bool{".py": true, ".sh": true, ".js": true, ".ts": true, ".rb": true, ".pl": true}

// loadSkills reads the skills of the agent that are folders of the package. A skill of a skill source
// is not read by this core yet.
func loadSkills(fsys fs.FS, p *Package, ps *Problems) {
	seen := map[string]bool{}
	for i, s := range p.Agent.Spec.Skills {
		name := s.Name
		if name == "" {
			name = strings.ToLower(path.Base(path.Clean(s.Path)))
		}
		if !skillName.MatchString(name) {
			ps.add("agent.yml", "skill %s: the name %q is not lower-case letters, digits and dashes: set name", s.Path, name)
			continue
		}
		if seen[name] {
			ps.add("agent.yml", "skill %s is named twice", name)
			continue
		}
		seen[name] = true
		files := s.Files
		if len(files) == 0 {
			files = []string{"SKILL.md"}
		}
		if s.Source != "" {
			dir := path.Clean(s.Path)
			if dir == "." || strings.HasPrefix(dir, "../") || path.IsAbs(dir) {
				ps.add("agent.yml", "skill %s: path %s is not a folder of the skill source", name, s.Path)
				continue
			}
			p.SkillRefs = append(p.SkillRefs, SkillRef{Index: i, Name: name, Source: s.Source, Path: dir, Version: s.Version, Files: files})
			continue
		}
		dir := path.Clean(s.Path)
		if dir == "." || strings.HasPrefix(dir, "../") || path.IsAbs(dir) {
			ps.add("agent.yml", "skill %s: path %s is not a folder of the package", name, s.Path)
			continue
		}
		sf := SkillFiles{Index: i, Name: name, Path: dir, Version: p.Agent.Metadata.Version}
		ok := true
		for _, f := range files {
			fp := path.Join(dir, path.Clean(f))
			if !strings.HasPrefix(fp, dir+"/") {
				ps.add("agent.yml", "skill %s: file %s is outside the skill folder", name, f)
				ok = false
				continue
			}
			b, err := fs.ReadFile(fsys, fp)
			if err != nil {
				ps.add("agent.yml", "skill %s: file %s is missing", name, fp)
				ok = false
				continue
			}
			if !utf8.Valid(b) {
				ps.add(fp, "skill file is not UTF-8 text")
				ok = false
				continue
			}
			sf.Files = append(sf.Files, SkillFile{Path: strings.TrimPrefix(fp, dir+"/"), Text: string(b)})
		}
		if !ok {
			continue
		}
		if md, err := fs.ReadFile(fsys, path.Join(dir, "SKILL.md")); err == nil {
			v, warn := SkillOwnerVersion(md)
			sf.OwnerVersion = v
			if warn != "" {
				p.Warnings.add("agent.yml", "skill %s: %s", name, warn)
			}
		}
		sf.Digest = skillDigest(sf.Files)
		p.SkillFiles = append(p.SkillFiles, sf)
		if hasScripts(fsys, dir) && !slices.ContainsFunc(p.Agent.Spec.Functions, func(f Function) bool { return f.Script.Skill == name }) {
			p.Warnings.add("agent.yml", "skill %s has scripts; they do not run (see package scripts)", name)
		}
	}
}

// SkillOwnerVersion reads metadata.version from the front matter of a SKILL.md. No front matter or no
// such field is no version and no warning; a field that is not a string, or front matter that does not
// parse, is no version and a warning: the publication goes on.
func SkillOwnerVersion(md []byte) (version, warning string) {
	md = bytes.TrimPrefix(md, []byte("\ufeff"))
	if !bytes.HasPrefix(md, []byte("---\n")) && !bytes.HasPrefix(md, []byte("---\r\n")) {
		return "", ""
	}
	rest := md[bytes.IndexByte(md, '\n')+1:]
	end := -1
	for off := 0; off < len(rest); {
		line := rest[off:]
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line = line[:i+1]
		}
		if t := bytes.TrimRight(line, "\r\n"); string(t) == "---" {
			end = off
			break
		}
		off += len(line)
	}
	if end < 0 {
		return "", "SKILL.md front matter has no closing ---"
	}
	var fm struct {
		Metadata map[string]yaml.Node `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(rest[:end], &fm); err != nil {
		return "", fmt.Sprintf("SKILL.md front matter: %v", err)
	}
	n, ok := fm.Metadata["version"]
	if !ok {
		return "", ""
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", "metadata.version in SKILL.md is not a string"
	}
	return n.Value, ""
}

// skillDigest is the SHA-256 of the paths and contents of the files, in path order.
func skillDigest(files []SkillFile) string {
	sorted := append([]SkillFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for _, f := range sorted {
		h.Write([]byte(f.Path))
		h.Write([]byte{0})
		h.Write([]byte(f.Text))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// hasScripts says whether a skill folder carries a scripts/ folder or files a model would run.
func hasScripts(fsys fs.FS, dir string) bool {
	found := false
	_ = fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return nil
		}
		if d.IsDir() && d.Name() == "scripts" || !d.IsDir() && scriptExt[path.Ext(p)] {
			found = true
		}
		return nil
	})
	return found
}

// SkillDigest is the SHA-256 of the paths and contents of the files of a skill, in path order.
func SkillDigest(files []SkillFile) string { return skillDigest(files) }

// AddSkills puts the skills fetched from skill sources among the skills of the package, in the order
// of spec.skills, and checks the knowledge limit with them.
func AddSkills(p *Package, fetched []SkillFiles) Problems {
	p.SkillFiles = append(p.SkillFiles, fetched...)
	sort.SliceStable(p.SkillFiles, func(i, j int) bool { return p.SkillFiles[i].Index < p.SkillFiles[j].Index })
	var ps Problems
	attachSkillScripts(p, &ps)
	checkKnowledgeLimit(p, &ps)
	return ps
}
