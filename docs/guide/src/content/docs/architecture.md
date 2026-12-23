---
title: Architecture
description: How the core, the drivers and the code are laid out.
---

Charter owns the contract and every run. Existing tools plug in as drivers behind its interfaces: an orchestrator for triggers, an LLM gateway for models, MCP servers for tools, Git as the source of truth, a chat for people, a store for the journal. Read this page before you change the code or write a driver.

## Layout

| Path | What |
|---|---|
| `cmd/agentd` | core service |
| `cmd/agentctl` | CLI |
| `cmd/charter-runner` | runner of package scripts |
| `internal/run` | run state machine (accept, filter, prepare, model, validate, check, approve, execute, respond, record) |
| `internal/pkg` | v1 package format: load, JSON Schema and semantic checks, compile for the engine |
| `internal/registry` | agents, immutable package versions, kill switch |
| `internal/api` | HTTP API `/v1`: team hooks, calls, launches (alertmanager, raw), approvals, kill switch, runs, agents |
| `internal/driver` | driver interfaces |
| `internal/scripts`, `internal/runner` | package scripts: the queue, the listener and the proxy of endpoints in the core; the sandbox and the socket of a call in the runner |
| `web/` | web UI (React, Vite); the build is embedded into agentd by `internal/webui` and served at `/ui/` |
| `drivers/` | driver implementations; `stub` for tests |
| `schemas/` | JSON Schemas of the v1 package format |
| `examples/` | example agent packages |
| `migrations/` | PostgreSQL schema |
| `deploy/` | compose, the image of the runner and the settings of ClickHouse |

## Drivers and the core

The core never names a tool. Packages name logical systems (`chat` in `spec.identities`), and the installation maps them to channel drivers. Tool formats stay in drivers:

- The webhook format of an event source is a format driver, like `alertmanager`. `raw` is built in.
- A press of a chat button comes to the channel driver under `/v1/drivers/<name>/` and reaches the core as a neutral decision.

The answers to a pressed button in Mattermost can be replaced:

| Variable | When people see it |
|---|---|
| `CHARTER_MM_APPROVED_TEXT` | the action was approved |
| `CHARTER_MM_REJECTED_TEXT` | the action was rejected |
| `CHARTER_MM_CLOSED_TEXT` | the request is already resolved or expired |
| `CHARTER_MM_CHANGED_TEXT` | the parameters changed after the draft was shown |
| `CHARTER_MM_SAME_APPROVER_TEXT` | the initiator tried to approve their own action |
| `CHARTER_MM_SUSPENDED_TEXT` | the agent is switched off |
| `CHARTER_MM_NOT_YOURS_TEXT` | the question can only be answered in Charter |
