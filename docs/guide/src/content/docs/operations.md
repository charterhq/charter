---
title: Running Charter
description: Model provider, commands, the agent console and settings.
---

## Model provider

The provider needs an OpenAI-compatible `chat/completions` with the JSON response format and tool calls. `CHARTER_MODEL_URL` is its base address with the version path, as in the OpenAI SDK (`https://api.example.com/v1`); a local provider without a key takes any string as the key. Until the image is released, `CHARTER_IMAGE=charter:local` builds it from the checkout. `deploy/compose/quickstart-check.sh` checks the whole path, from `up` to an answer of the builder.

Without ClickHouse, a chat or tools the core starts with a warning per missing driver. A run that needs one fails at once and names the settings to set; `GET /v1/status` (platform callers) shows what is configured.

## Run

```sh
agentd apply examples/ticket-triage   # load a package into the registry
agentd serve                          # API on CHARTER_LISTEN, drivers from CHARTER_* variables
agentctl runs ticket-triage           # CHARTER_URL, CHARTER_TOKEN
agentctl cancel <run-id> "old version" # stop a run before its action (the platform only)
```

A run stopped before its action (`POST /v1/runs/{id}/cancel {"reason"}`, `agentctl cancel`, the Stop button of the run panel) ends `cancelled` with who stopped it and why: the running step is cut, a pending approval is closed, the place the run answers in gets a short notice, and the idempotency key and the delivery of its input are freed, so the same input starts a new run. A run in its action, its delivery or its record refuses with 409 `run_acting`.

See `deploy/compose/charter.env.example` for driver settings.

## Agents

The "Agents" tab is the console of the agents a person sees: an owner their own agents, the platform every agent.

