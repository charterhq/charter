//go:build ee

// SPDX-License-Identifier: LicenseRef-Charter-Enterprise

package main

// A build with the ee tag links the commercial code of Charter (ee/, the Charter Enterprise License);
// the default build has none of it.
import _ "github.com/charterhq/charter/ee"
