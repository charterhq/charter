# How Charter runs agents

How Charter starts an agent and what it gives the agent. Anything a design needs that is not here is a gap (the `gaps` field), not a reason to refuse the agent or to bend it to what exists.

## How an agent starts

| id | What it is | When it fits |
|---|---|---|
| `event` | a system sends a webhook to Charter the moment something happens; the body stays as that system makes it, Charter takes the fields the agent needs out of it | the system where the event originates can send webhooks. The person connects it in this conversation once the package is built |
| `event:alertmanager` | an Alertmanager webhook, read by its format driver | Prometheus alerts |
| `message` | a person writes to the agent in a chat or in the Charter web UI; a thread is a conversation | an agent people talk to |
| `schedule` | Charter starts the agent by cron | digests, regular checks |
| `call` | another system or agent calls a scenario through the API and may wait for the answer | the agent is a step of someone else's process |
| `object` | a person starts a scenario over a business object Charter keeps: a review of a draft, say | work on a document or a request that lives longer than one conversation |

## What the agent can and cannot do

- An agent reads its input, its knowledge and, with `memory: object`, the state of its object; it answers where the launch came from.
- An action that changes another system goes through a tool and, unless the package says otherwise, waits for a person to approve it: the person sees the exact arguments and presses Approve or Reject.
- One run may make several changes, one after another in a fixed order. When one of them asks a person, it and everything after it wait for one answer, and the person may untick some. A change that fails does not stop the others, unless it is marked important or another stands on it. What is done is not undone.
- What a system answers to a change (the number of a new issue) cannot go into a later change yet: that is a gap.
- Answers can go to a shadow channel first: nothing is executed while the agent is checked on real traffic.
- A repeated event with the same input does not start a second run: Charter keys runs by the scenario and the input. A changed input (an edited ticket, a new message) is a new run.

## What this installation has

The catalog document lists what this installation has right now: the receivers of events, the model classes, the tools, the systems an agent can be connected to and the agents already working. Check every input, tool, system and model class against it; what it does not list is a gap.

## Model and data classes

- models: `fast` – classification and a short answer; `reasoning-light` – a decision with reasons, tools; `reasoning` – a hard analysis, a long context;
- data: `internal` – internal data; personal data and trade secrets need a decision of the installation – record them as a gap.
