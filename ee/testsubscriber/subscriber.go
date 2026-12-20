//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

// Package testsubscriber is a subscriber of action events for the tests of a build with the ee tag:
// CHARTER_ACTION_SUBSCRIBERS=test chooses it; it logs what it gets.
package testsubscriber

import (
	"context"
	"log/slog"

	"github.com/charterhq/charter/internal/entitlement"
)

// Name is the name of the subscriber.
const Name = "test"

func init() {
	entitlement.Subscribe(Name, func(env entitlement.Env) (entitlement.Subscriber, error) {
		log := env.Log
		if log == nil {
			log = slog.New(slog.DiscardHandler)
		}
		return subscriber{log: log}, nil
	})
}

type subscriber struct{ log *slog.Logger }

func (subscriber) Name() string { return Name }

func (s subscriber) Deliver(_ context.Context, events []entitlement.Event) error {
	for _, e := range events {
		s.log.Info("action event", "action", e.Action, "key", e.Key, "agent", e.Agent)
	}
	return nil
}
