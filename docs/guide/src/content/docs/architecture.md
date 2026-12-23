---
title: Architecture
description: How the core, the drivers and the code are laid out.
---

Charter owns the contract and every run. Existing tools plug in as drivers behind Charter interfaces: an orchestrator for triggers, an LLM gateway for models, MCP servers for tools, Git as the source of truth, a chat for people, a store for the journal.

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
| `deploy/` | compose, systemd and the image of the runner |

## Drivers and the core

The core never names a tool. Packages name logical systems (`chat` in `spec.identities`), the installation maps them to channel drivers, and tool formats stay in drivers: a webhook format of an event source is a format driver (`alertmanager`; `raw` is built in), chat button presses come to the channel driver under `/v1/drivers/<name>/` and reach the core as a neutral decision. The Mattermost texts for a pressed button are `CHARTER_MM_APPROVED_TEXT`, `CHARTER_MM_REJECTED_TEXT`, `CHARTER_MM_CLOSED_TEXT`, `CHARTER_MM_CHANGED_TEXT`, `CHARTER_MM_SAME_APPROVER_TEXT`, `CHARTER_MM_SUSPENDED_TEXT`, `CHARTER_MM_NOT_YOURS_TEXT`.
