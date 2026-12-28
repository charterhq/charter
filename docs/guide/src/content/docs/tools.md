---
title: Tools and systems
description: How agents reach your systems, and which page answers your question.
---

<span id="tools-and-secrets"></span>

An agent works with other systems through functions: read an issue, assign it, look up a page. The installation decides which functions exist, and the core checks every call before it goes out.

## What do you need?

| Task | Page |
|---|---|
| Let an agent read or change something in Jira, a wiki or your own service | [Connect a system](/connect-system/) |
| Decide what an agent does alone and what it asks about | [What an agent may do](/agent-rights/) |
| Keep keys in the environment, in files, in Vault or in Charter | [Secrets](/secrets/) |
| Run code from a package: count, parse, read a system | [Package scripts](/scripts/) |
| Look up a field, a command or an address of the API | [The integrations file](/integrations-file/) |

A package may also bring its own integration, with functions a model wrote. That is described in [Integrations an owner connects](/integrations/).

## Two ways to give access

| | A key of the installation | A key of the owner |
|---|---|---|
| Who gives the key | the platform team, in the integrations file | the owner of the agent, in Charter |
| Whose rights the agent has | those of the shared key | those of that person |
| Who allows changes | the `access` rules of the file | the owner, in a card |
| Where it is set up | `mcp_servers` and `access` | `systems` |

Take the first for services every agent may read. Take the second when the agent should have the rights of one person and no more.

## What happens on a call

1. The model or an action of a scenario asks for a function.
2. The core checks that the agent may use it.
3. The core adds the key and sends the request. The model never gets the key.
4. The answer goes back to the agent, and refusals and failures go to the journal as `tool.*`.

A run has a limit of model calls, `budgets.max_steps`, one of [tokens](#the-token-limit), and may have one of tool calls, `budgets.max_tool_calls`. When one is reached, the core tells the model that it can call nothing more and asks for an answer from what it has, with a word on what was not read. The journal of the run then has the event `run.tools_ended`.

### The token limit

`budgets.max_tokens_per_run` counts all a run takes: the input of every call of the model, cached or not, its output and its repeated attempts. In a conversation each answer is a run of its own. The installation may set a lower limit for every agent with [`CHARTER_RUN_TOKENS_MAX`](/settings/).

Everything a model has read is sent again with each next call. So the core looks ahead before every call:

- a reading is offered while there is room for it and for the answer after it;
- with less than that, the model is asked for the answer at once;
- when even the answer does not fit, the run ends as `budget_exceeded`. Nothing is changed in any system, the place the run answers in is told why, and the event `run.budget` says whose limit it was, how much was spent and what was read last.

The size of the next call is an estimate, so a run may go over by the output of one call and a few percent. An agent that stops this way mostly reads too much: put the condition into the request, or let the core [read before the model](/gather/). Raise the limit when the work needs it.

<span id="package-scripts"></span>

Code in a package follows the same rule: a script runs in a sandbox and reaches a system only through the core. See [Package scripts](/scripts/).
