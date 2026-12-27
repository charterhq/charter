---
title: Test an agent
description: Write cases, run them through the core before publishing, and see what a case can check.
---

An evaluation runs an agent on cases you wrote and checks the answers. Do it before you publish a version. Nothing is published, and no action runs.

## Write a case

One file is one case, `scenarios/<scenario>/eval/cases/<id>.yml`:

```yaml
id: refund
input:
  ticket: {id: "T-1", subject: "Refund", body: "I was charged twice, please refund."}
expected:
  category: billing
  queue: billing
checks:
  - {path: reason, matches: "(?i)charge|refund"}
  - the reason mentions that the customer was charged twice
```

`expected` and the checks with fields are compared by code. A check written as plain text is a criterion for a judge model.

## Run the cases

```sh
CHARTER_URL=... CHARTER_TOKEN=... agentctl eval examples/ticket-triage
```

How to get `agentctl` is in [Running Charter](/operations/#agentctl).

| Flag | What it does |
|---|---|
| `--scenario s` | runs the cases of one scenario |
| `--case id` | runs one case |
| `--connection name` | takes the parameters and the knowledge of that team |
| `-j N` | runs N cases at once, 2 by default |
| `--json` | prints reports as JSON lines |

The token is one of the platform or one with an owner. It runs only an agent the caller may publish, or a new name. Evaluation calls the model and costs money, so every case goes to the audit as `eval.run`.

## How a case runs

A case goes through the core like a live run: the input schema, the model with the tools of the scenario, the output schema and the [checks](/check-results/) with up to two corrections. The differences:

- nothing is published or recorded in the journal, and nobody gets an answer;
- the functions of the actions are not offered to the model;
- only functions that read are there: see [Shadow and evaluations](/agent-rights/#shadow-and-evaluations).

The judge is a model of the class `CHARTER_EVAL_JUDGE_CLASS`. By default it is the class of the scenario.

## Checks of a case

Each check has exactly one of these:

| Check | Passes when |
|---|---|
| `{path: queue, equals: billing}` | the field has this value |
| `{path: reason, matches: "(?i)refund"}` | the field fits the expression |
| `{path: labels, contains: urgent}` | the field contains the value |
| `{path: draft, exists: false}` | the field is there, or is not |
| `{actions: [comment, label]}` | the run would go on to exactly these [steps](/actions/), before anyone is asked; `[]` means none |
| `{outcome: resolved}` | the model named this result; `null` means none |
| `{called: tracker.get_issue}` | the model called this tool |
| `{not_called: tracker.get_issue}` | the model did not call this tool |
| `{starts: [critique]}` | the answer would [start](/launches/#start-a-scenario-from-a-conversation) exactly these scenarios; `[]` means none |
| `{offers: [critique]}` | the answer offers exactly these scenarios by a button |
| `{changed: [persona.md]}` | the answer changes exactly these files of the package in `base_dir` |
| plain text | the judge model agrees |

## Fields of a case

| Field | What |
|---|---|
| `id` | the name of the case |
| `input`, `input_file` | the input, or a JSON file with it. The path goes from the folder `eval` |
| `params` | parameters of the scenario for this case |
| `expected` | fields of the output that have to be equal. An object may have more fields than you name |
| `checks` | see above |

An evaluation has no person and starts nothing. These fields stand in for what a conversation has:

| Field | Stands in for |
|---|---|
| `input.object.actions` | the state of the scenarios a conversation may start |
| `links` | what [links people send](/conversation-tools/#links-in-an-evaluation) give |
| `connect` | the answer of [`charter.request_connection`](/conversation-tools/#ask-for-a-key-or-a-webhook). An event map the answer writes for its `name` is checked by its `sample` |
