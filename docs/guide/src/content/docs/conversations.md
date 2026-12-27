---
title: Conversations
description: Talk to an agent in the UI or in Mattermost, decide who may, and let it act after a person agrees.
---

People can write to an agent and get answers in the same place: in the chat of the UI or in Mattermost. Each message is a run like any other, with the same journal and the same rights.

## Let people talk to an agent

Give a scenario a trigger of type `message` in `scenario.yml`:

```yaml
spec:
  triggers:
    - {type: message, source: chat}
```

Bind the source in the connection. For the chat of the UI:

```yaml
spec:
  triggers:
    chat: {receiver: web, groups: [support]}
```

For Mattermost leave `receiver` out:

```yaml
spec:
  triggers:
    chat: {users: [jane.doe], channels: [<channel-id>]}
```

| Field | Who or where |
|---|---|
| `users` | names of people who may talk to the agent |
| `groups` | OIDC groups of people, only with `receiver: web` |
| `channels` | IDs of the channels this connection serves. Without it, every channel the bot is in |

In a channel of the chat, everybody may when neither `users` nor `groups` is there. Others get `403`, and the driver of the channel tells them.

In the UI only the owner of the agent and the administrators may, until the agent is [opened to others](/manage-agents/#open-an-agent-to-colleagues). `users` and `groups` then say who of them.

## What the agent gets

The core keeps the conversation in `conversation_messages` and answers its messages in order. With `memory: thread` in `agent.yml` the input has the earlier turns:

```json
{"conversation": "...", "message": {"author": "...", "text": "..."}, "history": [{"role": "user|agent", "author": "...", "text": "...", "at": "..."}]}
```

`input_schema` of the scenario has to accept this: `{"type": "object", "required": ["message"]}` is enough. A package whose schema asks for a field of its own, or allows no other fields, does not load: its agent would refuse every message.

The history is the whole conversation while it fits: a third of the context window of the model, at most 40,000 tokens. Name the window in [`CHARTER_MODEL_WINDOWS`](/model-provider/), without it the limit is 16,000 tokens. The core estimates tokens by the text.

- When the conversation takes 80% of the limit, the core folds its oldest messages into notes after an answer: what the person wants, what was agreed, names and numbers. The newest quarter stays word for word. The messages themselves are not changed.
- The input then has `"earlier": {"summary": {...}, "until": "...", "missing": false}`, and the core tells the model what it is. Your `input_schema` need not name this field.
- `"missing": true` means that some earlier messages are neither in `history` nor in the notes yet. The model is told not to guess what was said there.
- The model of the scenario writes the notes. The call is a step of the run that answered last and counts in its cost. When it fails, the conversation goes on and the next answer tries again.
- The notes are deleted with the messages.
- In the UI a small meter by the prompt box shows from 70% how full the memory is. After the first notes a line in the thread marks what the agent remembers in brief, and opens them. The same is at `GET /v1/conversations/{id}/memory`, and for a conversation about an object at `GET /v1/objects/{id}/conversations/{cid}/memory`.
- A very long message does not push the others out: its beginning and end stay, with a note of how much is left out.

## In the UI

A person sees the agent in the chat when it is [open to them](/manage-agents/#open-an-agent-to-colleagues) and one of its connections with a source `receiver: web` was turned live at least once. The agent needs no channel.

- The talk goes on the version the connection runs on, by its grant: live, or in shadow. In shadow the agent answers and does nothing.
- The owner of the agent and an administrator may always talk to it, in the mode of the connection. Where it has no web source, the talk is in shadow.
- An agent with `memory: object` is talked to about its objects, on [their screen](/objects/).
- What the agent answers and asks stays in the talk. Nothing goes to `channels.reply`, and a channel driver cannot continue a talk by its ID.

### Who sees what was said

What was said belongs to the person. The owner of the agent sees the run, its steps, time and cost, but not the texts, the errors and the bodies (`403 content_closed`). An administrator may read a talk, and each read is `conversation.read` in the audit log.

A talk nobody speaks in for 180 days loses its messages.

## In Mattermost

The driver listens as the bot of each agent. It needs two things:

1. the bot in `spec.identities` of `agent.yml`, with the system `chat`. The installation may call it otherwise in `CHARTER_MM_SYSTEM`;
2. the token of the bot in `CHARTER_MM_BOTS`, as `account:token`.

A post reaches the agent when it names the bot as `@name` or comes in a direct message. `@channel` and `@here` do not count. The agent answers as its own bot.

| Where | What is one conversation |
|---|---|
| a channel | a thread |
| direct messages | the whole channel. A thread there only says where the answer goes |

The driver keeps a websocket for each bot. It pings every 30 seconds and connects again when a pong is late.

## In another chat

The core knows no chat: a driver maps threads to IDs of conversations. To connect a chat of your own, send each message to `POST /v1/conversations/{agent}/{connection}/{source}`:

```json
{"conversation": "thread-17", "message_id": "m-1", "author": "jane.doe", "text": "Where is ticket T-1?", "reply": {"system": "chat", "channel": "<channel-id>", "thread": "thread-17"}}
```

To try it from a shell:

```sh
agentctl say ticket-helper support chat thread-17 "Where is ticket T-1?"
```

## Act after a person agrees

A scenario may [change other systems](/actions/) with what the agent proposes. A turn whose output leaves out every step is an answer. A turn with a step that needs a person shows the answer with the buttons Approve and Reject, bound to the fingerprint of the draft. A newer message in the conversation replaces a draft that waits.

After the decision the block `done` or `rejected` of the response template tells how it ended. With one step it has `.action.input`, `.action.result` and `.action.by`, with several [`.steps`](/actions/#write-the-answer).

In a talk in the UI the person of the talk answers the approval as an owner would. The owner of the agent and the platform team may answer it too. `distinct_approver` still holds.

## Cut a long answer

The response template cuts an answer into messages with `{{ thread }}`:

```text
**{{ .output.category }}** → queue `{{ .output.queue }}`
{{ thread }}{{ .output.reason }}
```

The text before the first call is the main message. Each next piece is a message in its thread. The main message goes to the thread of the launch, or else to the root of the channel, and the pieces follow in order.

- An answer has at most 50 messages: the main one, 48 pieces and one that says how many did not go out.
- Each message the channel took is remembered at once. A repeated delivery posts only the rest, under the same main message.
- The blocks `done` and `rejected` are cut the same way.
- In a conversation about an object the pieces stay one message, joined with an empty line.

A message the channel refuses fails the run at once, without repeats. That is a 4xx other than 408 and 429: the text is too long, or the root is gone.

## API for talks

| Request | What |
|---|---|
| `POST /v1/agents/{agent}/conversations` | starts a talk with its first message, `{"message_id", "text"}`. The same `message_id` gives the same talk |
| `GET /v1/conversations/{id}` | the talk with its open approvals |
| `PATCH /v1/conversations/{id}` | renames or archives it |
| `GET …/messages`, `POST …/messages` | read and continue it |
| `GET …/events?after=` | streams it, as the events of an object |
| `POST …/stop` | cuts the answer under way |
| `PUT …/messages/{seq}/rating` | rates an answer |

| Refusal | Why |
|---|---|
| `409 agent_held` | the agent is paused or stopped |
| `409 no_talk` | nothing in the agent starts by a message here |
| `404` | the person is not let in |
