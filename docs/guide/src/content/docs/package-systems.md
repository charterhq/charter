---
title: A system the package describes
description: Let an agent read and change a system the installation does not know, without code.
---

Describe a system the installation does not know by its requests. The core sends them itself, and no code runs: no [runners](/scripts/#start-a-runner) are needed. An [integration of an owner](/integrations/) reads by scripts instead: take it for what requests cannot do, like a list of many pages.

## Describe the system

Put it into `systems/<name>.yml`:

- a title;
- how a person signs in;
- the call that proves a key;
- the functions with their requests.

The form is that of [a system without `mcp`](/integrations-file/#connectors). In `agent.yml` and in the scenarios the functions are `<name>.<function>`.

For example, a CRM whose agent reads deals:

```yaml
title: CRM
auth:
  hint: Settings, API keys
  fields: [{name: key, secret: true}]
  headers: [{name: Authorization, value: "Bearer {key}"}]
check: {function: me, expect: "$.id"}
functions:
  me: {title: Whose key it is, effect: read, input_schema: {type: object, properties: {}}, request: {method: GET, path: /api/v2/me}}
  list_deals:
    title: The latest deals
    effect: read
    description: "The latest deals. The first page only: not all of them."
    input_schema: {type: object, properties: {}}
    request: {method: GET, path: /api/v2/deals, query: {limit: "50"}}
    answer:
      deals:
        path: "$.items[*]"
        fields: {id: {path: "$.id"}, amount: {path: "$.amount"}}
```

## Say what the agent gets

| In `answer` | The agent gets |
|---|---|
| `{path: "$.name"}` | one value; nothing when it is `null` |
| `{path: "$.tags[*]", list: true}` | a list of values |
| `{path: "$.items[*]", fields: {…}}` | a record for each item. The paths of `fields` start at the item, and its values stay together |

Take `fields` for several values of the same items. Two lists side by side come apart when an item has no value, and the check of the package warns of them.

In a record `null` stays `null`. When the system stops giving a field or the whole list, the answer says so, and the agent does not take it for empty:

```json
{"deals": [{"id": "D-1"}], "_charter": {"absent": ["deals.amount"]}}
```

`ambiguous` beside it names a field whose path found several values.

## Say how to try it

`canaries` are the reads Charter tries the system with. They only read, five at most.

```yaml
canaries:
  - {function: list_deals, sample: true}
  - {function: get_deal, from: {id: {function: list_deals, path: "$.deals[0].id"}}}
```

- `args` are the arguments of the call.
- `from` takes an argument from the answer of another canary: the id of a record nobody knows beforehand.
- `sample: true` shows the first records to the person who publishes. At least one canary needs it.

When the owner of a draft allows the reading, Charter tries the canaries at once and says in the same window what came of it: a field the system does not give, a request it does not take. **Fix** lets the agent that wrote the draft mend the description and puts the draft together again. The try needs no [runners](/scripts/#start-a-runner).

A draft whose scenarios read such a system is published from a conversation only with a working key:

| Code | What to do |
|---|---|
| `no_canary` | add `canaries` |
| `access_missing` | the owner connects the system with a key |
| `needs_consent` | the owner allows what the version reads |
| `trial_failed` | a canary did not answer, or a whole list is gone. `problems` names it |

A field that is missing does not stop the publication, since many systems leave out what is empty: the confirmation names it. A package applied from git is not tried.

## What does not fit

- A list of several pages: the core sends one request.
- A key in the query or in the path.
- An answer that is not JSON.

## Connect it

The owner connects the system in the same card as any other, with its address. The card shows the request of each function and the names of what the agent gets. The [installation settings](/integrations/#installation-settings) decide what is possible:

| Setting | What it opens |
|---|---|
| `owners.enabled: true` | reading |
| `owners.changes: true` | changes too |

The address follows `hosts`, `private_networks`, `ports` and `allow_http` of `owners`.

## What waits for the owner

- Each change waits for the owner. A mark of the package that a change is easily put back counts for nothing.
- If the next version has another request under the same name, it waits for a new word of the owner. Other fields of the answer do not; the first `fields` of a function do, once.

A name the installation already uses is refused at the publication.
