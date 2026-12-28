---
title: Agents API
description: The requests behind the Agents tab, the chat, approvals, search and versions.
---

Use these requests to build your own screen or script over agents. They are what the web UI calls. A caller sees their own agents, an administrator all agents of the organization; service tokens get `403`.

```sh
curl -H "Authorization: Bearer $CHARTER_TOKEN" "$CHARTER_URL/v1/agents/ticket-triage"
```

## Agents

| Request | What it gives |
|---|---|
| `GET /v1/agents` | every agent you see, with its state and activity |
| `GET /v1/agents/{name}` | one agent, plus `nodes` |
| `GET /v1/agents/{name}/topology` | the scheme of the latest version |
| `GET /v1/agents/{name}/flow?period=24h\|7d\|30d` | how far objects get by their stages. `7d` by default |
| `PATCH /v1/agents/{name}` | sets the alias, the colour and who sees it |

An agent in the list has:

- its description, `digest`, alias and colour, its `state` and its `mode`;
- what it does now, and its last finished run;
- its runs and failures of 24 hours;
- the runs going on, stuck and waiting for a person.

The number of queries does not grow with the number of agents. The UI asks again every 3 seconds while the tab is shown.

### State

The first one that fits is taken, from the top:

| `state` | What it means |
|---|---|
| `stopped` | the agent, or each of its connections, is stopped |
| `paused` | the agent, or each of its connections, is paused |
| `broken` | a run is stuck |
| `waiting` | an approval is open |
| `working` | a run goes on |
| `broken` | the last finished run failed |
| `idle` | none of these |

While the journal does not answer, an agent that is not stopped or paused is `unknown`.

### Mode

| `mode` | Connections |
|---|---|
| `awaiting_grant` | something of a connection waits for a grant |
| `live` | all are live |
| `shadow` | all are in shadow |
| `mixed` | some are live, some in shadow |

### Nodes, topology and flow

`nodes` has the objects on each stage. By scenario it has what goes on, the day and the run going on now: its last call of a function or its step, the number of model calls, how long it runs and what it has spent.

The topology has the stages and transitions of the object. For each scenario it has how it starts and the steps of a run: input, the model with its tools, the check of the answer, the checks of the result, an approval, the action, the answer. It leaves out instructions, persona, templates, knowledge, parameter values, channels and people.

The flow counts how many objects reached each stage, stand on it and were sent back, and how often each transition moved them. An agent without an object gives `409 not_enabled`.

### Alias and colour

`PATCH /v1/agents/{name}` takes `{"alias", "color"}` from the owner or an administrator. A field left out stays, `null` or `""` clears it. An alias is unique in any case of letters (`409 alias_taken`). A new version and a transfer keep both.

### Who sees it

`visible_to` in the same request says who sees the agent in the chat besides its owner and the administrators. It works at once and makes no version. All fields of a request are written together or not at all.

| `visible_to` | Who |
|---|---|
| `owner` | nobody else. Every new agent starts so |
| `org` | everybody in its organization |
| `installation` | every organization. Only the platform team sets it or takes it back, for an agent of the default organization |

`GET /v1/agents/{name}/settings` gives it in `access`, with the web sources of the connections and the users and groups they name.

People who come in this way get the chat and their own talks. Everything else of the agent stays `404` for them.

## Control

| Request | Body |
|---|---|
| `POST /v1/agents/{name}/pause`, `/stop`, `/resume` | `{"reason", "connection"}` |
| `POST /v1/runs/{id}/cancel` | `{"reason"}` |

The answer to `stop` counts `cancelled_waits` and `cancelled_runs`. What each does is in [Control agents](/manage-agents/).

## Settings of an agent

| Request | What |
|---|---|
| `GET /v1/agents/{name}/settings` | how connections run, and in `needs` what is missing to go live and whom to ask |
| `POST /v1/agents/{name}/settings/preview` | what a change does before it is saved, with a `digest` |
| `POST /v1/agents/{name}/settings` | saves the change with the `digest` of the preview |
| `POST /v1/agents/{name}/channels` | `{channel}`: a link to the channel, its name, its ID or `@me` for the direct messages of the caller. Sends a code there and answers 202 `{channel, title, expires_in}`, or 200 with `confirmed` when no code is needed |
| `POST /v1/agents/{name}/channels/confirm` | takes the code back |
| `PUT /v1/organization/settings` | `{"live_by": "admin"}` or `{"live_by": "owner"}`, for administrators |

