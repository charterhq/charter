---
title: Results and ratings
description: Say what a good run of your agent is, and see how often it happens and what it costs.
---

The status `ok` says that a run finished. It does not say whether the run was of use. Declare the results your agent may come to, and the journal counts them.

## Declare results

List them under `spec.outcomes` of `agent.yml`, each with a polarity: `positive`, `negative` or `neutral`.

```yaml
spec:
  outcomes:
    - {id: ticket_created, label: Ticket created, polarity: positive}
    - {id: duplicate, label: Already reported, polarity: neutral}
    - {id: not_enough_facts, label: Not enough facts, polarity: negative}
```

This is enough: every scenario may now come to any of them, and the model names the one that fits.

## Set the result by what was done

An action or a transition is better evidence than the words of the model. Name the result it leads to:

| Where | Field | When it is set |
|---|---|---|
| a step of the [actions](/actions/) of a scenario | `outcome: ticket_created` | the step is done |
| a transition of the object | `outcome: ticket_created` | the transition succeeded |

A scenario may also narrow the list with `outcomes: [ticket_created, duplicate]`. With `outcomes: []` it has none. `outcome` of a step has to be among the results of its scenario.

The result stands once the action is done, even if the answer then fails to reach people. If the core goes down between the call of a tool and the commit of its stage, the run ends with an unknown outcome and no result.

## How the model names a result

This happens when the scenario has results and its output schema is an object. The core then:

1. adds the required field `_charter_outcome` to the schema: an id of one of the results, or `null`;
2. adds a line per result with its label to the instructions;
3. takes the field out of the output before the output is checked and stored.

The core records the result only if the run ends `ok` and the id is one of the scenario's. Otherwise the run gets a `run.warning`.

A package cannot declare `_charter_outcome` itself. If the output is not an object, the package loads with a warning and the model names no result.

## Which result wins

| Source | Trust |
|---|---|
| an action | highest |
| a transition | middle |
| the words of the agent | lowest |

The most trusted source wins, and at equal trust the last result does. The table `run_outcomes` keeps every one. Words that lost to an action stay there as not accepted.

## Ratings of people

People rate an answer of an agent in a web conversation with a thumb up or down. They can change the rating or take it back.

A rating beats the result. The effective polarity of a run is the last current rating of anybody. Without ratings it is the polarity of the result. The table `run_ratings` keeps every rating.

Rating is on for every scenario with a web conversation. You can state it with `spec.feedback: {unit: response}`. `unit: item`, a rating for each item of an answer, is not supported.

```http
PUT /v1/objects/{id}/conversations/{cid}/messages/{seq}/rating

{"value": "up"}
```

`value` is `up`, `down` or `null` to take the rating back. For a talk without an object the address is `PUT /v1/conversations/{id}/messages/{seq}/rating`. Only a person who may talk to the agent can rate: a bearer token gets 403.

## The numbers in the journal

The journal counts benefit over finished runs that declare results or have a rating. Runs in shadow do not count, and neither do conversation turns without a result or a rating.

| Number | How it is counted |
|---|---|
| share of positive runs | positive runs over all counted runs |
| share of runs without a result | runs that came to no result over all counted runs |
| cost of the benefit | all the money of agents that declare results, over their positive runs |
| cost of a positive run | the money of the positive runs with a known price, over their number |

The cost of the benefit includes runs that led nowhere, so it says what one good result really costs. To see the runs behind a number, filter the [journal](/journal/) by `polarity`, `outcome` or `outcome_source`.
