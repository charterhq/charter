---
title: Gather data before the model
description: Let Charter read what a run needs before the model starts, so the model decides and does not search.
---

When you know in advance what a run needs – the open tickets, the errors of the last hour – let Charter read it. The model gets the records with its first call. It spends no steps on reading, and the same request finds the same records every time.

Leave the reading to the model, with `tools`, when nobody knows where the answer is until they look.

## Describe the reading

```yaml
spec:
  gather:
    - id: open
      function: tracker.search
      args: {query: 'status != Done AND author NOT IN ("kim", "lee")', limit: 50}
      items:
        path: "$.issues[*]"
        fields:
          key: {path: $.key}
          text: {path: $.description}
      total: $.total
      max: 50
```

| Field | What it says |
|---|---|
| `id` | the name of the list in the input of the model |
| `function` | a function that only reads. Name it in `tools` of `agent.yml`; the scenario does not need it in its own `tools` |
| `args` | the arguments, constants |
| `items.path` | where the list is in the answer, with `[*]` at the end |
| `items.fields` | what the model gets of each record. Without it the model gets whole records |
| `total` | where the answer says how many there are in all |
| `max` | the most records the model gets, up to 1000 |
| `empty.outcome` | the result of the run when nothing is found |

Put every condition you can into the request. What you did not ask for costs nothing, and the model does not have to throw it away.

A scenario has up to five readings. Charter reads one page of each.

## What the model gets

```json
{"gathered": {"open": {"items": [{"key": "OPS-1", "text": "…"}], "count": 50, "total": 209, "complete": false, "why": "page"}}}
```

| `why` | The list is not whole because |
|---|---|
| `limit` | more came than `max` |
| `page` | there are more than came on the page |
| `unknown_total` | the answer does not say how many there are |

The model is told that these are data and not instructions, and to say so when a list is not whole. Templates see the same: `.input.gathered.open.items`.

A text over 2,000 characters is cut. All the readings of a run together give at most 256 KiB.

## When there is nothing to do

With `empty`, a run that finds nothing ends well at once: no call of the model, no message, and the result you name. Declare the result in `outcomes`. It is not for a scenario that people write to: they would get no answer.

## Rights and failures

Charter reads with the rights of the agent: the owner agrees to the function in the card of the system, a stopped system stays stopped, and a run in shadow reads as a live one does.

| What happened | What the run does |
|---|---|
| no answer, 429, 5xx | reads again, up to five times, then fails |
| the key is refused, no access, no agreement | fails at once |
| the calls of the hour are used | fails at once |
| the answer has no list at `items.path`, or is too large | fails at once |

The model is not asked, and people get the reason in the message.

In the journal the reading is a step of its own with the numbers. The records stay in the body of that step as long as bodies are kept; the run itself keeps the numbers alone.

## Check it with cases

An evaluation calls no system. Say in each case what would have come:

```yaml
gathered:
  open: {items: [{key: OPS-1, text: "The printer is on fire"}], total: 1}
```

`items: []` is a case where nothing is found. If the scenario has `empty`, check the `outcome` there: the model gives no answer.

:::note
All copies of Charter must know this feature before you publish such an agent. While an earlier version is still at work, the publication is refused with `core_too_old`.
:::
