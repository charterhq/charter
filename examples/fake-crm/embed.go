package main

import _ "embed"

// openapi is the description of the API, served at /openapi.yaml the way many systems publish theirs.
//
//go:embed openapi.yaml
var openapi []byte
