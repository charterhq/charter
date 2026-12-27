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

### `docsy` – Docsy

- `docsy.get_page` – Read a page: reads

### `tracker` – Tracker

- `tracker.add_comment` – Comment an issue: changes; waits for a person, or acts on its own when the owner says so in the card, and then only on what the event of the run is about
  - `body` – the text
  - `issue_key` – the key of the issue
- `tracker.assign_issue` – Assign an issue: changes; waits for a person, or acts on its own when the owner says so in the card, and then only on what the event of the run is about
  - `assignee` – the login of the person
  - `issue_key` – the key of the issue
- `tracker.close_issue` – Close an issue: changes; always waits for a person
- `tracker.delete_issue` – Delete an issue: closed in this installation: only people delete issues
- `tracker.get_issue` – Read an issue: reads
- `tracker.search_issues` – Search issues: reads

## Systems that are not here

An agent may read and change a system by the requests its package describes, when the system takes a key. Each change there waits for a person, always.

This installation runs code a model wrote.

## Agents already working

none
