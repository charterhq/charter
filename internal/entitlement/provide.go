package entitlement

import (
	"fmt"
	"slices"
	"sync"
)

// ResolverEnv is the variable that names the resolver of an installation.
const ResolverEnv = "CHARTER_ENTITLEMENTS"

var (
	provMu    sync.Mutex
	providers = map[string]func(Env) (Resolver, error){
		"oss": func(Env) (Resolver, error) { return OSS{}, nil },
	}
)

// Provide makes a resolver available under a name; a build that carries one calls it from init().
func Provide(name string, ctor func(Env) (Resolver, error)) {
	provMu.Lock()
	defer provMu.Unlock()
	if _, ok := providers[name]; ok {
		panic(fmt.Sprintf("entitlement resolver %q is provided twice", name))
	}
	providers[name] = ctor
}

// Open makes the resolver the installation names in CHARTER_ENTITLEMENTS; oss when it names none. A
// name no package provides stops the start.
func Open(env Env) (Resolver, string, error) {
	name := env.Getenv(ResolverEnv)
	if name == "" {
		name = "oss"
	}
	provMu.Lock()
	ctor, ok := providers[name]
	known := make([]string, 0, len(providers))
	for k := range providers {
		known = append(known, k)
	}
	provMu.Unlock()
	if !ok {
		slices.Sort(known)
		return nil, name, fmt.Errorf("%s=%q: no such resolver in this build (known: %v)", ResolverEnv, name, known)
	}
	r, err := ctor(env)
	if err != nil {
		return nil, name, fmt.Errorf("entitlement resolver %q: %w", name, err)
	}
	return r, name, nil
}
