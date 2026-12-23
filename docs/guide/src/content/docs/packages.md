---
title: Agent packages
description: Validation, parameters, knowledge, skills, tests, triggers and conversations.
---

## Validate a package

```sh
go run ./cmd/agentctl validate examples/ticket-triage
```

The format is ahead of the core. `agentctl fields` prints what this core does with each field: `executed`, `described` (kept for people and review), `unenforced` (required by the format, not enforced yet: validation warns) or `unsupported` (validation fails when the field is set). A package never passes with a field the core would silently ignore.

A `brief.md` at the package root – the request in plain words, why the agent exists – is not part of a version: it is neither published nor counted in the source digest, so editing it needs no new version.

## Parameters and knowledge

A scenario declares parameters as JSON Schemas with defaults (`spec.params`); a connection sets the team's values (`spec.params`), checked against those schemas, and a parameter without a default must be set by every connection that enables the scenario. Knowledge files live in the package under `knowledge/` and are named in `agent.yml` and in connections (`knowledge: [{path: knowledge/people.yml}]`), up to 256 KiB per agent; the core does not read other repositories. Skills are instructions the model follows, unlike knowledge, which is data: a skill is a folder of the package named in `agent.yml` (`skills: [{path: skills/review, files: [SKILL.md, reference.md]}]`, `SKILL.md` by default), its files count into the same 256 KiB, and the journal shows which skills of which version a run had. Scripts in a skill folder do not run; `validate` says so. `metadata.version` in the front matter of `SKILL.md` is the version its owner gives; the journal and the publish summary show it apart from the version of the package or the tag. A skill may also live in a git repository of its owner: the integrations file names the repository (`skill_sources: [{name: team-skills, url: https://git.example.com/qa/skills.git, auth: {type: basic, username: reader, secret: skills-read}, agents: [req-review]}]`, the secret bound to the origin of the repository like the keys of servers), and the package names the folder and the tag (`skills: [{source: team-skills, path: skills/req-review, version: v0.4.0}]`). The core fetches the folder when a new version of the package is published and keeps a snapshot with the commit; publishing the same version again, replicas and runs never read git. A tag moved to another commit refuses the publication (`409 skill_moved` with both commits) until a new tag or until the platform team forgets the snapshot (`agentctl skills forget <source> <path> <tag>`); git that does not answer is a warning when the snapshot exists. `agentctl publish <dir> --dry-run` checks the package and fetches its skills without storing anything. A new agent belongs to an owner: a platform token names it (`agentctl publish <dir> --owner <account-id>`, `422 owner_required` without it), the agent keeps its owner on every next version, and a name of another owner's agent is refused before skills are fetched (`409 name_taken`). A run gets, after the persona and the instructions, the skills, the agent's knowledge, then its connection's, then the parameters; the response template sees them as `.params`.

The model of an agent is one (`spec.model` of `agent.yml`), its parameters may differ by scenario: `model_params` of a scenario goes over `spec.model.params` key by key, for example `model_params: {reasoning: low}` where speed matters more than depth.

A scenario may check its result after the schema (`checks: {template: checks.tmpl, count: {items: findings, by: severity}}`): the template, in the dialect of the response template with `where field value list`, prints one problem per line, and a problem sends the answer back to the model with the rejected answer, up to two times; a third failure makes the run invalid. A line that starts with `warning: ` is only written to the journal. `count` counts the items of an array of the result by a field in the event of each check. `quote text "tracker.get_issue" (source "wiki.get_page" "id" .output.pages)` in the checks searches a quote of the result in what the model got in the run – the input (`"input"`), the knowledge and skills (`"knowledge"`), the answers of a function, or of the calls whose argument is one of the values – and gives `""` when it is there, `other_source`, `not_found`, or `unverifiable` when the answer it should be in was cut. Texts are compared by letters and digits, without case, diacritics, JSON escapes, HTML entities and tags. What the model read is kept until the run is recorded, up to `CHARTER_RUN_SOURCES_MAX_BYTES` (4 MiB by default), and a new attempt of the model gets it as already read. `action_render: [{field: body, template: comment.tmpl}]` draws a field of the action arguments from the result, so the model gives data and the template the text people read. `agentctl eval --connection <name>` runs cases with a team's parameters and knowledge, a case may set its own `params`.

## Evaluate a package

```sh
CHARTER_URL=... CHARTER_TOKEN=... go run ./cmd/agentctl eval examples/ticket-triage
```

