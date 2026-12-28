---
title: Stages and approvals
description: Move an object to its next stage, with checks, a preparation and the word of a person.
---

A transition moves an [object](/objects/) from one stage to another on the word of a person. It can check the object first, ask for an approval and call one function of a tool, for example to create a page in a wiki.

## Publish a page with an approval

```yaml
spec:
  tools:
    - {ref: wiki, functions: [create_page]}
  object:
    transitions:
      - from: draft
        to: published
        label: Publish
        hint: The page appears in the wiki once an owner confirms it.
        requires: complete
        checks: object/publish-checks.tmpl
        approvers: [owner]
        timeout: 48h
        action: wiki.create_page
        params: object/publish-params.json.tmpl
        result_artifacts: .artifacts
```

`params` is a Go template of the arguments of the function:

```text
{"title": {{json .title}}, "body": {{json .state.summary}}, "author": {{json .initiator}}}
```

## What happens

1. A person presses the button, `POST /v1/objects/{id}/transitions {"to", "rev"}`. The core checks `requires` and `checks`.
2. A run starts, with no model step. The arguments come from the object on the revision of the command.
3. The wait shows the arguments with their fingerprint. A person in `approvers` answers with `POST /v1/waits/{id}/resolve`.
4. The action runs once. With its result the core writes the artifacts and moves the stage.

Any change of the state while the wait is open closes it as `superseded`.

:::note
After the first stage the state is frozen, because it went out with the transition. Edits get 409 `frozen`, the model sees `object.frozen`, and its `state_ops` are not applied.
:::

## Move without an action

Leave `action` out for a move people make, back to fixing for example:

```yaml
transitions:
  - {from: published, to: draft, label: Fix, on: message}
```

The stage moves at once, without a run. Such a transition may have `requires` and `checks`. It has no `params`, `approvers`, `timeout` or `result_artifacts`.

With `on: message` a message of a person at that stage makes the move, so a conversation goes on after a stage that closed the state. The app shows no button for it, the prompt box says that a message changes the object. A transition with `on` has no `requires` and no `checks`.

## Hold a transition back

`checks` is a template that writes what keeps the transition from starting, one reason a line. This one wants a review of the latest state:

```text
{{if not .ran.review}}
the postmortem has no review yet
{{else if .stale.review}}
the text changed after the review
{{end}}
```

The snapshot shows the lines under `problems` of the transition. While there are any, a start is refused with 409 `not_ready`.

A transition that publishes has one more kind of problem, and Charter finds it by itself: a step of `spec.actions` gives a function of a connected system other arguments than it takes. The snapshot repeats these lines under `arguments` of the transition. A preparation mends them: the scenario of `repair` sees the arguments of the function in its catalog.

Templates of checks and views see the object and:

| Data | What |
|---|---|
| `.ran.<scenario>` | the revision the last successful run of the scenario left. Missing if it never ran |
| `.stale.<scenario>` | the scenario ran before a person or a conversation changed a field it reads |
| `.base` | the agent and the version a [draft](/agent-drafts/) changes |
| `.catalog` | what this installation can run |

The catalog has launch types and receivers, model and data classes, chat systems and the agents published here. `has` looks a value up: `has .catalog.models.classes "fast"`. It names kinds and agents, never addresses, settings, models or accounts.

An agent reads the same catalog as knowledge with `knowledge: [{builtin: catalog}]`. An evaluation case may bring its own with `catalog_file`.

## Prepare everything with one button

