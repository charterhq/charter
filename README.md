# Charter

Agent platform by contract. A team describes an agent in a package (role, scenarios with triggers and input and output schemas, tools, autonomy, budget), and Charter runs it: every run goes through the same ten steps, with duplicate filtering, output validation, approvals bound to exact parameters, budgets that stop a run, a kill switch and a run journal.

Charter owns the contract and every run. Existing tools plug in as drivers behind Charter interfaces: an orchestrator for triggers, an LLM gateway for models, MCP servers for tools, Git as the source of truth, a chat for people, a store for the journal.

Status: early development, not ready for use.

## Layout

| Path | What |
|---|---|
| `cmd/agentd` | core service |
| `cmd/agentctl` | CLI |
| `cmd/charter-runner` | runner of package scripts |
| `internal/run` | run state machine (accept, filter, prepare, model, validate, check, approve, execute, respond, record) |
| `internal/pkg` | v1 package format: load, JSON Schema and semantic checks, compile for the engine |
| `internal/registry` | agents, immutable package versions, kill switch |
| `internal/api` | HTTP API `/v1`: team hooks, calls, launches (alertmanager, raw), approvals, kill switch, runs, agents |
| `internal/driver` | driver interfaces |
| `internal/scripts`, `internal/runner` | package scripts: the queue, the listener and the proxy of endpoints in the core; the sandbox and the socket of a call in the runner |
| `web/` | web UI (React, Vite); the build is embedded into agentd by `internal/webui` and served at `/ui/` |
| `drivers/` | driver implementations; `stub` for tests |
| `schemas/` | JSON Schemas of the v1 package format |
| `examples/` | example agent packages |
| `migrations/` | PostgreSQL schema |
| `deploy/` | compose, systemd and the image of the runner |

## Quick start

Charter needs only Postgres and an OpenAI-compatible model provider. The quick start runs both in Docker and applies the reference builder, an agent that designs agents together with you.

```sh
git clone https://github.com/charterhq/charter && cd charter
cp deploy/compose/quickstart.env.example deploy/compose/quickstart.env
# fill in quickstart.env: the provider address, key and model, an API token of 16+ characters,
# a Postgres password (the same one in CHARTER_DATABASE_URL)
docker compose -f deploy/compose/quickstart.yml up -d
```

Open the address of `CHARTER_PUBLIC_URL` (`http://127.0.0.1:8080/ui/` by default; the core refuses a login from another host with `cross_site`), sign in with the API token, press "Create an agent" and describe the job. Runs are listed by `GET /v1/runs` and `agentctl runs`.

The provider needs an OpenAI-compatible `chat/completions` with the JSON response format and tool calls. `CHARTER_MODEL_URL` is its base address with the version path, as in the OpenAI SDK (`https://api.example.com/v1`); a local provider without a key takes any string as the key. Until the image is released, `CHARTER_IMAGE=charter:local` builds it from the checkout. `deploy/compose/quickstart-check.sh` checks the whole path, from `up` to an answer of the builder.

Without ClickHouse, a chat or tools the core starts with a warning per missing driver. A run that needs one fails at once and names the settings to set; `GET /v1/status` (platform callers) shows what is configured.

## Validate a package

```sh
go run ./cmd/agentctl validate examples/ticket-triage
```

The format is ahead of the core. `agentctl fields` prints what this core does with each field: `executed`, `described` (kept for people and review), `unenforced` (required by the format, not enforced yet: validation warns) or `unsupported` (validation fails when the field is set). A package never passes with a field the core would silently ignore.

A `brief.md` at the package root – the request in plain words, why the agent exists – is not part of a version: it is neither published nor counted in the source digest, so editing it needs no new version.

## Parameters and knowledge

A scenario declares parameters as JSON Schemas with defaults (`spec.params`); a connection sets the team's values (`spec.params`), checked against those schemas, and a parameter without a default must be set by every connection that enables the scenario. Knowledge files live in the package under `knowledge/` and are named in `agent.yml` and in connections (`knowledge: [{path: knowledge/people.yml}]`), up to 256 KiB per agent; the core does not read other repositories. Skills are instructions the model follows, unlike knowledge, which is data: a skill is a folder of the package named in `agent.yml` (`skills: [{path: skills/review, files: [SKILL.md, reference.md]}]`, `SKILL.md` by default), its files count into the same 256 KiB, and the journal shows which skills of which version a run had. Scripts in a skill folder do not run; `validate` says so. `metadata.version` in the front matter of `SKILL.md` is the version its owner gives; the journal and the publish summary show it apart from the version of the package or the tag. A skill may also live in a git repository of its owner: the integrations file names the repository (`skill_sources: [{name: team-skills, url: https://git.example.com/qa/skills.git, auth: {type: basic, username: reader, secret: skills-read}, agents: [req-review]}]`, the secret bound to the origin of the repository like the keys of servers), and the package names the folder and the tag (`skills: [{source: team-skills, path: skills/req-review, version: v0.4.0}]`). The core fetches the folder when a new version of the package is published and keeps a snapshot with the commit; publishing the same version again, replicas and runs never read git. A tag moved to another commit refuses the publication (`409 skill_moved` with both commits) until a new tag or until the platform team forgets the snapshot (`agentctl skills forget <source> <path> <tag>`); git that does not answer is a warning when the snapshot exists. `agentctl publish <dir> --dry-run` checks the package and fetches its skills without storing anything. A new agent belongs to an owner: a platform token names it (`agentctl publish <dir> --owner <account-id>`, `422 owner_required` without it), the agent keeps its owner on every next version, and a name of another owner's agent is refused before skills are fetched (`409 name_taken`). A run gets, after the persona and the instructions, the skills, the agent's knowledge, then its connection's, then the parameters; the response template sees them as `.params`.

A scenario may check its result after the schema (`checks: {template: checks.tmpl, count: {items: findings, by: severity}}`): the template, in the dialect of the response template with `where field value list`, prints one problem per line, and a problem sends the answer back to the model once, with the rejected answer; a second failure makes the run invalid. A line that starts with `warning: ` is only written to the journal. `count` counts the items of an array of the result by a field in the event of each check. `quote text "tracker.get_issue" (source "wiki.get_page" "id" .output.pages)` in the checks searches a quote of the result in what the model got in the run – the input (`"input"`), the knowledge and skills (`"knowledge"`), the answers of a function, or of the calls whose argument is one of the values – and gives `""` when it is there, `other_source`, `not_found`, or `unverifiable` when the answer it should be in was cut. Texts are compared by letters and digits, without case, diacritics, JSON escapes, HTML entities and tags. What the model read is kept until the run is recorded, up to `CHARTER_RUN_SOURCES_MAX_BYTES` (4 MiB by default), and a new attempt of the model gets it as already read. `action_render: [{field: body, template: comment.tmpl}]` draws a field of the action arguments from the result, so the model gives data and the template the text people read. `agentctl eval --connection <name>` runs cases with a team's parameters and knowledge, a case may set its own `params`.

