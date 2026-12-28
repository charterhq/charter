---
title: Links and keys in a conversation
description: Let an agent read pages people send, and ask for a webhook, an access or a system with a card.
---

An agent that talks about an [object](/objects/), like the builder, may need a page the person has or a key only the person can give. Two built-in tools do this. The key goes from a form to the core, and the model never sees it.

Declare them in the scenario of the conversation:

```yaml
spec:
  tools: ["@links", "@connect"]
```

| Built-in | The model gets | What it does |
|---|---|---|
| `@links` | `charter.read_link` | reads addresses the person sent |
| `@connect` | `charter.request_connection` | asks for a connection with a card and tells its state |

## Read links people send

`charter.read_link` takes up to ten addresses the person sent and reads them with a key of that person: the only one they have for the system, or the one they chose for links in **Settings → Integrations**. With no key, or with several and none chosen, a card asks for it. The [integrations file](/integrations-file/#links-people-send) says which agents may have the tool and which addresses it knows. Any other agent is refused at the publication.

- The text is kept as a file of the conversation. Everyone who sees the conversation sees it, and it goes when the message goes.
- Journals keep only the address, the title and the version.
- The input lists what was read in `object.links`.
- A `put` with `from` takes such a file into the knowledge word for word. Its first line has the address, the version and the date.

### Links in an evaluation

A case gives the answers itself, in `links`:

```yaml
links:
  - {url: "https://wiki.example.com/pages/42", state: read, title: "Refund rules", version: "3", text: "A refund takes 5 days."}
  - {url: "https://git.example.com/support/docs", state: list, items: [rules.md], item_url: "https://git.example.com/support/docs/{item}"}
```

A page has a `text`. A folder has `items` and `item_url`. The states a case may name:

| | States |
|---|---|
| Something was read | `read`, `partial`, `list` |
| Nothing was read | `no_key`, `refused`, `not_opened`, `unsupported`, `not_given`, `not_text`, `no_person` |

## Ask for a key or a webhook

`charter.request_connection` puts a card with the form of the core into the thread:

| Arguments | What happens |
|---|---|
| `kind: webhook` and `name` | a card for a [webhook](/webhooks/). `name` is `<connection>/<source>` |
| `kind: access` and `name` | a card for the access to an [integration](/integrations/) the package declares |
| `kind: system`, `name` and `functions` | a card for a [system](#ask-for-a-system-of-the-installation) of the installation |
| none | no card: the model gets the states of all connections |

The model learns only the state and how the last events were read. When the card of a system asks its owner for a key, the model is also told which keys they have for it: the name, the account, whether the key works and up to five agents with it, never the key itself. So it can say which one fits; the owner chooses in the card. With `sign_in: true` the owner [signs in](/connect-system/#sign-in-instead-of-a-key) on the page of the service, and there is no key to look for. What waits for the owner is also in its input, as `object.connections`: `[{kind, name, state}]`.

When a person has connected the last system and access one answer asked for, the agent gets its turn by itself, on behalf of that person. Its message is `[Charter: connected: tracker, chat. …]`, with the words for the model to go on, and a part `{type: data, name: connected}`, once for an answer. Nothing begins when:

- the person has already written the next message
- the draft is being prepared
- the draft or the conversation is archived
- a token made the connection

An event of a webhook does not wake the agent: another system sends it.

- An agent that works on an object with a draft asks for the connections of the draft. Any other agent asks for its own.
- While the draft of a published agent does not load, the model gets the connections of the published version, and `draft` in the answer says what is wrong. The card replaces the key of the published agent.
- When the person who writes owns the connection, the model also gets the latest event with its long values cut. That read is in the audit log.
- A key pasted into the conversation of such an agent is hidden from the model.

In an evaluation the tool answers with `connect` of the case:

```yaml
connect: {kind: webhook, name: support/tickets, state: ok, events: [{outcome: trial}]}
checks:
  - {called: charter.request_connection}
```

## Ask for a system of the installation

A [system](/integrations-file/#systems) need not be in the draft to be asked for. The model names it and the functions the work needs:

```json
{"kind": "system", "name": "tracker", "scenario": "answer", "functions": [
  {"name": "get_issue"},
  {"name": "assign_issue", "mode": "approval", "when": "The queue of the ticket is known"}
]}
```

`scenario` is needed when the agent has several. `mode` is a wish: only the owner chooses it.

1. The owner of the draft gets the card at once.
2. They enter the key, say when the agent makes the change and whether it asks each time, and agree.
3. For the draft of a published agent the core writes the system, the functions, the actions and the schemas of their arguments into the files.

The files change together with the agreement or not at all, and the rest of each file stays as it is.

For an agent that has no package yet, the core keeps the key and the agreement.

A new change goes last among the [actions](/actions/) of the scenario.

Such a scenario cannot write systems of the installation into the files of a published agent itself. Its `state_ops` are refused with the way to ask.

## When the changes of an answer stay wrong

If the changes of an answer are still wrong after its corrections, the conversation gets the words of the answer without them. A note says that nothing was saved.
