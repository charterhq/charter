//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

// Package ee links the commercial code of Charter into a build with the ee tag: cmd/agentd imports it
// for its side effects, and each package below registers itself with the core.
package ee

import (
	_ "github.com/charterhq/charter/ee/testresolver"
	_ "github.com/charterhq/charter/ee/testsubscriber"
)
