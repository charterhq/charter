---
title: Scenarios over an object
description: Let a button, a conversation or an event work on an object and change its fields.
---

A scenario reads the fields of an [object](/objects/) and changes them with `state_ops` in its output. What starts it decides which object it gets.

| What starts the scenario | Trigger | Which object |
|---|---|---|
| a person, with a button on the object | `object` | the one on the screen |
| a message in a conversation about the object | `message` | the one of the conversation |
| an event or a call from another system | `event`, `call` | the one its key names |
| the good end of another scenario | `run` | the one with the same key |

## Add a button

This scenario reviews a postmortem when a person asks for it:

```yaml
spec:
  triggers:
    - {type: object, source: review}
  object:
    label: Review
    reads: [summary, causes]
    writes: [remarks]
    checks: checks.tmpl
```

| Field of `spec.object` | What |
|---|---|
| `label` | the button |
| `reads` | the fields the input carries. Empty means all |
| `writes` | the fields `state_ops` may change. Empty means none. An operation on another field sends the model back once |
| `checks` | a template in the folder of the scenario. Each line it writes is a reason not to start |

A template of checks sees the same as the [checks of a transition](/object-transitions/#hold-a-transition-back). While it writes something, the snapshot shows the lines under `problems` of the action, and a start gets 409 `not_ready`.

The button calls `POST /v1/objects/{id}/runs {"scenario", "rev"}`, for a person with a role on the object. The run goes like a turn of a conversation without the conversation, and its `run` events name the scenario.

The snapshot lists these scenarios under `actions`:

| Field | What |
|---|---|
| `ran` | the revision its last successful run left |
| `running` | a run is under way |
| `stale` | since that run a person or a conversation changed a field the scenario reads. A field it also writes does not count |

## Let an event change an object

With `spec.object` on a scenario of an event or a call, the key of the event names the object:

```yaml
spec:
  triggers:
    - {type: event, source: alerts}
  object: {reads: [summary], writes: [summary]}
```

`label` and `checks` are not for such a scenario: it has no button.

A hook or a call brings the key in the header `X-Charter-Object-Key`. An event source gives its own, the fingerprint of an alert for example. The core never takes the key from the body by itself.

- The first event with a key makes the object. Its title is the key, and it has no members.
- The next events find it. An archived object comes back.
- Each connection has its own object for a key.
- People see it if they see any object of the agent.

The input is the object and the body of the event. The `input_schema` of the scenario describes both:

```json
{"object": {"id": "...", "rev": 3, "state": {}}, "event": {"alert": "disk full"}}
```

What the scenario writes with `state_ops` is saved in shadow too, because the state belongs to the core and not to an outside system.

### Do the work in several steps

Say an agent reviews an issue now and writes its test cases a week later. Make them two scenarios that leave each other fields of one object, found by the key of the issue.

Do not use `spec.object.stages` for this. After the first stage the state is frozen, and the second scenario could write nothing.

### When an event is refused or ignored

| What you see | Why |
|---|---|
| the package does not load | a scenario with `spec.object` has a trigger of type `message` or `schedule`: they bring no key |
| 400, and no run of the batch starts | the key is missing, longer than 512 bytes or not UTF-8 |
| the same key and body start nothing again | a delivery is kept as long as the run of its object. Send a new `X-Charter-Delivery-Id` and set `on_repeat: update` |

## Talk about an object

A conversation needs a message source with `receiver: web` in the connection. It takes messages through the [API](/objects-api/) instead of a chat driver:

```yaml
spec:
  triggers:
    requests: {receiver: web}
```

Every conversation sees the whole state and what it lacks, and only its own history:

```json
{
  "conversation": "...",
  "message": {"text": "The disk was full"},
  "history": [],
  "object": {
    "id": "...", "title": "Outage of the shop", "stage": "draft", "rev": 3,
    "state": {"summary": "The shop was down"}, "missing": ["causes"]
  }
}
```

## Change the state

The model puts its changes into `state_ops` of the output:

```json
{
  "state_ops": [
    {"op": "set", "field": "summary", "value": "The shop was down for 20 minutes"},
    {"op": "clear", "field": "remarks"},
    {"op": "put", "field": "causes", "id": "c3", "value": {"text": "The disk was full"}},
    {"op": "remove", "field": "causes", "id": "c2"}
  ]
}
```

| Operation | What it does |
|---|---|
| `set`, `clear` | writes or empties a field |
| `put`, `remove` | writes or removes one item of a collection |
| `edit` | changes one place of a file, in a [draft of an agent](/agent-drafts/#how-the-model-changes-files) only |

An operation the schema does not allow makes the output invalid. The operations are saved when the output is checked, with the conversation and the run as their source.

If a person changed a field after the model read the state, the field stays as the person set it.

`agentctl eval` applies the `state_ops` of a case the same way, `x-charter-check` included.
