---
title: Change other systems
description: Let an agent make several changes in a run, one after another, and choose which of them a person agrees to.
---

A run may change something in other systems: comment an issue, set a label, write to a channel. The scenario lists these changes. The model says what goes into each, and Charter makes them.

## List the changes

In `scenario.yml`:

```yaml
spec:
  autonomy: act
  actions:
    - id: comment
      title: Comment the issue
      function: tracker.add_comment
      input: comment
      confirm: none
    - id: label
      title: Set the label
      function: tracker.add_label
      input: label
      confirm: person
    - id: tell
      title: Write to the channel
      function: chat.send
      input: message
      confirm: none
      after: [label]
  approval: {timeout: 4h}
```

| Field | What |
|---|---|
| `id` | the name of the step in the scenario |
| `title` | what it does, for people |
| `function` | the function that makes the change. `spec.tools` of `agent.yml` has to declare it |
| `input` | the field of the output with the arguments. `null` there leaves the step out. A single step without `input` takes the whole output |
| `confirm` | `person`: a person agrees first. `none`: it goes by itself |
| `important` | `true`: when it is not done, nothing after it is done |
| `after` | earlier steps this one makes no sense without |
| `render` | fields of the arguments drawn by a template: `[{field: body, template: body.tmpl}]` |
| `outcome` | the [result](/run-results/) of the run once the step is done. Of several steps the last one done sets it |

`approval` says how people are asked: `timeout`, and `distinct_approver: true` when the one who started the run may not agree to it.

The rights of the agent stay the limit: see [Rights of an agent](/agent-rights/). A change with the key of the owner may ask the owner even when the step has `confirm: none`.

## When people are asked

The steps go in their order. The first one that needs a person stops the run, and one question asks about it and everything after it.

The person sees what is done already and exactly what each step would send. They may untick some steps:

- a step that is `after` an unticked one goes with it;
- everything after an unticked `important` step goes with it.

A value that is only a number has its name next to it when the installation [says how to read it](/integrations-file/#functions-of-a-system).

Exactly what the person saw is sent, even hours later. A function that replaces a whole value, such as all the labels of an issue, also overwrites what others added meanwhile. Where you can, use a function that adds.

In a chat each step has a button that turns it off and on. More than six steps are chosen in the interface: the message has the link.

**Deny**, or no answer in time, leaves out all the steps of the question. What is done stays done.

## When a step fails

| What happened | What follows |
|---|---|
| the system said no, or a right is missing | the other steps go on |
| the answer was lost | the step is not repeated: it may have been done. The run asks people to look |
| the change did not leave | it is tried again, then the others go on |
| an `important` step is not done | the steps after it are not made |
| a step named in `after` is not done | this one is not made |

The journal has an event `run.action` for each step that ended. A run that made some of its changes ends with the status `partial`, and its answer lists what is missing.

You can stop a run between two changes. The one on its way ends, the next ones are not made, and the same event does not make the first ones again.

One run makes at most 50 changes: [`CHARTER_RUN_CHANGES_MAX`](/settings/).

## Write the answer

Without a word from you the answer names what was not done. To say it yourself, use the steps in the response template:

```
{{ .changes.done }} of {{ .changes.total }} done.
{{ with .steps.comment }}{{ if eq .state "done" }}Comment: {{ .result.url }}{{ end }}{{ end }}
```

`.steps.<id>` has `title`, `state`, `reason`, `input` and `result`. After a question the block `done` or `rejected` of the template is used, when there is one.

A scenario with one step also has `.action`, with `input`, `result`, `state` and `by`.