Every case of `eval/cases/*.yml` goes through the core the way a live run goes: input schema, the model step with the scenario tools, output schema and checks with up to two corrections. Nothing is published or recorded, no action runs, nobody gets an answer, and the action function is not offered to the model. `expected` fields and typed checks (`path` with `equals`, `matches`, `contains`, `exists`; `action`; `outcome` – the result the model named, `null` for none; `called` – a tool the model called) are checked by code; a check written as plain text is a criterion for the judge model (`CHARTER_EVAL_JUDGE_CLASS`, the scenario model class by default). Evaluation calls the model and costs money, so it takes a platform token, runs only an agent of the caller or a new name, and goes to the audit (`eval.run`).

## Launches

A scenario names logical sources in `spec.triggers`; a team's connection (`connections/<team>.yml`) binds them to its events. A source the connection does not list does not launch the agent for that team. A trigger of type `run` is not bound: `{type: run, source: review}` starts the scenario when a run of `review` in the same connection ends with the status `ok`, with the same event and the same object, so one button may start a chain. The connection enables both scenarios; a run that failed starts nothing.

`spec.starts` lists scenarios with a trigger of type `object` that a conversation about the object may start: `starts: [critique]` in the scenario a message starts. The model sees them in `object.actions` with their state and names what to start in a field the core adds to its output; it does so when the person asks or agrees. They start in the transaction that saves the `state_ops` of the answer, on behalf of the person, by the same rules as the button, and a card in the answer tells how each one ended. A scenario with an `action` cannot be there. In an evaluation nothing starts: the check `{starts: [critique]}` compares what would, `{starts: []}` – that nothing would; `input.object.actions` of the case stands in for the state.

Fields of the output whose names begin with `_charter_` belong to the core. By them the model also names a conversation, and an object created without a title, when it is clear what they are about; a name people gave stays.

```yaml
spec:
  scenarios: [triage]
  triggers:
    alerts: {receiver: alertmanager}            # event source: webhook format, alertmanager or raw
    smoke: {schedule: "CRON_TZ=Europe/Moscow 0 9 * * *", input: {probe: true}}  # schedule source
  channels: {reply: <channel-id>, shadow: <channel-id>}
  status: active                                # shadow: answers go to the shadow channel only, nothing is executed unless its access says in_shadow; paused: no launches
```

