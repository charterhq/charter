---
title: High availability
description: An installation that outlives the loss of any one server, what to prepare for it, and how to try it before you need it.
---

One server with one core is a fine start, and its loss stops everything until you bring it back. This page is for an installation that goes on without any one of its servers.

## What has to be there twice

| Part | How many | What happens when one is gone |
|---|---|---|
| Core | 2 on different servers | the other takes new work at once, and [the steps of the lost one](/updates/#when-a-core-is-lost) within two minutes |
| Proxy or load balancer | 2, or one of your provider | people and webhooks reach a core that is ready |
| PostgreSQL | 3: a primary and two standbys | a standby becomes the primary, and [the cores find it](/updates/#when-the-database-goes-away) |
| Script runner | 2 in each pool, on different servers | the other runs the calls that wait. A script that was running fails once its time is over |
| What agents talk to: the model, tool servers, the chat | as you need it | runs that need it fail or wait |

Put the servers in different racks or zones, close enough for a write to be confirmed in a few milliseconds. ClickHouse may be single: while it is away the journal waits in PostgreSQL.

## Cores

Give every core the same settings and the same secrets, `CHARTER_SECRETS_KEY`, `CHARTER_APPROVAL_SECRET` and `CHARTER_API_TOKENS` among them. The cores share nothing but the database, and no core is the main one.

- The proxy asks `GET /readyz` of each core and sends requests only where the answer is 200. `deploy/compose/haproxy.cfg` is an example.
- Each core has to carry the work of both. Compare [`charter_steps_running` with `charter_steps_limit`](/monitoring/).
- `max_connections` of PostgreSQL has to fit every core, and one more during an update.

A runner is connected to one core at a time and takes calls of all of them. Point `CHARTER_RUNNER_URL` of each runner at another core, or at a balancer that passes WebSocket.

## PostgreSQL

Charter works with a cluster, it does not run one. Take a tool that promotes a standby and shuts the old primary out, such as Patroni, or a managed PostgreSQL.

- Name every server in `CHARTER_DATABASE_URL`, or one address that always leads to the primary.
- Have the primary wait until one of the two standbys has a write. Then nothing Charter has answered for is lost with the primary, and the loss of one standby stops nothing.
- Let connections go to PostgreSQL directly or through a pooler that keeps a session for each.

In our tests with Patroni 5, with a `ttl` of 20 seconds, a killed primary was replaced in 16 to 18 seconds. The cores worked again within 3 seconds after that. A planned switch took 3 seconds in all. Events that came meanwhile were refused with 503, to be sent again.

## Backups

A standby repeats a mistaken `DELETE` like any other write, so it does not replace a backup.

- Archive the write-ahead log, with WAL-G or pgBackRest for example. That lets you go back to any minute.
- Keep the archive off these servers, encrypted: it has the conversations of people.
- Keep `CHARTER_SECRETS_KEY` apart from it. Without the key the secrets in a restored database cannot be read, and with both in one place anybody who takes it reads them.
- Restore it once a month on another server. Start a core of the same release there, open an agent and a run, and write down how long it took. Leave out the settings of the model, the chat and the tool servers: that core would go on with the work it finds.

## Try it

Do it on a test installation first, with events coming in:

1. Kill one core. Its runs go on within two minutes, and their journal has `run.handed_over`.
2. Kill the primary. Events are taken again after the tool has promoted a standby.
3. Cut the primary off the network. It must stop taking writes by itself.
4. Stop one standby. Nothing changes.
5. Check that [an alert](/monitoring/#alerts) came for each.
