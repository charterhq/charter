---
title: A system the package describes
description: Let an agent change something in a system the installation does not know.
---

An [integration of an owner](/integrations/) only reads, by scripts. To change something in a system the installation does not know, describe the system by requests in the package. The core sends them itself, and no code runs.

## Describe the system

Put it into `systems/<name>.yml`:

- a title;
- how a person signs in;
- the call that proves a key;
- the functions with their requests.

The form is that of [a system without `mcp`](/integrations-file/#connectors). In `agent.yml` and in the scenarios the functions are `<name>.<function>`.

## Connect it

The owner connects the system in the same card as any other, with its address. The [installation settings](/integrations/#installation-settings) decide what is possible:

| Setting | What it opens |
|---|---|
| `owners.enabled: true` | reading |
| `owners.changes: true` | changes too |

The address follows `hosts`, `private_networks`, `ports` and `allow_http` of `owners`.

## What waits for the owner

- Each change waits for the owner. A mark of the package that a change is easily put back counts for nothing.
- If the next version has another request under the same name, it waits for a new word of the owner.

A name the installation already uses is refused at the publication.
