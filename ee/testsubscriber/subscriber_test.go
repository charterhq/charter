//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

package testsubscriber_test

import (
	"testing"

	"github.com/charterhq/charter/ee/testsubscriber"
	"github.com/charterhq/charter/internal/entitlement"
)

// A build with the ee tag offers the subscriber of this package by its name.
func TestSubscriberOfTheBuild(t *testing.T) {
	env := map[string]string{entitlement.SubscribersEnv: testsubscriber.Name}
	subs, err := entitlement.OpenSubscribers(entitlement.Env{Getenv: func(k string) string { return env[k] }})
	if err != nil || len(subs) != 1 || subs[0].Name() != testsubscriber.Name {
		t.Fatalf("subscribers %v %v", subs, err)
	}
}
