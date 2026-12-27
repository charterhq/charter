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

### `chat` – Team chat

- `chat.post_message` – Write a message: changes; waits for a person, or acts on its own to one recipient the owner names in the card
  - `channel` – the channel or the person
  - `text` – the text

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
- `tracker.create_issue` – Create an issue: changes; always waits for a person
  - `project` – the key of the project
  - `summary` – the title
  - `description` – the text
  - gives a step after it: `key`, `url`; `key` is the id of what it creates
- `tracker.delete_issue` – Delete an issue: closed in this installation: only people delete issues
- `tracker.get_issue` – Read an issue: reads
- `tracker.search_issues` – Search issues: reads

## Agents already working

none
