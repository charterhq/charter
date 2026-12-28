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

### `lumen` – Lumen

- `lumen.list_metrics` – List the metrics of a service: reads
- `lumen.query_lines` – Find lines of logs: reads
- `lumen.read_metric` – Read a metric for a period: reads

### `gridbook` – Gridbook

- `gridbook.list_rows` – Rows of a table: reads

### `mailroom` – Mailroom

- `mailroom.find_letters` – Find letters: reads
- `mailroom.read_letter` – Read a letter with its text: reads

## Agents already working

none