- `GET /v1/chat?limit=&before=` is the list of the chat in the UI: `builder` – the agent that writes agents, named by `CHARTER_BUILDER=<agent>/<connection>` (null when the installation names none, it is not published, or the caller may not talk to it), `drafts` – its objects where the caller has a role by account, the last changed first, each with the `agent` it is the draft of or whose current version was published from it, and `conversations` about the drafts of the page, the last spoken in first, `running` while an answer is under way. The first page adds `agents` – those the caller owns or may talk to, each with `talk`: the connection, the `mode` (`active`, or `shadow` with `why`: `shadow`, `ungranted`, `no_web`) and `closed` when nothing can be said (`paused`, `stopped`, `no_talk`, `object`) – and the caller's talks with them (`agent` instead of `object`, `waiting` for a person), the last 200. `next` goes into `before` for the next page. The number of queries does not grow with the number of drafts.
- `GET /v1/agents` gives each agent with its description, `digest`, alias and colour, its `state` (`stopped`, `paused`, `broken`, `waiting`, `working`, `idle`, by that priority; `unknown` while the journal does not answer), its `mode` (`awaiting_grant`, `live`, `shadow` or `mixed`, from the grants of its connections), what it does now, its runs and failures of 24 hours, the runs going on, stuck and waiting for a person, and its last finished run. The number of queries does not grow with the number of agents; the UI asks again every 3 seconds while the tab is shown.
- `GET /v1/agents/{name}` adds `nodes`: the objects on each stage and, by scenario, what goes on, the day and the run going on now in words of the journal – its last call of a function or its step, the number of model calls, how long it runs and what it spent so far.
- `GET /v1/agents/{name}/topology` is the scheme of the latest version: the stages and transitions of its object, and for each scenario how it starts and the steps of its run – input, the model with its tools, the check of the answer, the checks of the result, a person's approval, the action, the answer. Instructions, persona, templates, knowledge, parameter values, channels and people are not in it.
- `GET /v1/agents/{name}/flow?period=24h|7d|30d` counts how far objects get by the moves of their stages: how many reached each stage, stand on it, were sent back, and how often each transition moved them (`409 not_enabled` for an agent without an object).
- `GET /v1/waits[?agent=&after=]` lists the open approvals the caller may answer, by the same rule an answer is checked with, the oldest first, 200 a page; `next`, when there are more, is the `after` of the next page, and `total` counts them from `after` on. A member of an object of someone else's agent sees the agent's name only. An approval in a talk of the caller has its `conversation`. `GET /v1/waits/{id}` gives an open one to whoever may answer it: the action, its parameters and the fingerprint an answer names.
- `GET /v1/search?q=&kinds=objects,runs` finds what the caller sees by a query of 2 to 200 characters, up to 8 of each kind, for the command palette. Objects by their id or a part of the title (the same title first, then the start, the start of a word, anywhere; newer first within each), an archived object only by its id; who sees an object is the same as for `GET /v1/objects/{id}`. Runs of the agents the caller owns (all for the platform), newest first: by id at any age; of the last 30 days by the key of their object, the id of their delivery, their `trace_id` and a part of their error among the 20 000 newest failed runs the caller sees; `match` says which, the error is cut to 200 characters, bodies of steps are not searched. `trace_id` is written for runs accepted from this version on: older runs are not found by their trace. Case is folded by the database: with a C locale only Latin letters fold. It shares the pool of the journal but waits 300 ms for a connection and 300 ms for the query, then answers `503 unavailable`; an unknown kind is `400 bad_kind`, a query too short or too long `400 bad_query`.
- `GET /v1/agents/{name}/versions` lists the versions, newest first, with what each changed against the previous one with files; `GET /v1/agents/{name}/versions/{version}/files` lists the files of a version and `?path=` gives one with its content (text up to 256 KiB, a longer file is cut and says so, a binary file has no content). A version keeps the files of its package as its publisher sent them – through `agentctl publish`, `agentd apply` and `@publish` alike, at most 2000 files and 32 MiB, without files and folders starting with a dot and without the brief. Versions published before keep none.
- `PATCH /v1/agents/{name}` `{"alias", "color"}` sets the alias and the colour of the agent in this installation (the owner or the platform; a field left out stays, `null` or `""` clears it). An alias is unique in any case (`409 alias_taken`); a new version and a transfer keep both.
- `POST /v1/agents/{name}/pause|stop|resume` `{"reason", "connection"}` switches the agent or one connection, with a reason up to 500 characters. A pause lets what began finish: new events end as `suspended` at the filter, running runs go on and open approvals are still answered. A stop also closes the open approvals and cuts the runs asking the model (`cancelled`, with the reason); a run already acting finishes, a queued one ends at the model with no call; the answer counts `cancelled_waits` and `cancelled_runs`. A pause over a stop is `409 stopped`; what the platform paused or stopped only the platform changes (`409 off_platform`). `agentctl pause|stop|resume <agent> <reason> [connection]` does the same.
- The page of an agent and the menu of its card (a right click) pause, stop and start it with a reason, stop one run, and for the platform transfers the agent and grants or revokes the live mode of a connection, through the routes above in [Accounts and owners](/access/#accounts-and-owners). Taking a connection out of the live mode works at once for the runs already going: those asking the model are cut (`cancelled`), open approvals are closed, the next call with side effects is refused, and a run that has not acted yet ends without an answer. A call already sent to another system is not taken back, and the answer of a run that has acted still goes out. Runs in shadow go on.

## Drivers

The model driver takes one of two families of settings, never both:

| Variables | What |
|---|---|
| `CHARTER_MODEL_URL`, `CHARTER_MODEL_KEY` | an OpenAI-compatible provider called directly: requests go to `<url>/chat/completions` |
| `CHARTER_BIFROST_URL`, `CHARTER_BIFROST_KEY` | a Bifrost gateway: requests go to `<url>/v1/chat/completions` with `x-bf-*` attribution headers |
| `CHARTER_MODEL` | the model for classes `CHARTER_MODEL_CLASSES` does not name; without that map, for every class |
| `CHARTER_MODEL_CLASSES`, `CHARTER_MODEL_PARAMS` | model and request parameters per class |
| `CHARTER_MODEL_PRICES` | USD per 1M tokens by `provider/model`, `provider` or, for a direct provider, the model name; a call without a price has no cost in the run record (`null`), not 0 |

A missing driver is not replaced by a stub: without a model every run fails, without tools an action or a step with tools fails, without a chat a run that should answer in a chat fails, all at once and with the settings to set. A run with no place to answer (a scenario call, a webhook without a reply address) keeps its answer in the run. Without `CHARTER_CH_URL` the journal is Postgres: the runs themselves.

`CHARTER_JOURNAL_RETENTION_DAYS` deletes finished runs without an object and a conversation older than that many days, with their steps, bodies, drafts, waits, deliveries, idempotency keys, artifacts and journal records: in batches at start and every 6 hours, skipping runs in work and records not yet shipped to ClickHouse. Unset or `0` keeps the runs. With it the job also deletes journal events older than that, of any run, a live run of an object too. The same job deletes bodies of steps after `CHARTER_JOURNAL_BODY_RETENTION_DAYS` (30 by default), so it runs on every installation unless both are `0`. A delivery repeated after its run is deleted starts a new run.

`CHARTER_STEP_TIMEOUT` (a Go duration from `1m` to `2h`, `10m` by default) is how long one step of a run may take: the worker job and, a minute less, a tool call (`call_timeout` of a server). A step stuck past it plus 5 minutes is picked up again. Raise it for agents whose model step reads and thinks for long, e.g. `30m` for a review of a large document.

The model is always called with a stream (`stream: true`); `CHARTER_MODEL_IDLE_TIMEOUT` (`10s` to `30m`, `120s` by default) is how long the stream may go without a part before the call is cut. A model timeout – the gateway timed out, the stream broke or went silent – repeats the step once, then fails the run with the cause; other errors of a step are repeated up to 5 attempts. A provider that answers `stream: true` with 400 fails every run. A call that ends without usage has an unknown cost.

A source that presses the same button twice tells the core which is which by the body: with `X-Charter-Object-Key` a second delivery of the same body ends `skipped`, a body with a new press id (any field that changes per press) is a new run, whatever became of the last one. Deliveries and repeats are told apart per connection: one event in two connections of an agent runs in each.