The bot finds a channel by a link or a name only where it is a member. A closed channel is found only for a person who is in it. In every other case the answer is the same 404 `channel_not_found`, with the login of the `bot` to add. Two channels of one name give 409 `channel_ambiguous`: send a link.

A channel is proved for each agent by its code. The direct messages of a person are proved once: the next agent of the same person gets them without a code, and the audit log says so. A token always needs a code.

With `check: true` the call sends nothing. It answers 200 `{channel, title, confirmed, waiting}`: which channel it is, whether the right is there, and whether a code sent before still waits.

`?object=<id>` on both calls means the draft of an agent instead of the agent.

## Approvals

| Request | What it gives |
|---|---|
| `GET /v1/waits[?agent=&after=]` | the open approvals you may answer, the oldest first, 200 a page |
| `GET /v1/waits/{id}` | one open approval: the action, its parameters and the fingerprint an answer names |
| `POST /v1/waits/{id}/preview` | `{"steps": [ids]}`: what becomes of every step of a question about several changes when only these are agreed to |
| `POST /v1/waits/{id}/resolve` | `{"decision": "approve" or "reject", "fingerprint", "steps": [ids]}`: an answer. `steps` are the ones agreed to, without it all; 422 `steps_changed` when they are not what the preview leaves |

- `next`, when there are more, is the `after` of the next page. `total` counts from `after` on.
- The list follows the same rule an answer is checked with.
- A member of an object of someone else's agent sees only the name of that agent.
- An approval in a talk of yours has its `conversation`.

## Chat

`GET /v1/chat?limit=&before=` is the list of the chat in the UI. `next` goes into `before` for the next page.

| Field | What |
|---|---|
| `builder` | the agent that writes agents, named by `CHARTER_BUILDER=<agent>/<connection>`. `null` if none is named, it is not published, or you may not talk to it |
| `drafts` | objects of the builder where your account has a role, the last changed first |
| `conversations` | those about the drafts of the page, the last spoken in first. `running` while an answer is under way |
| `agents` | on the first page: the agents you own or may talk to |

Each draft has the `agent` it is the draft of, or whose current version was published from it. The number of queries does not grow with the number of drafts.

The first page also adds your last 200 talks with agents to `conversations`. They have `agent` instead of `object`, and `waiting` when a person has to answer.

Each of `agents` has `talk`:

| Field | Values |
|---|---|
| `connection` | the connection you talk through |
| `mode` | `active`, or `shadow` with the reason in `why`: `shadow`, `ungranted` or `no_web` |
| `closed` | why nothing can be said: `paused`, `stopped`, `no_talk` or `object` |

## Search

`GET /v1/search?q=&kinds=objects,runs` serves the command palette. The query has 2 to 200 characters. The answer has up to 8 of each kind, and only what you may see.

| Kind | Found by | Order |
|---|---|---|
| objects | the id, or a part of the title. An archived object only by its id | the same title, its start, the start of a word, anywhere; newer first within each |
| runs, at any age | the id | newest first |
| runs of the last 30 days | the key of the object, the id of the delivery, `trace_id`, a part of the error | newest first |

- Who sees an object is the same as for `GET /v1/objects/{id}`.
- `match` says what a run was found by. The error is cut to 200 characters.
- Errors are searched among the 20 000 newest failed runs you see. Bodies of steps are not searched.
- Runs accepted before the core began to write `trace_id` are not found by it.
- The database folds case: with a C locale only Latin letters fold.

| Error | Why |
|---|---|
| `400 bad_query` | the query is too short or too long |
| `400 bad_kind` | the kind is unknown |
| `503 unavailable` | no connection to the journal within 300 ms, or the query took more than 300 ms |

## Versions

| Request | What it gives |
|---|---|
| `GET /v1/agents/{name}/versions` | the versions, newest first, with the files each changed against the previous one with files |
| `GET /v1/agents/{name}/versions/{version}/files` | the files of a version |
| the same with `?path=` | one file with its content |

Text comes up to 256 KiB; a longer file is cut and says so. A binary file has no content.

A version keeps the files its publisher sent, through `agentctl publish`, `agentd apply` or `@publish`: at most 2000 files and 32 MiB. Files and folders that start with a dot, and the brief, are left out. Versions published before Charter kept files have none.
