---
title: Webhooks
description: Let a system send events to an agent, choose what the agent takes from them, and see what came.
---

A webhook is an address of one agent that a system calls when something happens. The system needs no token of the installation. The owner of the agent or an administrator issues a key that opens this webhook and nothing else.

## Set up a webhook

1. Declare the source in the connection. A source with `receiver: raw`, or without a receiver, takes webhooks:

   ```yaml
   spec:
     triggers:
       tickets: {receiver: raw}
   ```

2. Issue a key, here with `CHARTER_TOKEN` of the owner:

   ```sh
   curl -X PUT "$CHARTER_URL/v1/agents/ticket-triage/webhooks/support/tickets/key" \
     -H "Authorization: Bearer $CHARTER_TOKEN" \
     -d '{"mode": "header", "replaces": null}'
   ```

3. Put the address and the key from the answer into the system. The key is shown once.

The address is `POST /v1/webhooks/{id}`. It stays when the agent gets a new version or a new owner.

## Choose how the system proves itself

| Mode | What the system sends |
|---|---|
| `header` | the key in any header: as it is, as `Bearer <key>` or as the password of basic auth |
| `signature` | HMAC-SHA256 of the body: `X-Hub-Signature` (or `-256`) with `sha256=<hex>`, or the headers of Standard Webhooks. Needs `CHARTER_SECRETS_KEY` |
| `url` | the key in the address, `POST /v1/webhooks/{id}/{key}` |

:::caution
Take `url` only for a system that can do neither of the others. A proxy in front of the core writes such an address to its log.
:::

## Choose what the agent takes

Systems send bodies of their own shape. `event` says which events the agent wants and what it takes from them:

```yaml
triggers:
  tickets:
    receiver: raw
    event:
      when:
        - all: [{path: $.kind, in: [ticket_created]}]
        - all:
            - {path: $.kind, in: [ticket_updated]}
            - {path: "$.changes[?@.field == 'status']", exists: true}
      input:
        key: {path: $.ticket.key}
        status: {path: $.ticket.status.name}
        assignee: {path: $.ticket.assignee.name, optional: true}
        labels: {path: "$.ticket.labels[*].title", list: true, optional: true}
      object_key: [{path: $.ticket.key}]
      delivery_id: [{header: X-Delivery-Id}]
```

| Field | What |
|---|---|
| `when` | an event is taken when every condition of any one group holds. Without `when` every event is taken |
| `input` | the input of the run. It is checked against `input_schema` of every scenario the source starts |
| `object_key` | what the event is about |
| `delivery_id` | the same for a repeated delivery, so a repeat starts nothing |

- Conditions are `in`, `not_in` and `exists`.
- A path gives one value, or many with `list: true`. `null` and an empty string count as no value.
- When an agent writes the map in a [conversation](/conversation-tools/), the core looks the paths up in the last 5 events of the source. A path that is in none of them goes back to the model with the place where the field really is. This is done only for the owner, and names of fields are all it tells.
- The parts of `object_key` and `delivery_id` are joined with `/`.
- Paths are JSONPath (RFC 9535) up to 256 characters. They have no `..`, no filter inside a filter, no `$` inside a filter and no lists of selectors.

Without `event` the body is the input. The key of the object and the delivery then come from the headers `X-Charter-Object-Key` and `X-Charter-Delivery-Id`.

## What the system gets back

Until the key is proven the answer is `404`, whatever is wrong. After that it is `200` with the `outcome`, because many systems turn a webhook off after a few errors:

| `outcome` | What happened |
|---|---|
| `accepted` | runs start, one for each scenario of the source |
| `duplicate` | this delivery was accepted before |
| `filtered` | no group of `when` holds |
| `rejected` | the event was not understood, see `reason` |
| `held` | the event was understood and nothing starts now, see `reason` |

| `reason` | What it means |
|---|---|
| `not_json` | the body is not JSON |
| `missing_field` | a path that is not optional gave no value |
| `input_schema` | the input does not fit the schema of the scenario |
| `unused` | the version that works has no such source |
| `paused`, `stopped` | the agent or the connection is paused or stopped |
| `organization` | the organization is held |
| `entitlement` | the installation does not let the organization start it |
| `limit` | more than 60 runs a minute, or more than 20 tries a day for a [draft](#try-events-before-the-first-publication) |
| `loop` | the agent seems to cause its own events |

Three answers after the key are errors:

| Status | Why |
|---|---|
| `413` | the body is over 1 MiB. In the mode `signature` such a body gets `404` |
| `429` | more than 600 events a minute |
| `503` | the core could not write the event: send it again |

### Loops

An agent that changes a ticket may get an event about its own change. The core holds an event with `loop` after ten in a row about one object, each within 2 minutes after the agent changed something for it. It sees this only when the event has an `object_key`.

## Where the answer goes

A run of a webhook without a place to answer in writes to no channel. Its answer stays in the run, and an approval waits in the UI.

The same input for the same object starts a new run, unlike `/v1/hooks`. Only `delivery_id` tells a repeat.

## Try events before the first publication

A draft of an agent has webhooks too, for the event sources its package declares. An event is tried on the draft as in an [evaluation](/evaluate/): only functions that read are there, so nothing changes outside.

| `outcome` | What happened |
|---|---|
| `trial` | the event was tried on the draft |
| `sample` | the draft makes no package yet. The event is kept, and you can run it again later |

- A webhook of a draft tries 20 events a day. Those a person runs again are not counted.
- The trials read with the accesses of the creator of the draft, so only the creator sees their results.
- When the creator has proved the shadow channel of the connection (`POST /v1/agents/{name}/channels?object=<id>`), each result is posted there.
- A publication hands the webhooks and the channels to the agent. The addresses and the keys stay.
- A draft put into the archive loses its keys.

## API

These requests are for the owner and administrators. They start with `/v1/agents/{name}/webhooks`. For a draft add `?object=<id>`.

| Request | What |
|---|---|
| `GET` | the webhooks with their state |
| `PUT .../{connection}/{source}/key` | issues a key and shows it once. The old one stops working at once |
| `DELETE .../{connection}/{source}/key` | revokes the key |
| `GET .../{connection}/{source}/events` | what came |
| `GET .../events/{id}` | one event with its body |
| `POST .../events/{id}/replay` | runs the event again with the version that works now. Takes `{"request_id"}` |
| `DELETE .../{connection}/{source}/events` | deletes the bodies |

The body of `PUT` is `{"mode", "replaces", "secret"}`:

| Field | What |
|---|---|
| `mode` | `header`, `signature` or `url` |
| `replaces` | `set_at` of the key you saw, or `null` when there was none. If the key has changed since, the answer is `409 stale` |
| `secret` | only for `signature`, when the other system made the secret |

| State of a webhook | What it means |
|---|---|
| `no_key` | nobody issued a key |
| `waiting` | there is a key and no event yet |
| `ok` | the last event the agent wanted was understood |
| `rejected` | that event was not understood |
| `held` | it was understood and started nothing |
| `unused` | the version that works takes no such events |

## How long events are kept

Events are kept for 14 days, or for `CHARTER_JOURNAL_BODY_RETENTION_DAYS` if that is less. A webhook keeps the bodies of its last 50 events, each up to 256 KiB. The key is cut out of what is kept.
