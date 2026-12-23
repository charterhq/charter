---
title: Integrations an owner connects
description: A key and an address, operations to read, code a model wrote, trials and canaries.
---

A package may read a system Charter has no tool for: the owner of the agent pastes a key and the address where they work in the system, and functions of the package read it through the core. The code of such functions may be written by a model (the reference builder writes it); the core alone holds what it may reach, so nobody has to review that code.

## The integration

An integration lies in its own folder, `integrations/<name>/integration.yml`, with the functions that read it (or under `spec.integrations` of `agent.yml`, its functions under `spec.functions` with `integration: <name>`):

```yaml
integration:
  name: crm
  title: Fake CRM
  host: https://crm.example.com          # a hint for the form, not the address the core calls
  auth: {type: header, header: Authorization, scheme: Bearer}
  check: /api/v2/me                       # the cheapest read that proves a key works
  hint: |
    Settings → API keys → New key, rights: read deals.
  operations:
    - {id: deals, kind: read, prefix: /api/v2/deals, label: "read deals"}
    - {id: me, kind: read, prefix: /api/v2/me, label: "who the key is"}
  canaries:
    - {function: list_deals, args: {limit: 3}, sample: true, expect: integrations/crm/deals.schema.json}
functions:
  - name: list_deals
    description: The open deals of the seller
    script: {path: scripts/list_deals.py}
    runtime: python3
    input_schema: {type: object, properties: {limit: {type: integer}}}
```

- **Ways in.** `auth` is a header (`scheme`, or a `template` over the fields), `basic`, a query parameter (`param`) or a base of the path (`base: "/rest/{user}/{key}"`). `{name}` is a field the owner enters; `auth.fields` lists them with `label` and `secret` (one secret field `key` when absent). Sign-in through a browser page (OAuth) and signed requests are not supported.
- **Operations.** Only `kind: read`: GET and HEAD under `prefix` at a segment boundary. `check` lies under one of them. The rights people see are built by the core from the operations and the address the owner entered; `label` is only a caption.
- **Canaries.** Calls of functions with fixed arguments. Those with `sample: true` give the samples people confirm at the publication (at least one); `expect` is an optional JSON Schema of the answer, a file of the package.
- **Functions.** Scripts as in [package scripts](/scripts/) that read through `charter_http` with the name of the integration as the endpoint; the core puts the key, the script never sees it.

## The owner's access

The owner of the agent enters the address and the fields in the form of the integration (agent page, "Access"). The core checks the key at once with `check`, keeps secret fields encrypted in the database and binds the access to the address, to the way in and to the digest of the operations the owner agreed to. A version that reads more waits for a new agreement (`needs_consent`); a key the system refuses makes the access `refused`. An access counts only while the account that entered it owns the agent. `PUT` and `DELETE /v1/accesses/{agent}/{integration}`, `POST .../check`, `POST .../consent`, `GET .../preview`; `GET /v1/agents/{name}/integrations` lists the integrations of a version with their state.

The core sends a request of a function only to the origin the owner entered, only under the operations, with dot segments, encoded slashes, path parameters and secrets in the URL refused, after a check of every address the name resolves to against private networks (on each connection, so a name that resolves elsewhere later is caught). A redirect is followed only within the operations; the key is cut out of what the system answers. An access has a budget of requests an hour across all replicas (`CHARTER_ACCESS_RATE`).

## Installation settings

The section `owners` of the integrations file turns the feature on; without it owners enter no accesses:

```yaml
owners:
  enabled: true
  hosts:
    allow: [example.com]              # domain suffixes; empty lets every host
    deny: [internal.example.com]      # wins over allow
  private_networks: [10.20.0.0/16]    # private ranges owners may reach; none by default
  ports: [8443]                       # besides 443 (and 80 with allow_http)
  allow_http: false
  generated_pool: generated           # the pool that runs code a model wrote
  changes: false                      # true lets agents change systems their packages describe
```

| Variable | Default | What |
|---|---|---|
| `CHARTER_ACCESS_RATE` | `600` | requests an hour of one access |
| `CHARTER_ACCESS_CHECK_TIMEOUT` | `10s` | the check of a key the owner enters |
| `CHARTER_TRIAL_CALLS`, `CHARTER_TRIAL_TIMEOUT` | `5`, `60s` | calls and time of one trial of a draft |
| `CHARTER_CANARY_FAILS` | `3` | runs of the canaries that fail in a row before an integration is broken |
| `CHARTER_CANARY_EVERY` | `15m` | how often the canaries of an integration run |
| `CHARTER_CANARY_TIMEOUT` | `60s` | one run of the canaries of an integration, under `CHARTER_STEP_TIMEOUT` |

## Code a model wrote

A version published from an object (`@publish`) marks its functions as written in a conversation. They run only as functions of an integration and only in the pool `owners.generated_pool`; ordinary functions never go there, and without that pool the installation does not run such code (`generated_off`). A publication from an object with integrations needs a working access of the owner agreed to its operations; the wait shows the rights, who will see what the agent reads and samples of the owner's data, masked.

Isolate the pool: its runners take code of every agent that has one, so give it a host of its own, keep the compose profile of the runner (no capabilities, read-only root, an empty read-only `/tmp`, an internal network) and run it under gVisor (`runtime: runsc` in docker). Without gVisor the sandbox is the seccomp filter of the runner on the kernel of the host: a script is kept from the network, the runner and the files of other calls, but a bug of the kernel reachable by allowed calls is not.

## Trial, canaries, broken

- **Trial.** A scenario that declares the built-in `@trial` offers the model `charter.trial`: the canaries of the integrations of the object's draft run on the access of the object's creator, and the model learns the outcome of each call, the statuses of the system and the shape of the answer as a JSON Schema without values. For an agent already published it also learns how the canaries of the published version go. A key pasted into a conversation with such an agent is hidden before the model and the history see it. An evaluation case gives the answer of the trial in `trial`.
- **Canaries.** The leader of the core runs the canaries of every published integration every `CHARTER_CANARY_EVERY` on the owner's access and compares the answers with the shapes people confirmed at the publication and with `expect`. `CHARTER_CANARY_FAILS` failures in a row make the integration broken: its functions answer the model that it is broken until a canary passes or a new version is published. A 401 or 403 makes the access `refused`. The owner sees the state and what changed on the agent page.
- **Journal.** Refused requests are `tool.script_denied` with a reason (`operation`, `access`, `private_network`, `budget`, `secret_in_url`, …); the traffic of a call is `tool.script_net` with the statuses the system answered. Entering, checking, agreeing to and removing an access are in the audit as `access.set`, `access.checked`, `access.consented`, `access.revoked`.

## A system the package describes

An integration above only reads, by scripts. When an agent has to change something in a system the installation does not know, its package describes the system by requests in `systems/<name>.yml`: a title, how a person signs in, the call that proves a key and the functions with their requests, in the form of [a system without `mcp`](/integrations-file/#connectors). The core sends them itself, no code runs. The functions are `<name>.<function>` in `agent.yml` and in the scenarios, and the owner connects the system in the same card, with its address.

The installation says whether owners may: `owners.enabled: true` opens reading, `owners.changes: true` changes too. A mark of the package that a change is easily put back counts for nothing: each change there waits for the owner. The address follows `hosts`, `private_networks`, `ports` and `allow_http` of the same section. Another request under the same name in the next version waits for a new word of the owner. A name the installation has taken is refused at the publication.
