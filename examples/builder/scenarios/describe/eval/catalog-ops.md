# What this installation can run

Anything a design needs that is not here is a gap, not a reason to refuse the agent.

## How an agent starts

- `event` – receivers: raw
- `schedule`
- `message` – receivers: web
- `call`
- `object`

## Model and data classes

- models: fast, reasoning-light, reasoning
- data: public, internal, confidential, personal

## Tools

none

## Systems an agent can be connected to

Charter reaches these systems already. The owner of the agent connects one with a key of their own; then the agent calls its functions as `<system>.<function>`. A function listed here is not a gap: only a key is missing.

### `ops` – Ops

- `ops.get_state` – See how a service is: reads
  - `service` – the name of the service
- `ops.restart` – Restart a service: changes; waits for a person, or acts on its own when the owner says so in the card, and then only on what the event of the run is about
  - `service` – the name of the service
- `ops.rollback` – Put the version before back: changes; waits for a person, or acts on its own when the owner says so in the card, and then only on what the event of the run is about
  - `service` – the name of the service

### `chat` – Team chat

- `chat.post_message` – Write a message: changes; waits for a person, or acts on its own when the owner names who gets the message
  - `channel_id` – the channel
  - `text` – the text