## Evaluate a package

```sh
CHARTER_URL=... CHARTER_TOKEN=... go run ./cmd/agentctl eval examples/ticket-triage
```

Every case of `eval/cases/*.yml` goes through the core the way a live run goes: input schema, the model step with the scenario tools, output schema with one retry. Nothing is published or recorded, no action runs, nobody gets an answer, and the action function is not offered to the model. `expected` fields and typed checks (`path` with `equals`, `matches`, `contains`, `exists`; `action`; `outcome` – the result the model named, `null` for none) are checked by code; a check written as plain text is a criterion for the judge model (`CHARTER_EVAL_JUDGE_CLASS`, the scenario model class by default). Evaluation calls the model and costs money, so it takes a platform token, runs only an agent of the caller or a new name, and goes to the audit (`eval.run`).

## Run

```sh
agentd apply examples/ticket-triage   # load a package into the registry
agentd serve                          # API on CHARTER_LISTEN, drivers from CHARTER_* variables
agentctl runs ticket-triage           # CHARTER_URL, CHARTER_TOKEN
agentctl cancel <run-id> "old version" # stop a run before its action (the platform only)
```

A run stopped before its action (`POST /v1/runs/{id}/cancel {"reason"}`, `agentctl cancel`, the Stop button of the run panel) ends `cancelled` with who stopped it and why: the running step is cut, a pending approval is closed, the place the run answers in gets a short notice, and the idempotency key and the delivery of its input are freed, so the same input starts a new run. A run in its action, its delivery or its record refuses with 409 `run_acting`.

See `deploy/compose/charter.env.example` for driver settings.

## Journal

Every run records its stages and the steps inside them: calls of the model and of tools, the action, the delivery of the answer. A step has its status, error, time and, for a model call, tokens and cost. Errors are masked: the keys, tokens and passwords of the settings never reach the journal.

