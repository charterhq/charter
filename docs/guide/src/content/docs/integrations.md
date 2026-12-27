---
title: Integrations an owner connects
description: Let a package read a system Charter has no tool for, with a key of the agent's owner.
---

<span id="the-integration"></span><span id="the-owners-access"></span>

A package can bring its own integration with a system Charter does not know. The owner of the agent enters an address and a key, and functions of the package read the system through the core.

The code of these functions may be [written by a model](/generated-code/). The core alone decides what it can reach, so nobody has to review that code.

## Before you start

Owners can enter accesses only when the platform team turns this on in the [integrations file](/integrations-file/):

```yaml
owners:
  enabled: true
```

All fields are in [Installation settings](#installation-settings).

Such an integration only reads, by scripts. To change something, or to read without code, [describe the system by requests](/package-systems/).

## Describe the integration

Put it into its own folder, `integrations/<name>/integration.yml`, together with the functions that read it:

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

The functions are [package scripts](/scripts/). They call `charter_http` with the name of the integration as the endpoint. The core adds the key, and the script never sees it.

You can also keep the integration in `agent.yml`: under `spec.integrations`, with its functions under `spec.functions` and `integration: <name>` in each.

### Ways in

`auth` says where the core puts the key:

| `type` | Fields | Where the key goes |
|---|---|---|
| `header` | `header`, with `scheme` or `template` | a header. `template` is its whole value, built from the fields |
| `basic` | `username`, or a field of that name | basic authentication. The password is the field `key` |
| `query` | `param` | a parameter of the query |
| `path` | `base: "/rest/{user}/{key}"` | the beginning of the path |

`{name}` stands for a field the owner enters. `auth.fields` lists the fields with `label` and `secret`. Without it there is one secret field, `key`.

Sign-in through a browser page (OAuth) and signed requests are not supported.

### Operations

An operation lets functions read what is under its `prefix`, at a segment boundary: `/api/v2/deals` opens `/api/v2/deals/7` and not `/api/v2/deals-archive`. Only `kind: read` exists, which means GET and HEAD. `check` has to lie under one of the operations.

The owner sees the rights as the core builds them, from the operations and the address they entered. `label` is only a caption.

### Canaries

A canary is a call of a function with fixed arguments. The core repeats it to see that the integration still works.

- `sample: true` shows the answer to people when they confirm a publication. An integration with functions needs at least one.
- `expect` is an optional JSON Schema of the answer, a file of the package.

## Enter the access

The owner opens "Access" on the agent page and enters the address and the fields. The core:

1. checks the key at once with `check`;
2. keeps the secret fields encrypted in the database;
3. binds the access to the address, to the way in and to the digest of the operations the owner agreed to.

| State | What it means |
|---|---|
| `no_access` | nobody entered an access, or it no longer counts |
| `ok` | the functions can read |
| `needs_consent` | the version reads other paths than the owner agreed to, and waits for a new agreement |
| `refused` | the check failed; `check_reason` says why |
| `broken` | the canaries fail in a row |

An access counts only while the account that entered it owns the agent.

## What the core lets through

A request of a function goes only to the address the owner entered, and only under the operations. The core:

- refuses dot segments, encoded slashes, path parameters and secrets in the URL;
- checks every address the name resolves to against private networks, on each connection. A name that resolves elsewhere later is caught;
- follows a redirect only within the operations;
- cuts the key out of what the system answers;
- counts requests against an hourly budget across all replicas (`CHARTER_ACCESS_RATE`).

## When an integration breaks

The leader of the core runs the canaries of every published integration every `CHARTER_CANARY_EVERY`, on the owner's access. It compares the answers with `expect` and with the shapes people confirmed at the publication.

| What the canaries find | What happens |
|---|---|
| `CHARTER_CANARY_FAILS` failures in a row | the integration is broken, and its functions tell the model so |
| a canary passes, or a new version is published | the functions work again |
| 401 or 403 | the access becomes `refused` |

The owner sees the state and what changed on the agent page.

## Installation settings

The section `owners` of the integrations file turns the feature on. Without it owners enter no accesses.

```yaml
owners:
  enabled: true
  hosts:
    allow: [example.com]              # domains with their subdomains; empty lets every host
    deny: [internal.example.com]      # wins over allow
  private_networks: [10.20.0.0/16]    # private ranges owners may reach; none by default
  ports: [8443]                       # besides 443 (and 80 with allow_http)
  allow_http: false
  generated_pool: generated           # the pool that runs code a model wrote
  changes: false                      # true lets agents change systems their packages describe
```

`generated_pool` names a pool of `scripts.pools` in the same file: see [Code a model wrote](/generated-code/).

| Variable | Default | What |
|---|---|---|
| `CHARTER_ACCESS_RATE` | `600` | requests an hour of one access |
| `CHARTER_ACCESS_CHECK_TIMEOUT` | `10s` | the check of a key the owner enters |
| `CHARTER_CANARY_FAILS` | `3` | runs of the canaries that fail in a row before an integration is broken |
| `CHARTER_CANARY_EVERY` | `15m` | how often the canaries of an integration run |
| `CHARTER_CANARY_TIMEOUT` | `60s` | one run of the canaries of an integration, under `CHARTER_STEP_TIMEOUT` |
| `CHARTER_PRIVATE_ADDRESSES` | not set | who may let Charter go to a private address for an MCP server added in the interface. Not set: whoever has the platform role, and the administrators when the installation has one organization. `operator`: only the platform role. `off`: nobody, and addresses allowed before are closed |

The variables of trials are in [Code a model wrote](/generated-code/#limits-of-a-trial).

## API

| Request | What |
|---|---|
| `GET /v1/agents/{name}/integrations` | the integrations of the latest version with their state |
| `GET /v1/accesses/{agent}/{integration}/preview` | what the form shows before the key: the rights, the hint, who sees the data |
| `PUT /v1/accesses/{agent}/{integration}` | enters the access |
| `POST /v1/accesses/{agent}/{integration}/check` | checks the key again |
| `POST /v1/accesses/{agent}/{integration}/consent` | agrees to the operations of the new version |
| `DELETE /v1/accesses/{agent}/{integration}` | removes the access |

## Journal and audit

| Record | Where | What happened |
|---|---|---|
| `tool.script_net` | journal | the traffic of a call, with the statuses the system answered |
| `tool.script_denied` | journal | the core refused a request |
| `access.set`, `access.checked`, `access.consented`, `access.revoked` | audit | an access was entered, checked, agreed to or removed |

The common reasons in `tool.script_denied`:

| Reason | Why |
|---|---|
| `operation` | the path is under no operation |
| `access` | there is no working access |
| `private_network` | the address is in a private network or on a port that is not allowed |
| `budget` | the hourly budget is spent |
| `secret_in_url` | the script put a secret into the URL |

<span id="code-a-model-wrote"></span>
<span id="trial-canaries-broken"></span>
<span id="a-system-the-package-describes"></span>

Trials of a draft and the isolation of its code are in [Code a model wrote](/generated-code/). Changes in a system Charter does not know are in [A system the package describes](/package-systems/).
