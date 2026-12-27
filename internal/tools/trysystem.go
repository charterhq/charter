package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/connector"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/integration"
)

// SystemTry is a read of a system for a trial of a draft: whose draft it is and what its package describes.
type SystemTry struct {
	Agent  string
	Object string
	Owner  uuid.UUID
	Own    integration.OwnSystems
}

// detailed is a backend that tells more of a read than the answer: the core sends the request itself.
type detailed interface {
	Read(ctx context.Context, function string, args json.RawMessage) (connector.Reading, error)
}

// TrySystem reads a function of a system the package of a draft describes, on the connection of the draft: the same
// agreement, stops, limits and key as in a run. outcome is ok or a word for what went wrong; the words of the system
// stay here. Only a function that reads goes, whatever the package says of it.
func (g *Guard) TrySystem(ctx context.Context, t SystemTry, system, function string, args json.RawMessage) (r connector.Reading, outcome string, err error) {
	tool := system + "." + function
	s := driver.ToolScope{Agent: t.Agent, Scenario: "@trial", Version: "draft", Via: driver.ViaEval, Declared: []string{tool}, Systems: t.Own,
		TrialOwner: t.Owner.String(), TrialObject: t.Object}
	if err := g.cfg.Live.Sync(ctx); err != nil {
		return r, "", fmt.Errorf("the connection cannot be checked now: %w", err)
	}
	snap := g.snapshotOf(s)
	sys, c, err := g.decideSystem(ctx, snap, s, tool)
	var se *SystemError
	switch {
	case errors.As(err, &se):
		return r, "denied_" + se.Reason, nil
	case err != nil:
		return r, "", err
	case sys.Functions[function].Effect != integration.EffectRead || sys.Owner != integration.OwnerPackage:
		return r, "denied_" + integration.ReasonForbidden, nil
	case g.spend(sys, c) != "":
		return r, "denied_" + integration.ReasonRateLimited, nil
	}
	cl, release, err := g.client(ctx, snap, sys, c)
	if err != nil {
		return r, "denied_access", nil // the key cannot be read now
	}
	defer release()
	b, ok := cl.b.(detailed)
	if !ok {
		return r, "", errors.New("a system of a package without requests of the core")
	}
	cctx, cancel := context.WithTimeout(ctx, sys.CallTimeout)
	defer cancel()
	r, err = b.Read(cctx, function, args)
	if err == nil {
		return r, "ok", nil
	}
	_ = g.systemFailure(ctx, s, sys, c, tool, err, cctx.Err() != nil && ctx.Err() == nil) // a refused key is marked as in a run
	var ce *connector.Error
	if !errors.As(err, &ce) {
		return r, "failed", nil
	}
	r.Status = ce.Status
	switch ce.Kind {
	case connector.KindStatus:
		return r, fmt.Sprintf("http_%dxx", ce.Status/100), nil
	case connector.KindTimeout:
		return r, "timeout", nil
	case connector.KindUnreachable:
		return r, "unreachable", nil
	case connector.KindAddress:
		return r, "denied_address", nil
	case connector.KindLimit:
		return r, "limit", nil
	case connector.KindJSON:
		return r, "invalid_json", nil
	case connector.KindAnswer:
		return r, "answer_path", nil
	}
	return r, "failed", nil
}
