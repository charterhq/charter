package pkg

import (
	"io/fs"
	"path"
	"strings"

	"github.com/charterhq/charter/internal/integration"
)

// SystemsDir holds the systems a package describes itself, a file each: systems/<name>.yml. The core sends the
// requests of their functions, <name>.<function>, with the address and the key the owner of the agent enters.
const SystemsDir = "systems"

func loadSystems(fsys fs.FS, p *Package, ps *Problems) {
	entries, err := fs.ReadDir(fsys, SystemsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		file := path.Join(SystemsDir, e.Name())
		name, yml := strings.CutSuffix(e.Name(), ".yml")
		if e.IsDir() || !yml {
			ps.add(file, "a system is a file %s/<name>.yml", SystemsDir)
			continue
		}
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			ps.add(file, "%v", err)
			continue
		}
		y, problems := integration.ParseOwnSystem(name, b)
		for _, w := range problems {
			ps.add(file, "%s", w)
		}
		if y == nil {
			continue
		}
		if p.Systems == nil {
			p.Systems = integration.OwnSystems{}
		}
		p.Systems[name] = y
		for _, w := range y.AnswerWarnings() {
			p.Warnings.add(file, "%s", w)
		}
	}
	if w := integration.CheckOwnSystems(p.Systems); w != "" {
		ps.add(SystemsDir, "%s", w)
	}
	// a function nobody describes is found here and not when the agent calls it
	for _, t := range p.Agent.Spec.Tools {
		y := p.Systems[t.Ref]
		if y == nil {
			continue
		}
		for _, f := range t.Functions {
			if _, ok := y.Functions[f]; !ok && f != "*" {
				ps.add("agent.yml", "tools: the system %s of the package has no function %s", t.Ref, f)
			}
		}
	}
}
