---
title: Try an agent
description: See what an agent or its draft answers on examples and on real inputs, without any change in other systems.
---

A trial runs the model step of an agent on one input and shows the answer. Use it before you publish a [draft](/agent-drafts/) or turn an agent live.

## What a trial does

- It takes no action, calls no function that changes anything, sends no message and leaves no run in the journal.
- It reads other systems with the accesses of the owner. So only the owner starts it (403 `not_owner`) and sees what it gave.
- It counts as a start of a run (`runs.start`).

## On the examples of the package

The tab Examples in the chat lists the cases of the evaluation set of the agent or its draft. The owner starts them there. An administrator sees the cases.

| Call | What it does |
|---|---|
| `GET /v1/agents/{name}/examples` | the cases of the published version |
| `GET /v1/objects/{id}/draft/examples` | the cases of the draft |
| `POST /v1/agents/{name}/trials` | `{"scenario", "case"}` → 202 `{"id"}` |
| `POST /v1/objects/{id}/draft/trials` | the same for the draft |
| `GET /v1/trials/{id}` | the trial |

The list is `{"can_try", "items"}`. Each item has:

| Field | What |
|---|---|
| `scenario`, `title`, `connection`, `case`, `input` | what is tried |
| `expects` | the checks: `check`, `pass`, `detail`. Checks of code are answered in `pass`. Criteria in words have no `pass`: they are for the person |
| `unfit` | the case runs in `agentctl eval` only, because it stands on `base_dir`, `trial` or an object with a state |
| `last` | the last trial. `last.tool` and `last.result.action_args` say what a run would go on to |

A case runs with the parameters and the catalog of the installation, and not with its own `params` and `catalog_file`.

## On real inputs

When a [preparation](/object-transitions/#prepare-everything-with-one-button) comes to be ready and the draft makes a package, the core tries it on inputs that really came. It takes five at most:

1. What the creator of the draft gave. When there are events for the rest, three of these stay.
2. The latest events of its webhooks.
3. For the owner of the published agent the draft changes, the events that came by `/v1/hooks`.

Of the events it takes one for each object key. An input is not tried twice on the same files.

Such a trial reads with the accesses of the creator, and its answer goes to no channel. Trials do not hold the preparation:

| Field of the snapshot | What |
|---|---|
| `preparation.trials` | how many trials there are |
| `preparation.trials_held` | why some did not start: `limit`, `package` (the files make none) or `error` |

`GET /v1/objects/{id}/draft/trials` gives the answers to the creator alone. A `POST` there starts more:

| Body | What is tried |
|---|---|
| `{"scenario", "input"}` | an input you give |
| `{"scenario", "text"}` | the same for a scenario whose input is one text |
| `{"real": true}` | the inputs that came already |

## How long results are kept

Results are kept as long as the events of webhooks, up to 14 days. A trial of an event that came by `/v1/hooks` is read from the run the event started, and is deleted with that run. When the agent goes to another owner, the trials of its draft are deleted.
