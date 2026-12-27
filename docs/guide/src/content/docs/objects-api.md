---
title: Objects API
description: Every call, event and error of objects and their conversations.
---

This page lists the calls behind [objects](/objects/), for a client of your own. The web UI uses the same ones.

:::caution
These endpoints are experimental until a second agent uses them. They may change without staying compatible.
:::

## Follow an object

Read the snapshot, then continue from its `last_seq`:

```sh
curl -H "Authorization: Bearer $CHARTER_TOKEN" "$CHARTER_URL/v1/objects/$OBJECT"
curl -N -H "Authorization: Bearer $CHARTER_TOKEN" "$CHARTER_URL/v1/objects/$OBJECT/events?after=42"
```

If the stream needs events that are no longer kept, it sends `reset`. Read the snapshot again then.

## Objects

| Method | Path | What |
|---|---|---|
| `GET` | `/v1/me` | who the caller is: `person`, `platform` and more |
| `POST` | `/v1/agents/{agent}/objects` | `{connection, title, attrs, from}`. The caller becomes the owner |
| `GET` | `/v1/agents/{agent}/objects?connection=&archived=&cursor=&limit=` | the objects where the caller has a role. The owner of the agent and the platform get all of them |
| `GET` | `/v1/objects/{id}` | the snapshot |
| `PATCH` | `/v1/objects/{id}` | `{title, attrs}` |
| `DELETE` | `/v1/objects/{id}` | puts the object into the archive |
| `PATCH` | `/v1/objects/{id}/state` | `{fields: {name: {value, rev}}}`. `value: null` clears the field |
| `PUT` | `/v1/objects/{id}/members` | `[{person, role}]`, for owners |
| `POST` | `/v1/objects/{id}/runs` | `{scenario, rev}` → 202 `{run_id}` |
| `POST` | `/v1/objects/{id}/transitions` | `{to, rev, places}` → 202 `{run_id}`, or 200 `{stage}` for a transition without an action. `places` is for [`@publish`](/publish-from-object/#choose-where-it-answers) |
| `POST` | `/v1/objects/{id}/prepare` | `{to}` → 202 with the preparation that began, 200 when it goes on already or nothing is left to do |
| `DELETE` | `/v1/objects/{id}/prepare` | stops the preparation. The step that runs is cut and writes nothing |
| `POST` | `/v1/objects/{id}/answers` | `{to, rev, answers: {id: {option} or {text}}}` → 200 `{preparation, left, refused}`. Answers the [questions of a preparation](/object-transitions/#ask-the-person), for people with a role on the object |
| `GET` | `/v1/objects/{id}/events?after=` | server-sent events from `after` or `Last-Event-ID` |

The snapshot has the state, fields, `missing`, sources, stages, transitions, `actions`, views, `preparation`, artifacts, open waits, members, conversations and `last_seq`.

Calls for drafts of agents are in [Drafts of agents](/agent-drafts/#all-calls), and for trials in [Try an agent](/try-agent/).

## Conversations and files

| Method | Path | What |
|---|---|---|
| `POST` | `/v1/objects/{id}/conversations` | `{title}` → the conversation and its first message |
| `PATCH` | `/v1/objects/{id}/conversations/{cid}` | `{title, archived}` |
| `GET` | `/v1/objects/{id}/conversations/{cid}/messages?before=&after=&limit=` | the messages |
| `POST` | `/v1/objects/{id}/conversations/{cid}/messages` | `{message_id, text, parts}` → 202 `{run_id, seq, duplicate}`. With `parts` the text may be empty. A `message_id` that starts with `connected:` is refused: the core writes such messages |
| `POST` | `/v1/objects/{id}/conversations/{cid}/files?name=` | the file as the body → 201 `{id, name, kind, media_type, size}`, a draft of the caller |
| `GET` | `/v1/objects/{id}/files/{fid}` | the file. A draft only to its uploader |
| `DELETE` | `/v1/objects/{id}/files/{fid}` | deletes a draft, for its uploader |

## Events

Every change of an object is an event, numbered in the transaction of the change.

| Event | What happened |
|---|---|
| `object`, `members`, `conversation`, `state` | the thing it names changed |
| `message` | a message appeared or was closed |
| `message.part` | the agent added a part to its answer |
| `run` | a run is `accepted`, `running`, `waiting` or `done`, the last with its status |
| `wait.opened` | a transition waits for a person |
| `wait.closed` | `approved`, `rejected`, `expired`, `superseded` or `cancelled` |
| `artifact`, `stage` | a transition made an artifact or moved the stage |
| `prepare` | a preparation went on or ended |
| `draft` | the draft of an agent moved to another version, or a conflict was decided |

### An answer as it is written

The message of the agent appears with the run, with `status: running`. `message.part` adds to it while the model works. The final text closes it as `done`, and the end of the run without one as `failed`.

Parts have the names of the AI SDK UI message parts:

| Part | What |
|---|---|
| `text` | the text of the answer |
| `reasoning` | reasoning the model shares |
| `tool-call` with `state` | a call with its input. Its output or error then comes in place of the call |
| `tool-call` of `brief.write` | a field the run wrote |
| `data` named `changes` | what became of the [steps](/actions/) of the answer. `text` says the same in words |

An input or an output of a tool longer than 64 KB is cut (`truncated`). The trace keeps it whole.

## Errors

An error carries a `code` next to the text.

| Status and code | When |
|---|---|
| 404 | the object does not exist, or the caller does not see it |
| 404 `no_preparation` | the transition has no preparation, or none goes on |
| 409 `field_conflict` | the same field changed after `rev` |
| 409 `rev_conflict` | the object changed after `rev` |
| 409 `busy` | a transition, or a run of this scenario, is under way |
| 409 `no_transition` | no transition leads from this stage to `to` |
| 409 `not_ready` | `problems` lists what holds the start |
| 409 `frozen` | the object left its first stage |
| 409 `sent` | the file went with a message and is not a draft any more |
| 422 `incomplete` | `missing` lists the empty fields |
| 422 `invalid` | the schema or a check refuses the value |

Refusals of an upload are in [Files in a conversation](/attachments/#what-may-be-attached), those of a publication in [Publish from an object](/publish-from-object/#why-a-publication-is-refused).
