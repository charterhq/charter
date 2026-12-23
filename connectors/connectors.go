// Package connectors is the library of connectors: descriptions of systems the core reaches by itself, with no
// server between them. A connector is data – how a person signs in, how a key is proved and which request each
// function sends. The core knows no system by name; a system is added by a file here or in the integrations file.
package connectors

import "embed"

//go:embed *.yml
var files embed.FS

// File is the connector of the name; ok is false when the library has none.
func File(name string) ([]byte, bool) {
	b, err := files.ReadFile(name + ".yml")
	return b, err == nil
}

// Names are the connectors of the library.
func Names() []string {
	list, _ := files.ReadDir(".")
	var out []string
	for _, f := range list {
		out = append(out, f.Name()[:len(f.Name())-len(".yml")])
	}
	return out
}
