---
title: Objects
description: Give an agent a work item it keeps for days, with fields, stages and people who own it.
---

An object is a piece of work an agent and people keep between runs: a report, a request, a draft of another agent. Use it when the work takes several conversations or events and its result has to be in one place.

An agent without objects keeps nothing but its journal. Everything on this page needs `memory: object`.

## What do you need?

| Task | Page |
|---|---|
| Describe the fields, the stages and what people see | this page |
| Let a button, a conversation or an event change an object | [Scenarios over an object](/object-scenarios/) |
| Move an object to the next stage, with checks and an approval | [Stages and approvals](/object-transitions/) |
| Publish an agent from the files an object keeps | [Publish from an object](/publish-from-object/) |
| Change an agent that is already published | [Drafts of agents](/agent-drafts/) |
| See what an agent answers before it works | [Try an agent](/try-agent/) |
| Send files and links in a conversation | [Files in a conversation](/attachments/) |
| Call the API or read the events | [Objects API](/objects-api/) |

## Describe an object

Two files are enough: the card of the agent and the schema of the state. This agent writes postmortems of incidents:

```yaml
# agent.yml
spec:
  memory: object
  object:
    schema: object/schema.json
    opener: object/opener.md.tmpl
    stages:
      - {id: draft, title: Draft, artifacts: [{kind: text, title: Text}]}
      - {id: published, title: Published, artifacts: [{kind: page, title: Wiki page}]}
    labels:
      frozen: The postmortem is in the wiki.
    views:
      - {id: text, title: Text, template: object/text.md.tmpl}
```

```json
{
  "type": "object",
  "required": ["summary"],
  "properties": {
    "summary": {"type": "string", "title": "What happened", "description": "What broke, and for whom?"},
    "causes": {
      "type": "array", "title": "Causes", "minItems": 1, "x-charter-collection": true,
      "items": {"type": "object", "properties": {"id": {"type": "string"}, "text": {"type": "string"}}}
    },
    "remarks": {"type": "string", "title": "Remarks of the review"}
  }
}
```

A larger package that works is in [`examples/builder`](https://github.com/charterhq/charter/tree/main/examples/builder).

| Field of `spec.object` | What |
|---|---|
| `schema` | JSON Schema of the state |
| `opener` | template of the first message of a conversation. It sees `.Title`, `.Missing` (fields with `.Title` and `.Question`), `.Filled` and `.Total` |
| `stages` | the stages people see, in order, with the artifacts of each |
| `labels.frozen` | what a window says once the object left its first stage |
| `views` | read-only texts made of the object |
| `transitions` | how an object moves: [Stages and approvals](/object-transitions/) |

All these words come from the package. The core and its web UI have none of one agent.

## Describe the fields

In the schema of the state `title` is the label of a field, and `description` is the question an empty field asks. `required` and `minItems` say what is missing.

Every change is checked against the form of the schema: the types, and not `required`, `minItems`, `minLength` or `minProperties`. So a state filled in part is fine.

| Mark on a field | What it does |
|---|---|
| `x-charter-readonly: model` | the model may not change the field |
| `x-charter-collection: true` | the field is an array of objects with an `id`, changed one item at a time |
| `x-charter-check: package` | a collection of `{path, content}` has to load as an agent package at every write, as `agentctl validate` loads it |
| `x-charter-check: systems` | in a collection of `{path, content}` each file `systems/<name>.yml` has to read as [a system](/package-systems/) at every write |
| `x-charter-files: changes` | the collection keeps the changed files of a [draft](/agent-drafts/#set-up-the-agent-that-changes-others) |
| `x-charter-clone: skip` | a copy of the object leaves the field out |
| `x-charter-clone: {set: <value>}` | a copy starts with this value |
| `x-charter-node` | where the field sits when a window draws the state as a flow |
| `x-charter-short` | the label where the title does not fit, on a node of the flow for example |

`x-charter-node` is `input`, `subject`, `limits`, `output`, `check`, `note` or `none`. Only one field may be `subject` and only one `limits`. A field with `none` is not in the flow, and a view leads to it. The core only passes this mark and `x-charter-short` on.

With `x-charter-check` a person who writes broken files gets 422 `invalid`, and the model gets one more try.

:::caution
Objects outlive versions of the agent. A new version may add fields to the schema. It may not remove a field or change its type.
:::

## Show the object as a text

A view is a Go template over the object. This one lists the causes and leads to their field:

```text
{{.title}}
{{.state.summary}} #@summary
{{range .state.causes}}- {{.text}} #@causes
{{end}}
```

| In a view | What |
|---|---|
| data | `.id`, `.key`, `.title`, `.rev`, `.attrs`, `.state`, and what [checks](/object-transitions/#hold-a-transition-back) see |
| functions | `json`, `lower`, `lines`, `sentences`, `has` |
| a missing key | renders as nothing |
| a line that ends in ` #@<field>` | leads to that field |

The snapshot of the object has every view rendered over the state as it is now, with `error` if it did not render. The web UI shows a view for the artifact whose `kind` is the `id` of the view. Before the stage of the artifact comes, the view is shown as a draft.

## Start an object as a copy

`POST /v1/agents/{agent}/objects` with `from: <id>` copies the state of another object of the agent that the caller sees. The `x-charter-clone` marks say what is left out or replaced.

## Who sees an object

| Who | What they see |
|---|---|
| a person with a role on the object, `owner` or `member` | the object |
| the owner of the agent | every object of the agent |
| the platform: its tokens and people with the platform role | every object |
| others | 404 |

Whoever creates an object is its owner. An owner of the object, the owner of the agent or the platform changes the roles.

## How long objects are kept

| What | How long |
|---|---|
| events of an object | 30 days |
| an object without activity | after 30 days it goes to the archive. The draft of a published agent does not |
| conversations of an archived object | deleted 180 days after the archive |

<span id="the-draft-of-a-published-agent"></span>

The draft of a published agent is an object too: see [Drafts of agents](/agent-drafts/).
