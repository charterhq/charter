package integration

import (
	"context"
	"errors"
	"fmt"

	"github.com/charterhq/charter/internal/secret"
)

// ErrNothingToCheck is a server with keys per agent and no fallback: the core has no key of its own.
var ErrNothingToCheck = errors.New("nothing to check with: no shared or fallback key")

// ErrBoundElsewhere is an agent's key whose reference is bound to another origin.
var ErrBoundElsewhere = errors.New("the key of the agent is bound elsewhere")

// Key is the header of a request to a server.
type Key struct {
	Name, Value, Origin string
	// Secret names the secret the value came from; ViaFallback says the fallback answered.
	Secret      string
	ViaFallback bool
}

// KeyOf reads the key a request of an agent to a server carries ("" agent: the shared key of checks).
// ErrNoValue-wrapped errors mean nobody has a value; others are failures.
func (s *Snapshot) KeyOf(ctx context.Context, store *secret.Store, srv *Server, agent string) (Key, error) {
	k := Key{Name: srv.Auth.HeaderName(), Origin: srv.Origin}
	value := func(name string) (string, secret.Ref, error) {
		sec, ok := s.SecretOf(name)
		if !ok {
			return "", secret.Ref{}, fmt.Errorf("no secret %q", name)
		}
		r, err := secret.ParseRef(sec.Ref)
		if err != nil {
			return "", r, err
		}
		return "", r, nil
	}
	switch srv.Auth.Type {
	case AuthNone:
		return Key{Origin: srv.Origin}, nil
	case AuthHeader:
		_, r, err := value(srv.Auth.Secret)
		if err != nil {
			return k, err
		}
		v, err := store.Value(ctx, r)
		if err != nil {
			return k, err
		}
		k.Value, k.Secret = scheme(srv.Auth.Scheme, v), srv.Auth.Secret
		return k, nil
	case AuthAgentHeader:
		var fallback *secret.Ref
		if srv.Auth.Fallback != "" {
			_, fb, err := value(srv.Auth.Fallback)
			if err != nil {
				return k, err
			}
			fallback = &fb
		}
		if agent == "" {
			if fallback == nil {
				return k, ErrNothingToCheck
			}
			v, err := store.Value(ctx, *fallback)
			if err != nil {
				return k, err
			}
			k.Value, k.Secret, k.ViaFallback = scheme(srv.Auth.Scheme, v), srv.Auth.Fallback, true
			return k, nil
		}
		_, own, err := value(srv.Auth.Secret)
		if err != nil {
			return k, err
		}
		if b, ok := s.Bindings[own.Expand(agent).Canonical()]; ok && b.Origin != srv.Origin {
			return k, ErrBoundElsewhere
		}
		v, viaFallback, err := store.AgentKey(ctx, own, fallback, agent)
		if err != nil {
			return k, err
		}
		k.Value, k.Secret, k.ViaFallback = scheme(srv.Auth.Scheme, v), srv.Auth.Secret, viaFallback
		if viaFallback {
			k.Secret = srv.Auth.Fallback
		}
		return k, nil
	}
	return k, fmt.Errorf("server %s: unknown auth %q", srv.Name, srv.Auth.Type)
}

// KeyRefs are the references of the key a server gets for an agent: its own (expanded for the agent)
// and the fallback. A refused key reads them again.
func (s *Snapshot) KeyRefs(srv *Server, agent string) []secret.Ref {
	var out []secret.Ref
	for _, name := range []string{srv.Auth.Secret, srv.Auth.Fallback} {
		sec, ok := s.SecretOf(name)
		if !ok {
			continue
		}
		r, err := secret.ParseRef(sec.Ref)
		if err != nil {
			continue
		}
		if r.Template {
			if agent == "" {
				continue
			}
			r = r.Expand(agent)
		}
		out = append(out, r)
	}
	return out
}