- The usage of a run (`usage` in `GET /v1/runs/{id}`) is the sum over all attempts, failed ones included, settled against the total the model driver reports.
- `GET /v1/journal/runs` and `GET /v1/journal/runs/{id}` are for the platform team (`CHARTER_PLATFORM`, `CHARTER_PLATFORM_GROUP`); the web UI shows them in the "Journal" tab. The journal reads through a pool of its own and answers `503 unavailable` when the database is busy.
- The feed takes a window (`period` from `15m` to `90d`, or `from` and `to`) and filters by status, category, agent, scenario, connection, trigger, model and errors: values by comma (`status=failed,invalid`), an exclusion with `!` (`agent!=builder`), `-` for a run without the value (`trigger=-`, a facet gives it as `""`). It pages by `cursor` and polls with `since`. `GET /v1/journal/facets` counts the values of each field over the window and the other filters.
- A category tells a run apart before its result is known: running, stuck (an approval more than 60 s past its deadline, or no change of stage and no job for longer than the rescue time), not successful, a conversation turn, no results declared.
- A run records at most 10 000 steps. A write of a step that does not finish in 2 s stops the writes of that attempt; the run goes on, and the journal notes how many steps it missed.
- A step keeps its body: what a model call added to the conversation and what the model answered, the arguments and result of a tool, the parameters and answer of an action, the message of a delivery. The run input and tool results are referenced, not copied; the instructions of a model stage are kept once per text, by hash. `GET /v1/journal/runs/{id}/steps/{seq}/body` returns a body (`state`: `stored`, `expired` after its retention, `none`), and every read is recorded in `audit` as `journal.body`.
- Bodies are masked first and clipped after: `CHARTER_JOURNAL_MAX_BODY` limits the input and the output of a step (256 KiB), `CHARTER_JOURNAL_MAX_RUN_BODIES` all bodies of a run (50 MiB; past it the steps go on without bodies and the run gets one `run.warning`). `CHARTER_JOURNAL_BODIES=off` stops new bodies for the installation, `spec.journal.bodies: false` for an agent; bodies already kept stay until their retention.
- `CHARTER_JOURNAL_BODY_RETENTION_DAYS` (30 by default, `0` keeps them) deletes the bodies of every run, of objects and conversations too; the step rows stay. Instructions go a day after that once no run uses them.
- The run panel shows the steps as a tree and a waterfall on one time scale, with one selection; a stretch longer than 10% of the run without steps (a wait for approval) is squeezed to a break. A run of more than 5000 steps shows its stages, its failed steps with the steps above them and its last 1000 (`steps_truncated`); the sums cover all steps. ↑ ↓ move between steps, ← → between runs.
- A model call reads as a chat: what it added, the answer with its tool calls and reasoning, as inert text. `GET /v1/journal/runs/{id}/steps/{seq}/context` returns what the call saw, up to 2 MB: the instructions, the run input (masked, clipped by `CHARTER_JOURNAL_MAX_BODY`, shown only while the body of the first call of that stage is kept) and the calls of the same attempt with tool results in place; older calls go first when it is over. It is not the exact request: the answer schema the driver adds, tool definitions and the text of files are not kept (`partial: true`). Every read is recorded in `audit` as `journal.context`.
- `GET /v1/journal/stats` returns the numbers of the window and of the window of the same length before it: runs, finished, ok, p50 and p95 of the duration without the wait for an approval, tokens, cost with the runs of unknown price, stuck runs, and `retention_days`. `GET /v1/journal/histogram` counts the runs by column (`group=status|category|agent`): a minute up to 2 hours, 10 minutes up to a day, an hour up to 7 days, a day up to 90 days from the local midnight of `tz`, then a week; empty columns come too. The UI shows the change of a number only past 5%, colored by whether it got better.
- A package declares the results its runs may come to, each with a polarity: `spec.outcomes` of the agent (`id`, `label`, `polarity`: `positive`, `negative` or `neutral`). A scenario narrows them with `outcomes: [id…]` (`[]` – none) and names the result a successful action sets with `action_outcome`; a transition of the object names its result with `outcome`. The result stands once the action is done, even if the answer then fails to reach people; if the core goes down between the call of a tool and the commit of its stage, the run ends with an unknown outcome and no result. Of several results the most trusted source wins (an action, then a transition, then the agent's words), at equal trust the last one; `run_outcomes` keeps every one.
- The model names the result itself when its scenario declares results and its output schema is an object: the core adds to the schema the field `_charter_outcome` (an id of the scenario's results or `null`, required) and to the instructions a line per result with its label. The field is taken out of the output before it is checked and stored; the core records it as the agent's words only when the run ends `ok` and the id is among the scenario's, otherwise the run gets a `run.warning`. The words are the weakest source: an action's result stays and the words go to the history as not accepted. A package cannot declare `_charter_outcome` in its output schema; results with an output that is not an object load with a warning, the model then names none.
- People rate an agent's answer in a web conversation with a thumb up or down, change the rating or take it back (`PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating`, a person only, one who may talk to the agent; a bearer token gets 403). A rating beats the result: the effective polarity of a run is the last current rating of anybody, else the polarity of its result; every rating stays in `run_ratings`. Rating is on for every scenario with a web conversation; `spec.feedback` with `unit: response` says so, `unit: item` is not supported.
- The journal counts by them: a run is positive, negative or neutral by its effective polarity, else not successful, a conversation turn, results not declared or no result; filters `polarity`, `outcome`, `outcome_source`; the numbers of the benefit – the share of positive runs and of runs without a result over the runs with results, the cost of the benefit (all the money of agents that declare results over their positive runs) and the cost of a positive run.
- The "Journal" tab keeps its state in the address – the window, the filters, the open run and step, the view of the steps – so a link opens the same view; the default window is remembered in the browser. Dragging over the histogram zooms into a stretch; its legend filters by outcome. Live mode asks for what changed every 10 seconds, for windows up to 24 hours and only while the tab is shown; new runs wait in a "N new" row while the feed is scrolled, a run is open or live mode is paused.
- `GET /v1/journal/runs/{id}/neighbors` lists up to 5 runs before and 5 after a run of the same conversation or, without one, of the same object.

## Launches

A scenario names logical sources in `spec.triggers`; a team's connection (`connections/<team>.yml`) binds them to its events. A source the connection does not list does not launch the agent for that team.

```yaml
spec:
  scenarios: [triage]
  triggers:
    alerts: {receiver: alertmanager}            # event source: webhook format, alertmanager or raw
    smoke: {schedule: "CRON_TZ=Europe/Moscow 0 9 * * *", input: {probe: true}}  # schedule source
  channels: {reply: <channel-id>, shadow: <channel-id>}
  status: active                                # shadow: answers go to the shadow channel only, nothing is executed; paused: no launches
```

| Trigger type | How it reaches the core |
|---|---|
| `event` | `POST /v1/hooks/{agent}/{connection}/{source}` with a bearer token, body in the receiver format |
| `schedule` | the core: every minute the River leader launches occurrences due in the last 10 minutes, each once (`CHARTER_SCHEDULE_TZ` for crons without `CRON_TZ`, UTC by default) |
| `call` | `POST /v1/agents/{agent}/scenarios/{scenario}/call?connection=&wait=` or `agentctl call` |
| `message` | a channel driver: `POST /v1/conversations/{agent}/{connection}/{source}` with `conversation`, `message_id`, `author`, `text`, `reply`; or `agentctl say` |

The answer goes to the thread the launch came from, else to `channels.reply`.

## Conversations

A message is a run like any other. The core keeps the conversation (`conversation_messages`), answers messages of one conversation in order and, with `memory: thread`, puts earlier turns into the input:

```json
{"conversation": "...", "message": {"author": "...", "text": "..."}, "history": [{"role": "user|agent", "author": "...", "text": "...", "at": "..."}]}
```

The response template may cut a long answer into messages with `{{ thread }}`: the text before its first call is the main message, each next piece a message in the thread of the main one. The main message goes where the run answers (the thread of the launch, if any, else the root of the channel), the parts follow under it in order, at most 50 messages: the main one, 48 parts and one that says how many did not go out. Each message the channel took is remembered at once, so a repeated delivery posts only the rest, under the same main message. The blocks `done` and `rejected` are cut the same way; a conversation about an object keeps the pieces as one message of the agent, joined with an empty line. `{{ thread }}` in checks or `action_render` fails `validate`. A message the channel refuses (4xx other than 408 and 429: over its length limit, a root that is gone) fails the run at once, without repeats. In Mattermost a thread of a channel is a conversation of its own, while a direct message channel is one conversation and a thread in it only says where the answer goes.

`users` on a message source in the connection lists who may talk to the agent; others get 403 and the driver tells them. A source with `receiver: web` may also name `groups`: OIDC groups of people who talk to the agent in the UI. The core knows no chat: a driver maps its threads to conversation IDs.

An act scenario in a conversation names the output field with the action arguments, `spec.action_input: draft`. A turn without the field is an answer; a turn with it shows the answer with Approve and Reject buttons bound to the draft fingerprint. A newer message in the conversation replaces a pending draft. After the decision the template block `done` or `rejected` renders the outcome, with `.action.input`, `.action.result` and `.action.by`.

## Objects

An agent with `memory: object` works on business objects that the core keeps: a draft agent and its brief for an intake agent, say. `spec.object` in the card names the JSON Schema of the object state, a template of the first message of a conversation and the stages people see:

```yaml
spec:
  memory: object
  object:
    schema: object/schema.json          # title is the label of a field, description the question an empty field asks
    opener: object/opener.md.tmpl       # .Title, .Missing (fields with .Title, .Question), .Filled, .Total
    stages:
      - {id: request, title: Request, artifacts: [{kind: brief, title: Brief}]}
      - {id: review, title: Review, artifacts: [{kind: package, title: Package}]}
    labels:
      frozen: The brief went out with the request.   # shown once the object left its first stage
    views:
      - {id: package, title: Package, template: object/package.yaml.tmpl}
```

A scenario with a trigger of type `object` is one people start over the object, a review say: `spec.object` names its button (`label`), the fields its input carries (`reads`, all when empty) and the fields its `state_ops` may change (`writes`, none when empty; an operation on another field sends the model back once). `POST /v1/objects/{id}/runs {"scenario", "rev"}` starts it for a person with a role on the object; it runs like a conversation turn without a conversation, and its `run` events name the scenario. The snapshot lists these scenarios under `actions` with the revision their last successful run left (`ran`), whether one is `running`, and whether a person or a conversation changed a field it reads since (`stale`). A transition with `checks` shows what keeps it from starting under `problems` and refuses to start with 409 `not_ready`; `.ran.<scenario>` in the template is that revision, missing when the scenario never ran.

The core and its web UI carry no words of one agent: stage and artifact titles, the button and hint of a transition, what a frozen state says and read-only views of the object all come from the package. A view is a Go template over `.id`, `.key`, `.title`, `.rev`, `.attrs`, `.state` with `json`, `lower`, `lines` and `sentences`; a missing key renders as nothing. The snapshot carries each view rendered over the state as it is now, with `error` if it did not render. The web UI shows the view of the artifact whose `kind` matches the view `id`, before its stage too, as a draft; a line ending in ` #@<field>` leads to that field.

`x-charter-readonly: model` keeps a field away from the model, `x-charter-collection: true` makes an array of objects with an `id` change one item at a time. `x-charter-check: package` on a collection of `{path, content}` makes every write of it – by people or by the model – load as an agent package, as `agentctl validate` loads it; a broken package is refused (422 `invalid` for people, one more try for the model), and `agentctl eval` applies the `state_ops` of a case the same way. `x-charter-node` tells a window where the field sits when it draws the state as a flow: `input`, `subject` (one field), `limits` (one field), `output`, `check`, `note` or `none` – not drawn in the flow, a view leads to it; `x-charter-short` is the label where the title does not fit, a node of a flow say; the core only passes both on. Every change is checked against the form of the schema (types, no `required` or `minItems`), so a partial state is fine; `required` and `minItems` say what is missing. A new version may add fields to the schema, not remove or retype them: objects outlive versions. `POST /v1/agents/{agent}/objects` with `from: <id>` starts a new object as a copy of the state of another one the caller is a member of: `x-charter-clone: skip` leaves a field out, `x-charter-clone: {set: <value>}` starts it with a value – a draft that changes a published agent, say.

Conversations about an object see the whole state and what it lacks, and only their own history:

```json
{"conversation": "...", "message": {...}, "history": [...], "object": {"id": "...", "title": "...", "stage": "...", "rev": 3, "state": {...}, "missing": ["cases"]}}
```

The model changes the state with `state_ops` in its output: `{"op": "set", "field": "trigger", "value": "..."}`, `{"op": "clear", "field": ...}`, `{"op": "put", "field": "cases", "id": "c3", "value": {...}}`, `{"op": "remove", "field": "cases", "id": "c3"}`. Operations the schema does not allow make the output invalid. They are saved when the output is checked, with the conversation and the run as their source; a field a person changed after the model read the state is left as the person set it.

A message source with `receiver: web` in the connection takes messages through the API below instead of a channel driver. The endpoints are experimental until a second agent uses them:

| Method | Path | |
|---|---|---|
| `GET` | `/v1/me` | `{person, platform}`: who the caller is |
| `POST` | `/v1/agents/{agent}/objects` | `{connection, title, attrs}`; the caller becomes the owner |
| `GET` | `/v1/agents/{agent}/objects?connection=&archived=&cursor=&limit=` | objects where the caller has a role |
| `GET` | `/v1/objects/{id}` | the snapshot: state, fields, missing, sources, stages, transitions, artifacts, open waits, members, conversations, `last_seq` |
| `PATCH` | `/v1/objects/{id}` | `{title, attrs}` |
| `DELETE` | `/v1/objects/{id}` | archive |
| `PATCH` | `/v1/objects/{id}/state` | `{fields: {name: {value, rev}}}`; `value: null` clears, 409 `field_conflict` when the same field changed after `rev` |
| `PUT` | `/v1/objects/{id}/members` | `[{person, role}]`, owners only |
| `POST` | `/v1/objects/{id}/transitions` | `{to, rev}` → 202 `{run_id}`; 409 `rev_conflict`, `busy`, `no_transition`; 422 `incomplete` with `missing` |
| `GET` | `/v1/objects/{id}/events?after=` | server-sent events from `after` or `Last-Event-ID` |
| `POST` | `/v1/objects/{id}/conversations` | `{title}` → the conversation and its first message |
| `PATCH` | `/v1/objects/{id}/conversations/{cid}` | `{title, archived}` |
| `GET` | `/v1/objects/{id}/conversations/{cid}/messages?before=&after=&limit=` | |
| `POST` | `/v1/objects/{id}/conversations/{cid}/messages` | `{message_id, text, parts}` → 202 `{run_id, seq, duplicate}`; with `parts` the text may be empty |
| `POST` | `/v1/objects/{id}/conversations/{cid}/files?name=` | the file as the body → 201 `{id, name, kind, media_type, size}`, a draft of the caller |
| `GET` | `/v1/objects/{id}/files/{fid}` | the file; a draft only to its uploader |
| `DELETE` | `/v1/objects/{id}/files/{fid}` | a draft, by its uploader; 409 `sent` after the message went |

Every change of an object is an event numbered in the transaction of the change: `object`, `members`, `conversation`, `message`, `state`, `run` (`accepted`, `running`, `waiting`, `done` with the status), `wait.opened` and `wait.closed` (`approved`, `rejected`, `expired`, `superseded`), `artifact`, `stage`. An agent's answer in a conversation about an object is written as it goes: the message appears with the run (`status: running`), `message.part` adds a part while the model works (a tool call with its input, then its output or error in place of the call; reasoning the model shares), and the final text closes it (`done`) or the end of the run does (`failed`). Parts use the names of the AI SDK UI message parts (`text`, `reasoning`, `tool-call` with `state`); the fields a run wrote are `tool-call` parts of `brief.write`. Inputs and outputs of tools longer than 64 KB are cut (`truncated`); the trace keeps them whole. A person moves the object to the next stage with a transition of `spec.object.transitions` (`from`, `to`, `requires: complete`, `approvers` – roles on the object, `timeout`, `action` – a tool function of `spec.tools`, `params` – a Go template of the action's JSON parameters over `.id`, `.key`, `.title`, `.rev`, `.attrs`, `.state`, `.initiator`, with `json`; `result_artifacts` – the path to the array of `{kind, title, system, ref, url}` in the tool's answer; `label` – the button that starts it, `hint` – what happens once it is confirmed; `checks` – a template over the object, with `.ran`, that writes what keeps it from starting, one line each). Its run has no model step: the parameters come from the object on the revision of the command, the wait shows them with their fingerprint and is answered with `POST /v1/waits/{id}/resolve` by a person in `approvers`; any change of the state closes it as `superseded`. The action runs once; with its result the core writes the artifacts and moves the stage. After the first stage the state is frozen: it went out with the transition, edits get 409 `frozen`, the model sees `object.frozen` and its `state_ops` are not applied. A stream that needs events no longer kept gets `reset` and reads the snapshot again. The platform (its tokens, people with the platform role) sees every object; others get 404 for objects where they have no role. Errors carry a `code` next to the text.

A scenario over the object may have checks too (`spec.object.checks`, a template file in the scenario directory): the snapshot lists what keeps it from starting under `problems` of its action, and starting it then gets 409 `not_ready`. Templates of checks and views see, besides the object, `.ran` (the revision each scenario over the object left), `.stale` (the scenarios that ran before a person or a conversation changed a field they read) and `.catalog` – what this installation can run: launch types and receivers, model and data classes, chat systems and the agents published here, with `has` to look a value up (`has .catalog.models.classes "fast"`). The catalog names kinds and agents, never addresses, settings, models or accounts; an agent reads it as knowledge with `knowledge: [{builtin: catalog}]`, and an evaluation case may bring its own with `catalog_file`.

A transition may publish a package instead of calling a tool: `action: "@publish"` with `params` rendering `{"files": [{"path", "content"}]}` from the object (up to 200 files and 256 KiB) – an agent that writes packages, the reference builder say, keeps them in its state. The core checks the files as `agentctl validate` does when the transition is asked for and before the wait opens, and the wait carries a `summary`: the agent, the version, whether it is new, its launches, the tools and functions it may call, its accounts, its connections and the model class. The creator of the object or the platform confirms it; a draft whose creator has no account (one from before accounts) is confirmed by the platform only (403 `not_publisher`). Agent names are global: a name that belongs to another agent's owner is refused when the transition is asked for (409 `name_taken`, the owner is not named), and only the owner of an agent or the platform publishes its next version. A connection in the package may not be `active` unless it already is; a package named as the agent of the object, an account another agent uses or a name the integrations registry already gives access or a key to are refused (422 `self_target`, `identity_taken`, `tool_key`, `invalid`, `too_large`, `schema_changed`; 409 `version_changed`). The version, its `package` artifact and the new stage are written in one transaction; the version remembers the object and who published it, a new agent is owned by the creator of the object, or by who confirmed it when the object has no creator. The version's `git_sha` is `object:<id>@<rev>`. A chat cannot confirm a publication. A connection runs live, or in shadow with its shadow channel, only by a grant of the platform: a version and its surface – the actions and how they are confirmed, where it answers, its chat accounts, its sources with places and who may talk, its schedules. A publication of the platform (`agentd apply`, `agentctl publish` with a platform token) grants each connection as it declares; `@publish` grants nothing. A connection without a grant runs in shadow on the journal only, no chat listens to it and only its owner talks to it in the UI. A later version within the surface runs at once; one past it waits (`pending` in `GET /v1/agents`) while the granted one keeps running, until the platform grants it: `agentctl agents live <agent> <connection> --version <v> [--mode live|shadow] [--reply-redirect]`, `--revoke` takes the grant away and closes the open waits of the connection. A launch names another place to answer (`X-Charter-Reply-Channel`) only under a grant with `reply_redirect`. A server or a skill source with `agents: "*"` (or without `agents`) serves the agents of the service account only; an agent of an owner is named.

People attach files and links to a message. A file is uploaded as soon as it is attached and is a draft until a message carries it: `parts` of the message name it as `{"type": "file", "id"}`, a link as `{"type": "link", "url"}` (http or https only). The core takes PNG, JPEG, GIF and WebP up to 5 MB, UTF-8 text and PDF up to 10 MB, 10 files a message; it tells the type by the content, keeps the text layer of a PDF and refuses the rest with 413 `too_large` (`limit`), 415 `unsupported_type` (`allowed`; HEIC photos too), 422 `unreadable` (a broken or encrypted PDF) or 429 `quota` (20 drafts a person, 500 MB an object). Files are kept in Postgres. A file goes out as plain text or an image with `nosniff` and a sandbox CSP, anything but an image as a download. The input of the scenario lists the files of the message and of its history with `attached` and, for a long text, `truncated`; the model step carries them through `StepRequest.Attachments`, never through the input, so the journal keeps no file content: images as images, texts and PDF text clipped to 100,000 characters a file and 200,000 a step, up to 10 images and 15 MB, files of the current message first. The Bifrost driver sends images as `image_url` data URLs. A model that refuses the request (HTTP 400, 413, 415, 422) fails the run at once instead of being asked again. A proxy in front of the core has to pass request bodies of 10 MB. Drafts are deleted after a day, sent files with their messages.

Events are kept 30 days, an object without activity for 30 days goes to the archive, the conversations of an object archived 180 days ago are deleted.

The Mattermost driver serves the logical system `chat` (`CHARTER_MM_SYSTEM`) and listens as each agent bot named in `spec.identities` with that system and a token in `CHARTER_MM_BOTS`, over a websocket pinged every 30 seconds and reconnected when a pong is late. A post reaches the agent when it names the bot as `@name` (not `@channel` or `@here`) or comes in a direct message; a thread is a conversation, in direct messages the channel is. `channels` on the message source binds a connection to channel IDs. The agent answers as its own bot.

## People and rights

Drivers, CI and `agentctl` call the API with bearer tokens from `CHARTER_API_TOKENS`. People log in through OpenID Connect (Keycloak or another provider): the code flow with PKCE, the core is a confidential client.

| Variable | Meaning |
|---|---|
| `CHARTER_PUBLIC_URL` | where the browser reaches the core, e.g. `https://host/charter/`; empty turns the UI login off. The callback is `<CHARTER_PUBLIC_URL>v1/auth/callback` |
| `CHARTER_OIDC_ISSUER` | issuer URL, e.g. `https://sso.example.com/realms/main`; empty leaves only the platform token login |
| `CHARTER_OIDC_CLIENT_ID`, `CHARTER_OIDC_CLIENT_SECRET` | the client of the core |
| `CHARTER_COOKIE_PATH` | path of the session cookie; by default the path of `CHARTER_PUBLIC_URL` |
| `CHARTER_PLATFORM` | names of API tokens of the platform: they see and change everything; names of people here give nothing |
| `CHARTER_PLATFORM_GROUP` | an OIDC group whose members have the platform role too, besides the role given in the core |

A person is `preferred_username`; groups come from the `groups` claim (Keycloak's group membership mapper, a leading `/` is dropped). A session lives in the database, the browser holds its id in an HttpOnly cookie; it ends after 8 hours without use, and every 15 minutes the core takes the groups again with the refresh token, so a person removed or blocked at the provider loses access; while the provider is down sessions keep their last groups. An open event stream checks the session and the role again every 15 seconds. A login is bound to the browser that started it, and a person named like an API token cannot log in. A request with the cookie that changes something must come from the origin of `CHARTER_PUBLIC_URL` with `X-Charter-Request: 1`. Endpoints of drivers and pipelines (launches, hooks, chat conversations, calls, packages, eval) take bearer tokens only. Waits of chat conversations are answered with the chat buttons.

A platform token may also trade its bearer token for the same browser session (`POST /v1/auth/token`, from the UI only): a way into the UI before the provider client exists or while the provider is down. `GET /v1/auth/config` says which logins the UI offers (without `CHARTER_PUBLIC_URL` none, and `missing` names the variable), `GET /v1/auth/login?return_to=/path` starts a login, `POST /v1/auth/logout` ends it and returns the provider's `logout_url`, `GET /v1/me` says who the caller is.

### Accounts and owners

A person has an account from the first login, keyed by the issuer and `sub` of the provider; the name and the email follow the provider at every login. Every agent has one owner, an account: a new agent belongs to whoever created the draft it was published from, or to the owner a platform token names (`agentctl publish --owner <account-id>`); agents from before accounts and those `agentd apply` installs belong to the service account of the platform. Agent names are global: the first takes a name.

What a caller sees is one scope. An owner sees their agents and everything of them: runs, the journal, objects, their access in the registry of integrations; pauses, stops and starts them (not past a switch of the platform) and answers every wait of them. A person with a role on an object sees that object and nothing else of its agent. The platform sees and changes everything: it hands an agent to another account (`agentctl agents transfer <agent> <account-id>`, the former owner keeps no role on its objects), grants connections, and gives the platform role to people (`agentctl accounts platform <account-id> [--revoke]`; nobody gives it to themselves or takes it from themselves, a role from `CHARTER_PLATFORM_GROUP` is taken away at the provider). Someone else's agent, run, object or wait answers `404 not_found`, the same body as one that does not exist, checked before its state; a filter by someone else's agent answers empty. `agentctl accounts list` shows the accounts with their role and the days since the last login. Roles on objects belong to accounts: a person is added by account id or by a name only one account has (`422 unknown_person`, `ambiguous_person`).

| Bearer token | Acts as | May |
|---|---|---|
| platform (`CHARTER_PLATFORM`) | the service account | everything; gives the first platform role to a person |
| with an owner (`agentctl tokens owner <name> <account-id>`, `--clear`) | the account of its owner, from the next request | see, publish and evaluate the owner's agents and hand runs to them; not confirm a publication from a draft |
| service (any other) | nobody | hand runs to agents of the service account and to agents listed for it (`agentctl tokens agents <name> --add <agent>`), read back the runs it handed in; nothing else (`403`) |

A delivery id is kept per agent; a repeated delivery tells its run only to whom it is visible.

## Agents

The "Agents" tab is the console of the agents a person sees: an owner their own agents, the platform every agent.

- `GET /v1/agents` gives each agent with its description, `digest`, alias and colour, its `state` (`stopped`, `paused`, `broken`, `waiting`, `working`, `idle`, by that priority; `unknown` while the journal does not answer), its `mode` (`awaiting_grant`, `live`, `shadow` or `mixed`, from the grants of its connections), what it does now, its runs and failures of 24 hours, the runs going on, stuck and waiting for a person, and its last finished run. The number of queries does not grow with the number of agents; the UI asks again every 3 seconds while the tab is shown.
- `GET /v1/agents/{name}` adds `nodes`: the objects on each stage and, by scenario, what goes on, the day and the run going on now in words of the journal – its last call of a function or its step, the number of model calls, how long it runs and what it spent so far.
- `GET /v1/agents/{name}/topology` is the scheme of the latest version: the stages and transitions of its object, and for each scenario how it starts and the steps of its run – input, the model with its tools, the check of the answer, the checks of the result, a person's approval, the action, the answer. Instructions, persona, templates, knowledge, parameter values, channels and people are not in it.
- `GET /v1/agents/{name}/flow?period=24h|7d|30d` counts how far objects get by the moves of their stages: how many reached each stage, stand on it, were sent back, and how often each transition moved them (`409 not_enabled` for an agent without an object).
- `GET /v1/waits[?agent=&after=]` lists the open approvals the caller may answer, by the same rule an answer is checked with, the oldest first, 200 a page; `next`, when there are more, is the `after` of the next page, and `total` counts them from `after` on. A member of an object of someone else's agent sees the agent's name only. An approval is answered on its object, as before.
- `GET /v1/agents/{name}/versions` lists the versions, newest first, with what each changed against the previous one with files; `GET /v1/agents/{name}/versions/{version}/files` lists the files of a version and `?path=` gives one with its content (text up to 256 KiB, a longer file is cut and says so, a binary file has no content). A version keeps the files of its package as its publisher sent them – through `agentctl publish`, `agentd apply` and `@publish` alike, at most 2000 files and 32 MiB, without files and folders starting with a dot and without the brief. Versions published before keep none.
- `PATCH /v1/agents/{name}` `{"alias", "color"}` sets the alias and the colour of the agent in this installation (the owner or the platform; a field left out stays, `null` or `""` clears it). An alias is unique in any case (`409 alias_taken`); a new version and a transfer keep both.
- `POST /v1/agents/{name}/pause|stop|resume` `{"reason", "connection"}` switches the agent or one connection, with a reason up to 500 characters. A pause lets what began finish: new events end as `suspended` at the filter, running runs go on and open approvals are still answered. A stop also closes the open approvals and cuts the runs asking the model (`cancelled`, with the reason); a run already acting finishes, a queued one ends at the model with no call; the answer counts `cancelled_waits` and `cancelled_runs`. A pause over a stop is `409 stopped`; what the platform paused or stopped only the platform changes (`409 off_platform`). `agentctl pause|stop|resume <agent> <reason> [connection]` does the same.
- The page of an agent and the menu of its card (a right click) pause, stop and start it with a reason, stop one run, and for the platform transfers the agent and grants or revokes the live mode of a connection, through the routes above in [Accounts and owners](#accounts-and-owners).

## Tools and secrets

Agents call MCP servers the installation lists in an integrations file ([`examples/integrations.yaml`](examples/integrations.yaml)), kept in git of the installation. The core checks every call itself, in one place, for the model loop and for actions alike.

- **Servers.** A server serves the refs it names (`refs: [jira]`) or every other ref (`refs: "*"`, a gateway; one per installation). `read` lists the functions to read by ref: an agent that declares the ref sees them. `agents` limits who uses the server at all (`"*"` by default, `[]` nobody).
- **Access.** A function with side effects needs access: `{agent, server, ref, functions, via, approval}`. `via: loop` lets the model call it inside its step; `via: action` (default) lets the action of a scenario or a transition call it. `approval: required` (default) runs an action only from a draft a person approved, not a token of the core; `approval: any` runs it without one. An evaluation sees the functions to read only.
- **Secrets.** The file names secrets by reference and binds each to the origin its value may go to: `env:CHARTER_SECRET_<NAME>` (or its `_FILE`), `file:<path>` inside `CHARTER_SECRETS_DIR`, `vault:<path>#<key>` in Vault KV v2, `db:<name>` in the database of the core. `{agent}` in a reference reads one key per agent (`env:CHARTER_SECRET_MCP_AGENT_{agent}`), with a `fallback` for agents without their own. Values never reach the journal, events, statuses or the model: the core masks them from the start.
- **Secrets in the core.** `CHARTER_SECRETS_KEY` (base64 of 32 bytes) turns the `db` backend on: values live in the database of the core under AES-256-GCM. `agentctl secrets set <name>` stores a value read from stdin, `agentctl secrets delete <name>` removes it, `agentctl secrets rekey` re-encrypts values under `CHARTER_SECRETS_KEY_OLD` with the current key; every replica uses a new value within 2 seconds. `GET /v1/secrets` shows the secrets with their status and who set a value, never the value. A lost key means setting the `db` secrets again.
- **Vault.** `CHARTER_VAULT_ADDR` turns it on (the active node or a balancer: redirects are refused), `CHARTER_VAULT_MOUNT` (`secret`) and `CHARTER_VAULT_PREFIX` (`charter`) place `vault:` references. A token by value (`CHARTER_VAULT_TOKEN`) is renewed by the core at half of its time to live; a token of Vault Agent (`CHARTER_VAULT_TOKEN_FILE`) is read again every minute and after 403. Give the core a periodic token or Vault Agent: a token that is not renewable fails the secrets once it expires. A prefix the token cannot read makes every secret an error, so agents never go on the fallback key by mistake. Values are read again every 5 minutes; Vault failing keeps the last value. A server that refuses a key (401, 403) makes the core read it again at once, at most once in 10 seconds per reference.
- **Apply.** `agentctl integrations apply <file> [--dry-run] [--revision r] [--expect r] [--prune]` sends the file to `POST /v1/integrations/apply`, for the platform team and the tokens of `CHARTER_REGISTRY_APPLIERS`. A file applies all or nothing; a dry run shows the diff, the status of every reference, the functions with side effects and, per agent, what it declares, sees and misses. A new binding of a secret to an origin, `--takeover` and `--unbind` are for the platform team: a token of CI applies only references already bound. `agentd integrations apply <file> --only-if-empty` applies the file straight into the database from the job of a rollout, before the replicas start.
- **Calls.** A call with side effects in the model loop is recorded before it goes: a later attempt of the step gets the saved result instead of a second call, and a call whose answer was lost fails the run for people to check. A ref no server serves fails the step at once; a server that is down leaves the step its other tools. Refusals and failures are journal events `tool.*`.
- **Reading.** For the platform team: `GET /v1/integrations/servers` lists the servers with the worst fresh status of the replicas (a check older than 10 minutes does not count), every replica, the functions the server listed and the statuses of its secrets. `GET /v1/integrations/access?agent=` says per scenario what the agent declares, sees in the loop and in the action and misses, with the line of the file that gives it, plus its accesses, the servers where it runs on the fallback key and the calls refused in the last 7 days. `GET /v1/integrations/events?agent=&kind=&since=&cursor=&limit=` pages the `tool.*` events, the newest first; they go with the journal after `CHARTER_JOURNAL_RETENTION_DAYS`.

## Package scripts

A package may carry scripts the model calls as functions: code that counts, parses or reads a system where a model would guess. A script runs on a runner of the installation, in a sandbox, never in the core ([`examples/scripts-demo`](examples/scripts-demo)).

- **Declaring.** `spec.functions` of the agent names each function: `name`, `description`, `input_schema` (JSON Schema of the arguments), `script: {path}` in the package or `script: {skill, path}` in a skill of a skill source, `runtime` (`python3` in the image of the runner), constant `argv` and `env` (no `CHARTER_*`), `endpoints` and `limits: {timeout, cpu, memory, output}`. A scenario lists `script.<name>` or `script.*` in its `tools`; a script reads only, so it is never the action of a scenario. The folder of the script file, with everything under it, is copied into the version with its digest: UTF-8 text files only, up to `CHARTER_SCRIPTS_MAX_FILES`.
- **Runners.** `deploy/runner/Dockerfile` builds a runner: the runtime and `charter-runner`, which connects to the listener of the core (`CHARTER_RUNNER_LISTEN`) with the token of its pool and runs one call at a time. `scripts.pools` of the integrations file says whose calls a pool takes; an agent may be in several pools. The compose profile `scripts` runs a runner on an internal network where it reaches agentd and nothing else. Calls queue in Postgres, so any replica of the core may take a call another one queued; the agent served longest ago goes first.
- **Sandbox.** A call runs as one unprivileged user with no capabilities on a read-only root; a seccomp filter leaves only unix sockets, so a script opens no network connection of its own; time, CPU, memory and output are limited; the processes and files of a call are gone before the next one. The script gets its arguments as JSON on stdin and answers with stdout.
- **Publication.** A package with scripts is refused without a runner listener, with a limit above a ceiling, or when the timeout of a script and the wait for a runner do not fit in a step (`CHARTER_STEP_TIMEOUT`). A package written in a conversation and published with `@publish` runs scripts of skill sources only, never files of its own. An agent in no pool, or a function reading an endpoint that does not let the agent in, publishes with a warning and the model is not offered the function; pools without a connected runner of the runtime publish with the warning `runner_missing`. `dry_run` lists each script with its pools and whether a runner is there. A new agent may not take a name a pool or an endpoint already names.
- **Calls.** The journal of a run has `tool.script_call` with the digest, the runner, the time and the memory of every call, and `tool.script_limit`, `tool.script_busy` (no free runner within `CHARTER_SCRIPTS_QUEUE_WAIT`), `tool.script_runner_missing`, `tool.script_aborted` when a call ends without a result. A script that exits with an error gives the model its code and the tail of stderr, masked. An evaluation runs scripts for the platform and the owner of the agent only and writes each call to the audit as `scripts.eval`.
- **Endpoints.** A script reads a system through the core: `http_endpoints` of the integrations file names an origin, a header key of the installation and path prefixes, and the agents that may read them. The runner gives a call whose function declares `endpoints` a socket (`CHARTER_HTTP_SOCK`); the Python module `charter_http` of the image reads it (`charter_http.get("wiki", "/rest/api/content/123")`). The core sends only GET and HEAD without a body, under the prefixes at a segment boundary, with dot segments, encoded slashes and secrets in the URL refused; it drops all headers but a short list, puts the key, passes a redirect only within the endpoint and bounds the requests, the size and the time of a call. A refusal comes to the script as 403 (502, 504) with `X-Charter-Denied: <reason>` and to the journal as `tool.script_denied`; the traffic of a call is `tool.script_net`. A script reads everything the key reads under the prefixes, whoever starts the run: give endpoints keys that read only what the agents need.

| Variable | Default | What |
|---|---|---|
| `CHARTER_RUNNER_LISTEN` | – | address of the runner listener (`:8090`); without it there are no scripts; keep it off the outside network |
| `CHARTER_RUNNER_TOKENS[_FILE]` | – | `pool:token` pairs, a token of 16+ characters and none equal to an API token |
| `CHARTER_SCRIPTS_QUEUE_WAIT` | `30s` | how long a call waits for a runner |
| `CHARTER_SCRIPTS_AGENT_CALLS` | `2` | calls of one agent at once |
| `CHARTER_SCRIPTS_MAX_ARGS`, `CHARTER_SCRIPTS_MAX_FILES` | `256Ki`, `1Mi` | arguments of a call, the folder of a script |
| `CHARTER_SCRIPTS_DEFAULT_TIMEOUT`, `_MAX_TIMEOUT` | `60s`, `10m` | time of a call: the default and the ceiling of a package |
| `CHARTER_SCRIPTS_DEFAULT_CPU`, `_MAX_CPU` | `30s`, `10m` | CPU time of all processes of a call |
| `CHARTER_SCRIPTS_DEFAULT_MEMORY`, `_MAX_MEMORY` | `256Mi`, `1Gi` | memory of all processes of a call; keep the ceiling 192Mi under the memory of the runner |
| `CHARTER_SCRIPTS_DEFAULT_OUTPUT`, `_MAX_OUTPUT` | `1Mi`, `4Mi` | stdout of a call |
| `CHARTER_SCRIPTS_PROXY_REQUESTS` | `50` | requests to endpoints per call |
| `CHARTER_SCRIPTS_PROXY_RESPONSE`, `_PROXY_TOTAL` | `8Mi`, `32Mi` | body of one answer, bodies of all answers of a call |
| `CHARTER_SCRIPTS_PROXY_TIMEOUT` | `30s` | one request to an endpoint |

The runner takes `CHARTER_RUNNER_URL` (`wss://…`, or `ws://…` with `CHARTER_RUNNER_INSECURE=1` on the host of the core), `CHARTER_RUNNER_TOKEN` (removed from its environment at start), `CHARTER_RUNNER_CA`, `CHARTER_RUNNER_RUNTIMES` (`python3=/usr/local/bin/python3`) and `CHARTER_RUNNER_EGRESS_PROBE` (an address it tries at start to tell the core whether its network is closed; empty skips the try). `GET /v1/status` shows the runners, their state and the queue.

What the design assumes: a package is code its authors review like any other; the sandbox keeps a script from the runner, the core and the network, not from the data the endpoints give it; the runner host and its docker are the trust boundary, so a pool for untrusted code needs a host of its own.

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

A source that presses the same button twice tells the core which is which by the body: with `X-Charter-Object-Key` a second delivery of the same body ends `skipped`, a body with a new press id (any field that changes per press) is a new run, whatever became of the last one.

The core never names a tool. Packages name logical systems (`chat` in `spec.identities`), the installation maps them to channel drivers, and tool formats stay in drivers: a webhook format of an event source is a format driver (`alertmanager`; `raw` is built in), chat button presses come to the channel driver under `/v1/drivers/<name>/` and reach the core as a neutral decision. The Mattermost texts for a pressed button are `CHARTER_MM_APPROVED_TEXT`, `CHARTER_MM_REJECTED_TEXT`, `CHARTER_MM_CLOSED_TEXT`, `CHARTER_MM_CHANGED_TEXT`, `CHARTER_MM_SAME_APPROVER_TEXT`, `CHARTER_MM_SUSPENDED_TEXT`.

## Development

Requires Go and Docker.

```sh
docker compose -f deploy/compose/dev.yml up -d --wait
export CHARTER_TEST_DATABASE_URL='postgres://charter:charter@localhost:55432/charter?sslmode=disable'
make test
```

The web UI needs Node 22. `make web` builds it into `internal/webui/dist`, the next `go build` embeds it, agentd serves it at `/ui/`. `make web-dev` runs it with hot reload against agentd on `CHARTER_DEV_API` (default `http://localhost:8080`). To log in locally, start Keycloak with `docker compose -f deploy/compose/dev.yml --profile oidc up -d --wait` (realm `charter`, users `jane.doe`, `john.roe`, `pat.lee`, the password is the name) and run agentd with the variables in the header of `deploy/compose/dev.yml`; behind the dev server `CHARTER_PUBLIC_URL` is the dev server's, e.g. `http://localhost:5173/`.

## License

Apache-2.0, see [LICENSE](LICENSE).
