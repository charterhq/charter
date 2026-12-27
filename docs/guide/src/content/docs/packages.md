---
title: Agent packages
description: What is in the package of an agent, how to check and publish it, and which page answers your question.
---

An agent is a folder of files: who it is, what it does, what starts it and where it answers. You check the folder, publish it, and the core runs that version.

The smallest working package is [`examples/ticket-triage`](https://github.com/charterhq/charter/tree/main/examples/ticket-triage). It reads a support ticket and names the queue:

```text
ticket-triage/
  agent.yml                     the card: name, version, model, tools, limits
  persona.md                    who the agent is
  scenarios/classify/
    scenario.yml                what starts it, what it may use
    instructions.md             what the model has to do
    input.schema.json           what comes in
    output.schema.json          what has to come out
    checks.tmpl                 rules for the result
    response.md.tmpl            the message people read
    eval/cases/refund.yml       a test
  connections/support.yml       the events, channels and settings of one team
```

## What do you need?

| Task | Page |
|---|---|
| Give an agent facts, instructions and settings of a team | [Knowledge, skills and parameters](/knowledge/) <span id="parameters-and-knowledge"></span> |
| Refuse a wrong result before people see it | [Check a result](/check-results/) |
| Test an agent on cases before it goes live | [Test an agent](/evaluate/) <span id="evaluate-a-package"></span> |
| Say what a good run is and count such runs | [Results and ratings](/run-results/) |
| Start an agent by an event, a schedule, a call or another run | [Start an agent](/launches/) <span id="launches"></span> |
| Let a system send events to an agent | [Webhooks](/webhooks/) <span id="webhooks"></span><span id="before-the-first-publication"></span> |
| Talk to an agent in a chat or in the UI | [Conversations](/conversations/) <span id="conversations"></span><span id="talk-to-an-agent-in-the-ui"></span> |
| Let an agent read links people send and ask for keys | [Links and keys in a conversation](/conversation-tools/) <span id="ask-for-a-connection-in-the-conversation"></span> |
| Let an agent work on an object: a draft, a brief | [Objects](/objects/) |

## Validate a package

```sh
agentctl validate examples/ticket-triage
```

[`agentctl`](/operations/#agentctl) is one file from the release. This command needs no running core.

The format is ahead of the core, so some fields do nothing yet. `agentctl fields` prints what this core does with each one:

| Support | What it means |
|---|---|
| `executed` | the core does what the field says |
| `described` | the field is kept for people and review |
| `unenforced` | the format requires the field, the core does not enforce it yet. Validation warns |
| `unsupported` | validation fails when the field is set |

A package never passes with a field the core would silently ignore.

## Publish a package

```sh
export CHARTER_URL=https://charter.example.com CHARTER_TOKEN=...
agentctl publish ticket-triage --dry-run
agentctl publish ticket-triage
```

The dry run checks the package and fetches its [skills](/knowledge/#a-skill-from-a-git-repository), and stores nothing.

A new agent belongs to an owner. If you publish with a token of your account, that is you. A platform token has to name the owner: `agentctl publish <dir> --owner <account-id>`. The agent keeps its owner on every next version.

| Refusal | Why |
|---|---|
| `422 owner_required` | a platform token publishes a new agent without `--owner` |
| `409 name_taken` | the name belongs to an agent of another owner. This is checked before skills are fetched |
| `409 version_changed` | this version is published already with other content. Raise `metadata.version` |

## Keep the request next to the agent

Put a `brief.md` at the root of the package: the request in plain words and why the agent exists. It is not part of a version. It is neither published nor counted in the digest of the source, so you can edit it without a new version.
