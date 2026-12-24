---
title: Publish from an object
description: Let an agent that writes packages publish them, after a person confirmed.
---

An agent that writes agents keeps the package in the state of its [object](/objects/). A transition with `action: "@publish"` publishes those files as a version of an agent. The reference builder in [`examples/builder`](https://github.com/charterhq/charter/tree/main/examples/builder) works this way.

## Add the transition

```yaml
transitions:
  - from: request
    to: published
    label: Publish
    action: "@publish"
    params: object/publish-params.json.tmpl
    result_artifacts: .artifacts
```

`params` makes `{"files": [{"path", "content"}]}` of the object, up to 200 files and 256 KiB:

```text
{"files": [{{range $i, $f := .state.package}}{{if $i}}, {{end}}{"path": {{json $f.path}}, "content": {{json $f.content}}}{{end}}]}
```

## What happens

1. A person asks for the transition. The core checks the files as `agentctl validate` does, and checks them again before the wait opens.
2. The wait carries a `summary`: the agent and the version, whether it is new, its launches, the tools and functions it may call, its accounts, its connections and the model class. `schedules`, `systems` and `places` say it in words: the timetable a connection really runs by, the titles of the systems and what each function reads or changes, and where the answers go.
3. A person confirms.
4. One transaction writes the version, its `package` artifact and the new stage.

The version remembers the object and who published it. Its `git_sha` is `object:<id>@<rev>`.

## Choose where it answers

A new agent starts in shadow, and its answers stay in the journal until it has a channel for them. The channel may be chosen with the publication: `places` in `POST /v1/objects/{id}/transitions` is a map from a connection to the ID of a channel.

- The draft proves the channel first with `POST /v1/agents/{name}/channels?object=<id>`. Otherwise the answer is 409 `not_confirmed`.
- The channel is among the parameters people confirm, so it is in the fingerprint.
- The same command with other `places` closes the wait that is open and opens a new one.
- The core writes the channel into the version. The draft stays without changes.

A published agent changes its channel in its [settings](/agents-api/#settings-of-an-agent).

## Who may publish

| Question | Answer |
|---|---|
| Who confirms | the creator of the object or the platform. A draft whose creator has no account, one from before accounts, is confirmed by the platform only (403 `not_publisher`) |
| Where | in the UI or the API. A chat cannot confirm a publication |
| Who owns a new agent | the creator of the object, or whoever confirmed it when the object has no creator |
| Who publishes the next version | the owner of the agent or the platform |

Names of agents are global. The name of another owner's agent is refused as soon as the transition is asked for, and the owner is not named.

## A published agent starts in shadow

`@publish` grants nothing. A connection without a grant runs in shadow on the journal only, whatever `status` it declares. No chat listens to it, and only its owner talks to it in the UI.

A connection runs live, or in shadow with its shadow channel, only by a grant of the platform. The grant is for a version and its surface:

- the actions and how they are confirmed;
- where it answers and its chat accounts;
- its sources, with places and who may talk;
- its schedules.

A later version within the surface runs at once. One past it waits, `pending` in `GET /v1/agents`, while the granted one keeps running.

```sh
agentctl agents live <agent> <connection> --version <v> [--mode live|shadow] [--reply-redirect]
agentctl agents live <agent> <connection> --revoke
```

`--revoke` takes the grant away and closes the open waits of the connection. A launch names another place to answer (`X-Charter-Reply-Channel`) only under a grant with `reply_redirect`.

The owner turns a connection live on the Settings tab once everything it does is allowed: see [Agents](/manage-agents/#turn-an-agent-live).

A publication of the platform itself, by `agentd apply` or by `agentctl publish` with a platform token, grants each connection what it declares.

A server or a skill source with `agents: "*"`, or without `agents`, serves the agents of the service account only. An agent of an owner has to be named there.

## Why a publication is refused

These codes come when the transition is asked for. If the registry changed by the time of the confirmation, the confirmation gets 403 with the same code.

| Status and code | Why |
|---|---|
| 422 `invalid` | the package does not load. `problems` lists why |
| 422 `too_large` | more than 200 files or 256 KiB |
| 422 `self_target` | the package is named as the agent that writes it |
| 422 `name_taken` | the name belongs to an agent of another owner |
| 422 `identity_taken` | another agent uses the account |
| 422 `tool_key` | the integrations registry already gives the name an access or a key |
| 422 `schema_changed` | the new version removes or retypes a field of its object |
| 409 `version_changed` | the version is published already, with other files |
| 409 `base_changed` | the current version did not come from this object: see [Drafts of agents](/agent-drafts/#publish-the-draft) |
