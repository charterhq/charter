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

A run has a limit of model calls, `budgets.max_steps`, and may have one of tool calls, `budgets.max_tool_calls`. When either is reached, the core tells the model that it can call nothing more and asks for an answer from what it has, with a word on what was not read. The journal of the run then has the event `run.tools_ended`.

<span id="package-scripts"></span>

Code in a package follows the same rule: a script runs in a sandbox and reaches a system only through the core. See [Package scripts](/scripts/).
