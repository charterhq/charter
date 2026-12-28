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
| `from` | arguments taken from the answer of an earlier step: `{issue_key: create.key}` |
| `render` | fields of the arguments drawn by a template: `[{field: body, template: body.tmpl}]` |
| `outcome` | the [result](/run-results/) of the run once the step is done. Of several steps the last one done sets it |

`approval` says how people are asked: `timeout`, and `distinct_approver: true` when the one who started the run may not agree to it.

The rights of the agent stay the limit: see [Rights of an agent](/agent-rights/). A change with the key of the owner may ask the owner even when the step has `confirm: none`.

## Use a value of an earlier step

A step can take what an earlier one got: create an issue, then label it and write its number to a channel.

```yaml
actions:
  - {id: create, title: Create the issue, function: tracker.create_issue, input: issue, confirm: person}
  - {id: label, title: Set the label, function: tracker.add_label, input: label, confirm: person, from: {issue_key: create.key}}
  - {id: tell, title: Write to the channel, function: chat.send, input: message, confirm: none, render: [{field: text, template: note.tmpl}]}
```

`from` gives a whole argument, and the model is not asked for it. For a piece of a text use the template of `render`, here `note.tmpl`:

```
We have {{ .steps.create.answer.key }}: {{ .output.issue.summary }}
```

Charter takes the value from the answer of the system. The model does not write it.

- The integrations file names the values in [`answer`](/integrations-file/#functions-of-a-system), a [system of the package](/package-systems/) in its own `answer`. Both steps go with the key of the owner.
- A step that takes a value needs the earlier step: `after` is not necessary. When the earlier step is not done, or its answer has no fit value, the step is not made.
- The question says which values come later, and after which step. A value that is there already is shown.
- Who gets a message never comes from an answer. What a step changes comes only from `creates` of the same system.
- In a template `.steps` stands alone, without a condition or a function.

The publication answers `core_too_old` while a core of 0.40 or earlier is at work.

## Change something and look what came of it

The steps of `actions` are made after the model has answered. When what to do next depends on what came of a change, let the model make it while it works: restart the service, look at its state, and either report or roll back.

```yaml
spec:
  autonomy: act
  tools: [ops.get_state]
  changes:
    - {function: ops.restart, max: 2}
    - {function: ops.rollback, max: 1}
```

`max` is how many times a run may call the function. A function stands in `changes` or in `actions`, not in both.

Nobody is asked in the middle of the work, so only a change that needs no question is made:

- it goes with the key of the owner, and the owner allowed it "By itself";
- it changes what the event of the run is about. The model cannot restart another service, whatever a text it has read tells it.

Any other is not offered to the model, and the model is told why. A new agent with such a change is ready to be published, and its card says what is left to allow. In shadow and in a trial nothing is changed either.

| What happened | What follows |
|---|---|
| the system said no | the model is told and decides what to do |
| the answer was lost | the model is told to look and to say what it sees. The same change of the same thing is not made again, and the run ends as `partial` |
| the model broke off and starts anew | what is done is not repeated, and what it read before the change it reads again |
| a person stops the run | the change on its way ends, the next one is not made |

These changes and the steps of `actions` count together towards the limit of a run. In the journal and in `GET /v1/runs/{id}` they come first, with `by: model`.

The publication answers `core_too_old` while a core of 0.41 or earlier is at work. Before you go back to such a core, stop the agents with `changes`.

## Set the steps by hand

The panel of a draft shows what the agent changes, step by step. The same list stands under an answer of the builder that changed it.

Two things of a step are set there: whether it asks, and whether it is important. For the order, the links and the values tell the builder in words.

What you set stays when the builder writes the agent anew. It changes when you ask the builder to change that very step.

A step may ask whatever is set:

- the installation lets nobody make this change without a person;
- it changes what the agent has just created;
- the owner allowed it with a question. Then "By itself" opens the rights of the agent in that system.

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
| a step this one needs is not done, or has no value for it | this one is not made |

The journal has an event `run.action` for each step that ended. A run that made some of its changes ends with the status `partial`, and its answer lists what is missing.

You can stop a run between two changes. The one on its way ends, the next ones are not made, and the same event does not make the first ones again.

One run makes at most 50 changes: [`CHARTER_RUN_CHANGES_MAX`](/settings/).

## Write the answer

Without a word from you the answer names what was not done. To say it yourself, use the steps in the response template:

```
{{ .changes.done }} of {{ .changes.total }} done.
{{ with .steps.comment }}{{ if eq .state "done" }}Comment: {{ .result.url }}{{ end }}{{ end }}
```

`.steps.<id>` has `title`, `state`, `reason`, `input`, `result` (the whole answer of the system) and `answer` (the values named for the function). After a question the block `done` or `rejected` of the template is used, when there is one.

A scenario with one step also has `.action`, with `input`, `result`, `state` and `by`.