A transition may name the [scenarios with a button](/object-scenarios/#add-a-button) that lead to it. One command then runs them one after another:

```yaml
transitions:
  - from: draft
    to: published
    checks: object/publish-checks.tmpl
    prepare:
      label: Prepare
      steps:
        - {scenario: write, label: Writing the text}
        - {scenario: review, label: Reviewing it}
      repair: write
      notes: object/publish-notes.tmpl
```

`POST /v1/objects/{id}/prepare {"to"}` starts it, and `DELETE` on the same address stops it. With `first`, the name of a scenario over the object, that scenario runs before the steps: it mends what they are made of. A conversation starts it as `@prepare` in `spec.starts`. The input of that conversation has `object.next`: whether the transition is open, what holds it, the notes and how the last preparation went.

The core starts with the first step that:

- never ran;
- or ran before a change of a field it reads;
- or ran before the step it follows.

When every step is done and `checks` still write something, `repair` runs once more with the steps after it. A repair that leaves as many problems as there were is taken back.

| Field of `prepare` | What |
|---|---|
| `label` | the button |
| `steps` | the scenarios in order, each with the `label` people see while it runs |
| `once: true` on a step | one good run is enough, whatever changed since. Use it for a review that asks people questions |
| `repair` | the step that runs again. It cannot have `once` |
| `notes` | a template like `checks`, but its lines hold nothing. The snapshot lists them in `transitions[].notes` |
| `questions` | a template of JSON: [what only a person can answer](#ask-the-person) before the preparation goes on |

If a person or a conversation changes a field the steps read or write, the preparation stops. The step under way then writes nothing.

When a preparation of an agent is ready, the core [tries the agent on real inputs](/try-agent/#on-real-inputs).

### Ask the person

A step may find out that it lacks something only a person knows. `checks` of the next step then hold the preparation, and `questions` lets the person answer on a card, without a message to the agent. The template sees what `checks` see and writes a JSON array:

```yaml
[{{$sep := ""}}{{range .state.remarks}}{{if and .ask (eq .status "open")}}{{$sep}}{{$sep = ","}}
{"id": {{json .id}}, "text": {{json .ask}}, "hint": {{json .why}},
 "options": [{"label": "In English", "suggested": true}, {"label": "In German"}],
 "write": {"field": "remarks", "id": {{json .id}}, "answer": "answer", "set": {"status": "closed"}}}
{{end}}{{end}}]
```

| Field of a question | What |
|---|---|
| `id`, `text` | which question it is, and its words, up to 300 characters |
| `hint` | one line: what the answer changes |
| `options` | up to 4 ready answers: `label`, `suggested`, and `set` with fields of the state the choice settles |
| `own` | `false` takes only an option. Without options a person always answers in their own words |
| `about` | the field the answer makes more exact. The panel shows the answer under it |
| `answer` | what was answered already. The question is open while it is empty |
| `write` | where the answer goes: `field` of text, or `field`, `id` and `answer` for a property of an item of a collection. `set` are other properties of that item. The snapshot does not show it |

The snapshot has them in `transitions[].questions`, 10 open ones at most. `POST /v1/objects/{id}/answers` writes the answers as the words of the person. When none is left open, the preparation goes on by itself; `refused` says why it did not, and the answers stay. If a question was answered or changed after the `rev` of the caller, nothing is written: the answer is 409 `question_closed` with the questions of now.

Name the step that asks with `once: true`, or it asks again after every answer. Let the scenarios after it read the field the answers go to.

### See how it goes

The snapshot has `preparation`, and every change of it is an event `prepare`.

| `state` | What it means |
|---|---|
| `running` | a step runs |
| `ready` | nothing holds the transition |
| `blocked` | the steps are done, and the checks still hold the transition |
| `stopped` | a person stopped it, or something changed |
| `failed` | a step did not come to its end |

| Other field | What |
|---|---|
| `step`, `repairing` | the step that runs or ran last, and whether it runs to repair |
| `restored` | the repair made nothing better and was taken back |
| `reason` | `changed`, `interrupted`, `invalid` or `error` |
| `detail`, `problems` | what the step failed with, and what holds the transition |

## All fields of a transition

| Field | Default | What |
|---|---|---|
| `from`, `to` | | two stages. Only one transition may lead to a stage |
| `label`, `hint` | | the button, and what happens once the transition is confirmed |
| `requires` | none | `complete`: no field is missing |
| `checks` | none | the template of what holds the transition |
| `prepare` | none | the steps that lead to it. It needs `checks` |
| `on` | none | `message` |
| `action` | none | a function of `spec.tools`, or [`@publish`](/publish-from-object/) |
| `params` | | the template of a JSON object. It sees `.id`, `.key`, `.title`, `.rev`, `.attrs`, `.state` and `.initiator`, with `json`. A missing key is an error |
| `approvers` | `[owner]` | roles on the object: `owner`, `member` |
| `timeout` | `24h` | how long the wait is open |
| `result_artifacts` | none | the path in the answer of the tool to an array of `{kind, title, system, ref, url}` |
