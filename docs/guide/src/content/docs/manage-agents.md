---
title: Control agents
description: Pause or stop an agent, stop one run, turn an agent live and go back to an older version.
---

The **Agents** tab shows the agents you may control: an owner sees their own, an administrator every agent of the organization. The page of an agent, and the menu on a right click on its card, have the actions below. `agentctl` has most of them too.

```sh
agentctl pause ticket-triage "the queue is being moved"
agentctl resume ticket-triage "the queue is back"
```

## Pause or stop an agent

Give a reason of up to 500 characters. Add the name of a connection as the last argument to switch that connection only.

| | `agentctl pause` | `agentctl stop` |
|---|---|---|
| New events | end as `suspended` | end as `suspended` |
| Runs asking the model | go on | are cut: `cancelled`, with the reason |
| Begun runs in the queue | go on | end at the model, with no call |
| Open approvals | are still answered | are closed |
| Runs already acting | finish | finish |

- `agentctl resume` lifts either. A pause over a stop is refused with `409 stopped`: start the agent first.
- Only an administrator changes what an administrator paused or stopped. An owner gets `409 off_platform`.

## Stop one run

Use the Stop button of the run, or:

```sh
agentctl cancel <run-id> "old version"
```

The owner of the agent and administrators may do this. The run ends as `cancelled`, with who stopped it and why. The step at work is cut, an open approval is closed, and the place the run answers in gets a short notice. The same input then starts a new run.

A run in its action, its delivery or its record is not stopped: the answer is 409 `run_acting`. A run that has ended gives 409 `run_finished`.

## Turn an agent live

A connection works in shadow until it is turned live: it reads and answers aside, and changes nothing. The **Settings** tab of the agent turns it live and back, and changes the channel of its shadow.

Both are part of the package, so a change makes a new version. The tab first shows the lines that change, the number of the version and what starts to run. It saves after you confirm. Every other byte of the package stays, and `git_sha` of the version is `settings:<version it was made of>`.

### Who may turn it live

| Who | When |
|---|---|
| the owner | everything the agent does is allowed. The tab names what is missing and whom to ask |
| an administrator | at any time, without these checks |

For the owner, "allowed" means:

- functions with side effects have access;
- channels are granted or proved;
- an administrator has granted its chat accounts, chats and built-in actions.

To leave the decision to administrators only, send `PUT /v1/organization/settings` with `{"live_by": "admin"}`.

### Turn it off

This needs no permission and no new version first: the agent goes to shadow at once, and the version comes after. No publication turns the connection live again, only the owner or an administrator.

| What is going on | What happens |
|---|---|
| a run asks the model | it is cut: `cancelled` |
| an approval is open | it is closed |
| a run is about to change something | the call is refused |
| a run has not acted yet | it ends without an answer |
| a call has already gone to another system | it is not taken back |
| a run has acted | its answer still goes out |
| a run in shadow | it goes on |

### An agent published from a repository

If a version has a commit in `git_sha`, change the agent in its repository. The tab shows the file and the line. Turning the agent off works here all the same.

## Open an agent to colleagues

A new agent is seen by its owner and the administrators of the organization only. To let others use it, open the tab **Settings** of the agent and choose **Everyone in the organization**. Charter first shows what the agent reads and changes with your key, and what it does without asking.

| What | Colleagues |
|---|---|
| see the agent in the chat and have their own talks with it | yes, once the agent was turned live for the first time |
| see its settings, versions, journal, or change it | no |
| see the talks of others | no |

If the connection names `users` or `groups` at its [web source](/conversations/), only they come in.

**Only me** closes the agent at once. Colleagues still read their old talks and can reject an action that waits for them, but cannot write, start or approve anything. Runs that have begun go on: stop them with **Stop**.

This is not in the package and makes no version. A transfer keeps it, so the new owner sees a warning beside the keys of an open agent. Channels of the chat are not affected.

## Prove a channel

The owner can let an agent in shadow answer in a channel without asking an administrator. In **Settings** choose the channel: the common bot of the installation sends a code there, and you enter it.

A connection without a grant answers in a proved shadow channel. It writes as the common bot, never as an account of the agent. When the agent goes to another owner, its proved channels are forgotten.

## Go back to an older version

Apply or publish the older version again: it becomes current. There is one exception. If the current version was made in **Settings**, it stays, and the core says so in a warning. Applying the same version again changes no mode.

## When an event comes twice

| What the source sends | What the core does |
|---|---|
| the same `X-Charter-Delivery-Id` | starts no new run |
| the same body with the same `X-Charter-Object-Key` | a second run ends as `skipped` |
| the same `X-Charter-Object-Key`, a body that differs | starts a new run, whatever became of the last one |

So a button that may be pressed twice needs a field in the body that changes with each press, such as a press id.

Repeats are told apart per connection: one event in two connections of an agent runs in each. The caller learns the run of a repeated delivery only if they may see that run. After the run is deleted or cancelled, the same delivery starts a new one.

The requests behind this page are in [Agents API](/agents-api/).
