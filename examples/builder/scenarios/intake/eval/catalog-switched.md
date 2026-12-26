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
- `tracker.delete_issue` – Delete an issue: closed in this installation: only people delete issues
- `tracker.get_issue` – Read an issue: reads
- `tracker.search_issues` – Search issues: reads

Switched off, so no agent of this person may call these now. When a design needs one, say that it is off, who turns it on and where; until then do not count on it.

- `tracker.assign_issue` – the person you talk with switched this off themselves, for all their agents. They turn it on themselves: Settings, Integrations, Tracker
- `tracker.add_watcher` – new in the system, and off until the person you talk with turns it on themselves: Settings, Integrations, Tracker
- `tracker.close_issue` – an administrator of the organization closed this; only they open it: Settings, Integrations, Tracker

## Agents already working

none
