package pkg

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// SkillFiles is a skill of the agent with the files the model gets.
type SkillFiles struct {
	Name    string
	Path    string
	Source  string // empty: a folder of the package
	Version string
	Commit  string
	// Digest is the SHA-256 of the paths and contents of Files.
	Digest string
	Files  []SkillFile
}

// SkillFile is a file of a skill the model gets.
type SkillFile struct {
	Path string
	Text string
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// scriptExt are the files a skill may carry that a model would run; the core does not run them.
var scriptExt = map[string]bool{".py": true, ".sh": true, ".js": true, ".ts": true, ".rb": true, ".pl": true}

// loadSkills reads the skills of the agent that are folders of the package. A skill of a skill source
// is not read by this core yet.
func loadSkills(fsys fs.FS, p *Package, ps *Problems) {
	seen := map[string]bool{}
	for _, s := range p.Agent.Spec.Skills {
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
		if s.Source != "" {
			ps.add("agent.yml", "skill %s: spec.skills.source is not supported by this core: skills from git come in a later release, put the folder into the package", name)
			continue
		}
		dir := path.Clean(s.Path)
		if dir == "." || strings.HasPrefix(dir, "../") || path.IsAbs(dir) {
			ps.add("agent.yml", "skill %s: path %s is not a folder of the package", name, s.Path)
			continue
		}
		files := s.Files
		if len(files) == 0 {
			files = []string{"SKILL.md"}
		}
		sf := SkillFiles{Name: name, Path: dir, Version: p.Agent.Metadata.Version}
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
		sf.Digest = skillDigest(sf.Files)
		p.SkillFiles = append(p.SkillFiles, sf)
		if hasScripts(fsys, dir) {
			p.Warnings.add("agent.yml", "skill %s has scripts; they do not run (see package scripts)", name)
		}
	}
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