| Trigger type | How it reaches the core |
|---|---|
| `event` | `POST /v1/hooks/{agent}/{connection}/{source}` with a bearer token, body in the receiver format; or a [webhook](#webhooks) of the agent with a key of its own |
| `schedule` | the core: every minute the River leader launches occurrences due in the last 10 minutes, each once (`CHARTER_SCHEDULE_TZ` for crons without `CRON_TZ`, UTC by default) |
| `call` | `POST /v1/agents/{agent}/scenarios/{scenario}/call?connection=&wait=` or `agentctl call` |
| `message` | a channel driver: `POST /v1/conversations/{agent}/{connection}/{source}` with `conversation`, `message_id`, `author`, `text`, `reply`; or `agentctl say` |

The answer goes to the thread the launch came from, else to `channels.reply`.

## Webhooks

A source with `receiver: raw` (or none) also takes events at an address of its own, `POST /v1/webhooks/{id}`, so a system can call it without a token of the installation. The owner of the agent or an administrator issues the key; it opens this webhook and nothing else. The address stays when the agent gets a new version or a new owner.

| Mode | How the sender proves itself |
|---|---|
| `header` | the key in any header: as it is, as `Bearer <key>` or as the password of basic auth |
| `signature` | HMAC-SHA256 of the body: `X-Hub-Signature` (or `-256`) with `sha256=<hex>`, or the headers of Standard Webhooks. Needs `CHARTER_SECRETS_KEY` |
| `url` | the key in the address, `POST /v1/webhooks/{id}/{key}`, for a system that can do neither. A proxy in front of the core writes such an address to its log |

Systems send bodies of their own shape. `event` says what the agent takes from one:

```yaml
triggers:
  tickets:
    receiver: raw
    event:
      when:                                     # any group, every condition of it; without when every event is taken
        - all: [{path: $.kind, in: [ticket_created]}]
        - all:
            - {path: $.kind, in: [ticket_updated]}
            - {path: "$.changes[?@.field == 'status']", exists: true}
      input:                                    # the input of the run
        key: {path: $.ticket.key}
        status: {path: $.ticket.status.name}
        assignee: {path: $.ticket.assignee.name, optional: true}
        labels: {path: "$.ticket.labels[*].title", list: true, optional: true}
      object_key: [{path: $.ticket.key}]        # what the event is about
      delivery_id: [{header: X-Delivery-Id}]    # the same for a repeated delivery
```

Paths are JSONPath (RFC 9535) up to 256 characters, without `..`, a filter inside a filter, `$` inside a filter and lists of selectors. Conditions are `in`, `not_in` and `exists`. A path gives one value; `null` and an empty string count as no value. The parts of `object_key` and `delivery_id` are joined with `/`. The input is checked against `input_schema` of every scenario the source starts. Without `event` the body is the input, and the key of the object and the delivery come from `X-Charter-Object-Key` and `X-Charter-Delivery-Id`.

Until the key is proven the answer is `404`, whatever is wrong. After that it is `200` with the `outcome`, because many systems turn a webhook off after a few errors:

| `outcome` | What happened |
|---|---|
| `accepted` | runs start, one for each scenario of the source |
| `duplicate` | this delivery was accepted before |
| `filtered` | no group of `when` holds |
| `rejected` | `not_json`, `missing_field`, `input_schema`, or `unused`: the version that works has no such source |
| `held` | `paused`, `stopped`, `organization`, `entitlement`, `limit` (60 runs a minute), `loop` |

`413` is a body over 1 MiB, `429` more than 600 events a minute, `503` an event the core could not write: send it again. `loop` stops an agent that causes its own events: ten events in a row about one object, each within 2 minutes after the agent changed something for it. The core sees this only with an `object_key`.

A run of a webhook without a place to answer in writes to no channel: its answer stays in the run and an approval waits in the UI. The same input for the same object starts a new run, unlike `/v1/hooks`; only `delivery_id` tells a repeat.

For the owner and administrators, under `/v1/agents/{name}/webhooks`:

- `GET` lists the webhooks with their state: `no_key`, `waiting`, `ok`, `rejected`, `held`, `unused`.
- `PUT .../{connection}/{source}/key` `{"mode", "replaces", "secret"}` issues a key and shows it once; the old one stops working at once. `replaces` is `set_at` of the key you saw or `null` (`409 stale` when it has changed). `secret` is for a signature whose secret the other system made. `DELETE` revokes the key.
- `GET .../{connection}/{source}/events` lists what came, `GET .../events/{id}` shows a body, `POST .../events/{id}/replay` `{"request_id"}` runs an event again with the version that works now, `DELETE .../events` deletes the bodies.

Events are kept for 14 days, or for `CHARTER_JOURNAL_BODY_RETENTION_DAYS` if that is less; bodies up to 256 KiB, the last 50 of a webhook. The key is cut out of what is kept.

### Before the first publication

The draft of an agent that is not published yet has webhooks too, those of the event sources its package declares (`?object=<id>` in the routes above). An event is tried on the draft: the scenario runs as an evaluation does, with functions to read only, so nothing is changed outside. The outcome is `trial`; an event that comes while the draft makes no package is kept as `sample` and can be run again later. A webhook of a draft tries 20 events a day, and those a person runs again are not counted. The trials read with the accesses of the creator of the draft, so only the creator sees their results; when the creator has proved the shadow channel of the connection (`POST /v1/agents/{name}/channels?object=<id>`), each result is posted there. A publication hands the webhooks and the channels to the agent: the addresses and the keys stay. A draft put into the archive loses its keys.

### Ask for a connection in the conversation

A scenario of a conversation about an object that declares the built-in `@links` offers the model `charter.read_link`: up to ten addresses the person sent, read with the key of that person. The installation says which agents may have it and which addresses it knows ([Links people send](/integrations-file/#links-people-send)); any other agent is refused at the publication. The text is kept as a file of the conversation: everyone who sees the conversation sees it, it goes when the message goes, and journals keep only the address, the title and the version. The input lists what was read in `object.links`, and a `put` with `from` takes such a file into the knowledge word for word, with the address, the version and the date in its first line. An evaluation case gives the answers in `links`: `[{url, state, title, version, text}]`, or `items` and `item_url` for a folder, with the states `read`, `partial`, `list`, `no_key`, `refused`, `not_opened`, `unsupported`, `not_given`, `not_text`, `no_person`.

A scenario that declares the built-in `@connect` offers the model `charter.request_connection`. With `kind` (`webhook` or `access`) and `name` the person gets a card with the form of the core in the thread, for a webhook or for the access to an integration the package declares; without arguments the model gets the states of all of them. The key goes from the form to the core, and the model learns only the state and how the last events were read. When the person who writes is the owner of the connection, the model also gets the latest event with its long values cut, and that read is in the audit log. An agent that works on an object with a draft asks for the connections of the draft, any other agent for its own. A key pasted into the conversation of such an agent is hidden from the model. What waits for the owner is in the input too, as `object.connections`: `[{kind, name, state}]`. In a case of an evaluation the tool answers with `connect` of the case.

A system of the installation ([Systems](/integrations-file/#systems)) need not be in the draft to be asked for. With `kind: system`, `name`, `functions` (`[{name, mode, when}]`) and, when the agent has several, `scenario`, the owner of the draft gets the card at once: they enter the key, say when the agent makes the change and whether it asks each time, and agree. The core then writes the system, the functions, the action and the schema of its arguments into the files of the draft of a published agent, with the agreement or not at all, and leaves the rest of each file as it is. `mode` is a wish: only the owner chooses it. One scenario makes one change, so another takes its place, and the card says so. For an agent that has no package yet the core keeps the key and the agreement. Such a scenario cannot write systems of the installation into the files of a published agent itself: its `state_ops` are refused with the way to ask.

When the changes of an answer are still wrong after its corrections, the conversation gets the words of the answer without them, with a note that nothing was saved.

## Conversations

A message is a run like any other. The core keeps the conversation (`conversation_messages`), answers messages of one conversation in order and, with `memory: thread`, puts earlier turns into the input:

```json
{"conversation": "...", "message": {"author": "...", "text": "..."}, "history": [{"role": "user|agent", "author": "...", "text": "...", "at": "..."}]}
```

The response template may cut a long answer into messages with `{{ thread }}`: the text before its first call is the main message, each next piece a message in the thread of the main one. The main message goes where the run answers (the thread of the launch, if any, else the root of the channel), the parts follow under it in order, at most 50 messages: the main one, 48 parts and one that says how many did not go out. Each message the channel took is remembered at once, so a repeated delivery posts only the rest, under the same main message. The blocks `done` and `rejected` are cut the same way; a conversation about an object keeps the pieces as one message of the agent, joined with an empty line. `{{ thread }}` in checks or `action_render` fails `validate`. A message the channel refuses (4xx other than 408 and 429: over its length limit, a root that is gone) fails the run at once, without repeats. In Mattermost a thread of a channel is a conversation of its own, while a direct message channel is one conversation and a thread in it only says where the answer goes.

`users` on a message source in the connection lists who may talk to the agent; others get 403 and the driver tells them. A source with `receiver: web` may also name `groups`: OIDC groups of people who talk to the agent in the UI. The core knows no chat: a driver maps its threads to conversation IDs.

### Talk to an agent in the UI

A person talks to a published agent in the chat of the UI when one of its connections has a message source with `receiver: web` that lets the person in; the agent needs no channel. The talk goes on the version the connection runs on, by its grant: live, or in shadow, where the agent answers and does nothing. The owner of the agent and an administrator may always talk to it, in shadow where the source does not let them in. An agent with `memory: object` is talked to about its objects, on their screen.

- `POST /v1/agents/{agent}/conversations` `{"message_id", "text"}` starts a talk with its first message; the same `message_id` gives the same talk. `409 agent_held` – the agent is paused or stopped, `409 no_talk` – nothing in it starts by a message here; whoever is not let in gets `404`.
- `GET /v1/conversations/{id}` gives the talk with its open approvals, `PATCH` renames or archives it, `GET …/messages` and `POST …/messages` read and continue it, `GET …/events?after=` streams it as an object's events, `POST …/stop` cuts the answer under way, `PUT …/messages/{seq}/rating` rates an answer.

What the agent answers and asks stays in the talk: nothing goes to `channels.reply`, and a channel driver cannot continue a talk by its id. An approval stands in the talk; the person of the talk answers it as an owner would, the owner of the agent and the platform may too, and `distinct_approver` holds. What was said is of the person: the owner of the agent sees the run, its steps, time and cost without the texts, the errors and the bodies (`403 content_closed`); an administrator may read a talk, and each read is `conversation.read` in the audit log. A talk nobody speaks in for 180 days loses its messages.

An act scenario in a conversation names the output field with the action arguments, `spec.action_input: draft`. A turn without the field is an answer; a turn with it shows the answer with Approve and Reject buttons bound to the draft fingerprint. A newer message in the conversation replaces a pending draft. After the decision the template block `done` or `rejected` renders the outcome, with `.action.input`, `.action.result` and `.action.by`.

The Mattermost driver serves the logical system `chat` (`CHARTER_MM_SYSTEM`) and listens as each agent bot named in `spec.identities` with that system and a token in `CHARTER_MM_BOTS`, over a websocket pinged every 30 seconds and reconnected when a pong is late. A post reaches the agent when it names the bot as `@name` (not `@channel` or `@here`) or comes in a direct message; a thread is a conversation, in direct messages the channel is. `channels` on the message source binds a connection to channel IDs. The agent answers as its own bot.
