---
title: What an agent may do
description: Reading, changing, asking a person, and what is off in shadow.
---

Reading and changing are separate. An agent sees the functions to read that it declares and the installation lists. Every function that changes something needs a rule or the word of a person.

| The agent wants to | With a key of the installation | With a key of the owner |
|---|---|---|
| read | the function is in `read` of the server | the owner allowed it in the card |
| change | there is a rule in `access` | the owner answers each time, or allowed it once |
| change while in shadow | only with `in_shadow: true` | no |

## Rules of the installation

A rule names the agent, the function and the way it is called:

```yaml
access:
  # an action, after a person approved the draft
  - agent: ticket-triage
    server: jira
    ref: jira
    functions: [create_issue]
    via: action
  # an action without an approval
  - agent: ticket-triage
    server: jira
    ref: jira
    functions: [add_comment]
    via: action
    approval: any
  # the model calls it by itself, inside its step
  - agent: alert-triage
    server: jira
    ref: jira
    functions: [create_issue]
    via: loop
```

| Field | Default | Other value |
|---|---|---|
| `via` | `action`: the action of a scenario or a transition calls the function | `loop`: the model calls it inside its step |
| `approval` | `required`: the action runs only from a draft a person approved. A token of the core does not count | `any`: it runs without an approval |

## Changes with the key of an owner

A change is always one of the [actions](/actions/) of a scenario, and the model cannot call it as a tool. By default the owner is asked every time and sees what exactly will change. Only the owner of the agent answers, in Charter. If they proved their direct messages with the bot (the shadow channel "to me"), the question also comes there, with buttons.

In a system an administrator added in the interface, the administrator says it first: **Settings → Integrations**, the system, the function, **Let it go without one**. They choose the argument that names what is changed. Only an argument that is always given and holds one value fits. The word is about the function as the server showed it then: when its arguments change, every change is asked about again.

In a system of the integrations file the owner can let a change go without asking when the system has `auto: true` and the function is one of these:

- it has `undo: true` and a `target`. The agent then changes only what the event of the run is about: `target` equals the `object_key` the webhook took from the body;
- it has a `recipient`. The agent then writes only to the one the owner named.

Just before the change goes, the core checks the rights once more. If the key was taken back or replaced, the system was stopped, or the owner or the mode changed, nothing goes.

A change goes at most once. If its outcome is not known, it is never repeated. The journal (`tool.change_sent`) and the table `tool_changes` keep what was changed, in whose name, by whose word and how it ended.

## Shadow and evaluations

An agent in shadow and an evaluation see only the functions to read. A function granted with `via: loop` is refused with the reason `shadow`, and the model is told it is not available.

`in_shadow: true` lets an action run in shadow. It works only with `via: action` and `approval: any`.

:::caution
Use `in_shadow` only for a function that writes to a sandbox. The core does not check where the function writes: that depends on its arguments and on the server.
:::

## When a call fails

| What happened | What the core does |
|---|---|
| No server has the ref the agent declares | fails the step at once |
| A server is down | leaves the step its other tools |
| A step is tried again after a change in the model loop | gives it the saved result and makes no second call |
| The answer to a change in the model loop was lost | fails the run for people to check |
