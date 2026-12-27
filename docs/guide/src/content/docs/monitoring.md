---
title: Monitoring
description: Collect the numbers of the cores with Prometheus, and learn of a failure before people do.
---

A core tells its numbers in the format of Prometheus when you give it an address for them:

```sh
CHARTER_METRICS_LISTEN=:9090   # GET /metrics; empty – nothing is told
```

The address has no password, so do not publish the port: only your monitoring system has to reach it. The API does not serve these numbers. They have no texts, no names of people and no keys. No label names an agent, an organization or a run, so the number of series does not grow with them.

Scrape every core, not the proxy in front of them.

## Numbers of one core

Add these up over the cores.

| Metric | What |
|---|---|
| `charter_core_ready` | 1 while the core takes work, 0 while it starts and once it is told to stop |
| `charter_steps_running`, `charter_steps_limit` | the work it does now, and the most it does at once: [`CHARTER_WORKERS`](/settings/#steps-at-once) |
| `charter_runs_started_total`, `charter_runs_finished_total` | runs it began and ended, the ended ones by `status` |
| `charter_run_changes_total` | the [changes](/actions/) its ended runs had to make, by `state`: `done`, `refused`, `unknown`, `rejected`, `declined`, `skipped`, `not_run` |
| `charter_run_duration_seconds` | how long runs take without the wait for people, by `status` |
| `charter_model_calls_total` | calls of models in runs, by `class` and `result`: `ok`, `rate_limited`, `timeout`, `rejected`, `cancelled`, `error` |
| `charter_model_call_duration_seconds` | how long they take, by `class` |
| `charter_takeovers_total` | jobs it took over from [lost cores](/updates/#when-a-core-is-lost) |
| `charter_database_up` | 1 while it reaches the database |
| `charter_database_connections_in_use`, `charter_database_connections_limit` | its main pool of connections |
| `charter_journal_ship_errors_total` | failed attempts to send the journal to ClickHouse |

`class` is a class of `CHARTER_MODEL_CLASSES`; any other is `other`. There are also the usual numbers of the process: memory, processor, open files.

## Numbers of the installation

Every core tells the same, so take `max` over them and not `sum`. A core reads them from the database every 15 seconds, however often you scrape it. Without the database they disappear after a minute.

| Metric | What |
|---|---|
| `charter_installation_queue_jobs`, `charter_installation_queue_oldest_seconds` | the jobs that wait for a free place and the age of the oldest, by `kind`: `step`, `other` |
| `charter_installation_cores` | cores by `state`: `running`, `draining`, `lost`. A lost one is counted for a day |
| `charter_installation_runners` | connected runners of [scripts](/scripts/), by `pool` |
| `charter_installation_script_queue_oldest_seconds` | how long the oldest call of a script waits for a runner |
| `charter_installation_journal_lag_seconds` | the age of the oldest finished run ClickHouse does not have. Only with ClickHouse |

## Alerts

`deploy/prometheus/charter.rules.yml` has an example for each way an installation breaks. The limits and the times are a start: set them to what you promise people.

| Alert | What to do |
|---|---|
| `CharterCoreLost` | start the core. Its steps have gone to another one. Set the number in the rule to the cores you run |
| `CharterDatabaseUnreachable` | bring the database back. The cores go on by themselves |
| `CharterQueueWaits` | if every place is taken, raise `CHARTER_WORKERS` or add a core |
| `CharterModelFails` | look at `result`. `rate_limited` is a limit of the provider |
| `CharterRunnersGone` | start a runner of the pool |
| `CharterJournalLags` | look at ClickHouse. With `CharterQueueWaits` it is the queue: sending the journal waits for a place like a step. The records stay in PostgreSQL and are not lost |
