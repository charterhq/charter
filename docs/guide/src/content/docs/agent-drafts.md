---
title: Drafts of agents
description: Change a published agent through an agent that writes packages, and publish the next version.
---

A draft is an [object](/objects/) that holds changes to a published agent. The owner says what to change, an agent that writes packages changes the files, and the current version keeps working until the draft is published.

## Open a draft

`POST /v1/agents/{name}/draft` opens it for the owner of the agent or an administrator. The draft is the object the current version was published from, or a new one. An agent has one draft.

The object keeps only the files that changed. The rest stays with the version the draft was opened from, the base. The core puts the two together at every check, trial and publication, so a file nobody changed is the same byte for byte.

An agent may have been published by an earlier release:

- files written in a form that is gone are read in the form of today and mean the same. The next version is published in it;
- what a later release checks more strictly does not stop the changes. It stands in `problems` and has to be mended before the publication. The current version works on.

## Start from a wrong answer

The owner can show an answer to the agent that writes agents: "Fix this" under the answer opens the draft with the answer attached. The message carries this part:

```json
{"type": "quote", "conversation": "...", "run_id": "...", "omit": ["question"]}
```

The core itself reads the question, the answer and the calls, without what `omit` names: `question`, `answer` or ids of calls. It keeps that copy with the message, so the copy stays in the draft after the talk is gone.

The scenario gets it as `message.quote` and `history[].quote`:

```json
{
  "agent": "ticket-triage", "run_id": "...", "question": "...", "answer": "...",
  "calls": [{"id": "...", "tool": "jira.get_issue", "input": {}, "output": {}, "error": "", "truncated": false}]
}
```

An input and an output are up to 8 KiB each. Only the person of the talk may quote it, and only in the draft of the same agent. Anything else is 422 `no_quote`. Whoever sees the draft reads the quote.

## Look at the changes

`GET /v1/objects/{id}/draft` tells what the draft changes and what it stands on:

| Field | What |
|---|---|
| `agent`, `base`, `current` | the agent, the version the draft stands on and the version that works now |
| `stale` | a version came after the base |
| `next_version` | the number a publication gets |
| `files` | the changed files: `path`, and `status` A (added), M (modified) or D (deleted) |
| `conflicts` | files both sides changed in the same or neighboring lines, not decided yet |
| `problems` | what keeps the package from loading |

The core numbers the next version itself: the first free patch, or the number in `agent.yml` when it is above every version.

To see how the draft answers, [try it](/try-agent/).

## Publish the draft

The transition is [`@publish`](/publish-from-object/). For a draft it is also refused with 409 in these cases:

| Code | Why | What to do |
|---|---|---|
| `base_changed` | the current version is not the base | move the changes to it with `rebase` |
| `conflict` | a conflict is open | decide each file with `resolve`, or write it anew |
| `no_changes` | nothing differs from the base | |

After a publication the object is the draft of the agent on the new version.

An object that is not the draft of an agent publishes over it only while the current version came from that object.

A script of the package that the draft leaves alone, with the way it is started, stays people's code. Any change of it is a model's code and is refused as such.

## Set up the agent that changes others

`CHARTER_BUILDER=<agent>/<connection>` names it, and it belongs to the service account. A new agent is closed to everybody but administrators, so [open it](/manage-agents/#open-an-agent-to-colleagues) once: without that people have no "New agent" in the chat. Its state schema marks the collections of files:

```json
{
  "package": {
    "type": "array", "title": "Package", "x-charter-collection": true, "x-charter-files": "changes",
    "items": {
      "type": "object",
      "properties": {
        "id": {"type": "string"}, "path": {"type": "string"},
        "content": {"type": "string"}, "deleted": {"type": "boolean"}
      }
    }
  }
}
```

The model reads the package under `object.files` of its input. What did not fit it reads with the built-in tool `@files`, which the model sees as `charter.files`. A knowledge file over 8 KiB comes in `object.state` by its size only, and is read with `charter.files` too.

### How the model changes files

It writes a file with `put` and changes one place with `edit`:

```json
{"op": "edit", "field": "package", "id": "persona.md", "old": "Answer at length.", "new": "Answer in two sentences."}
```

`old` has to be in the file exactly once, otherwise the output goes back to the model.

A long text a person attached needs no retyping. A `put` of a file in `knowledge/` takes `from` instead of `content` in its `value`:

```json
{
  "op": "put", "field": "package", "id": "k1",
  "value": {"path": "knowledge/rules.md"},
  "from": {"file": "<id>", "first": "1. Scope", "last": "2. Terms"}
}
```

- The core copies the file byte for byte, up to 64 KiB. For a PDF it copies the text layer.
- `first` and `last` take a piece: from the line `first` to the first line `last` after it.
- The core begins a `.md` file with a line `Source: <name>, <date>`.
- The input names the texts people sent under `object.attached`.
- A text with what looks like a key is refused.

### Test it

In `agentctl eval` a case can stand on a package as on the published version:

```yaml
id: shorter-answers
base_dir: packages/release-notes
attached: {file-1: attached/rules.md}
input:
  message: {text: "Make the answers shorter."}
checks:
  - {changed: [persona.md]}
```

| Field | What |
|---|---|
| `base_dir` | a package next to `cases/` |
| `changed` | the files the answer changes, no more and no fewer |
| `attached` | the texts of the files the input lists, by id |

## All calls

| Call | What it does |
|---|---|
| `POST /v1/agents/{name}/draft` | 201 a new draft, 200 the one there is |
| `GET /v1/objects/{id}/draft` | what the draft changes |
| `GET /v1/objects/{id}/draft/files?path=` | the text on both sides, `base` and `draft`. A binary file has `binary` and no text |
| `POST /v1/objects/{id}/draft/rebase` | moves the changes to the current version. Changes of one text in different places are put together, the others are in `conflicts` |
| `POST /v1/objects/{id}/draft/resolve` | `{"path", "take": "draft"}` or `{"path", "take": "base"}` decides a conflict |
| `GET /v1/objects/{id}/draft/steps` | [what the agent changes](/actions/#set-the-steps-by-hand) in other systems, by scenario |
| `PATCH /v1/objects/{id}/draft/steps` | `{"scenario", "step", "asks", "important"}`: what a person sets for a step |
| `POST /v1/objects/{id}/draft/reset` | `{"path"}` forgets the change of a file. Without it all changes are forgotten |

Opening a draft is refused with:

| Status and code | Why |
|---|---|
| 409 `source_git` | the version was published with a commit: change it in Git |
| 409 `no_files` | the files of the version are not kept: publish it once again |
| 409 `builder_off` | no agent here changes published agents |
| 422 `self_target` | the agent would change itself |
