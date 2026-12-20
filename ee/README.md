# ee

Code of the commercial builds of Charter, under the [Charter Enterprise License](LICENSE), not the AGPL.
It is compiled only with the `ee` build tag (`go build -tags ee ./cmd/agentd`); the default build has
none of it, CI checks that.

The core never imports this directory. Code here plugs into the core through its extension points:
a resolver of entitlements (`entitlement.Provide`) and, later, subscribers of action events. Every Go
file here starts with `//go:build ee`.

- `testresolver` – a resolver for tests of the build, chosen by `CHARTER_ENTITLEMENTS=test`.
- `testsubscriber` – a subscriber of action events for tests of the build, chosen by `CHARTER_ACTION_SUBSCRIBERS=test`.
