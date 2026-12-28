---
title: Settings
description: The variables of the core, and how long runs and their bodies are kept.
---

The core reads its settings from `CHARTER_*` variables when it starts. A value may come from a file instead, by the same name with `_FILE`: `CHARTER_MODEL_KEY_FILE=/run/secrets/model_key` reads the key from there.

```sh
CHARTER_DATABASE_URL=postgres://charter_app:change-me@postgres:5432/charter?sslmode=disable
CHARTER_PUBLIC_URL=https://charter.example.com/
CHARTER_API_TOKENS=admin:<at least 16 characters>
CHARTER_PLATFORM=admin
```

Full examples are in `deploy/compose/quickstart.env.example` and `deploy/compose/charter.env.example`.

## How long runs are kept

| Variable | Default | What is deleted after that many days |
|---|---|---|
| `CHARTER_JOURNAL_RETENTION_DAYS` | none | finished runs without an object and a conversation, and journal events of any run, also of a live run of an object |
| `CHARTER_JOURNAL_BODY_RETENTION_DAYS` | `30` | bodies of the steps of every run |

`0` keeps them. For the first variable leaving it out does the same. Both take up to 3650 days.

With a run go its steps, bodies, drafts, waits, deliveries, idempotency keys, artifacts and journal records. A delivery repeated after that starts a new run.

One job does both, in batches, at the start of the core and every 6 hours. It skips runs in work and, with ClickHouse, records not shipped yet.

## Core

| Variable | Default | What |
|---|---|---|
| `CHARTER_LISTEN` | `:8080` | the address of the API |
| `CHARTER_DATABASE_URL` | none, required | PostgreSQL, with the role the core works under. It may name [several servers](/updates/#when-the-database-goes-away) |
| `CHARTER_MIGRATE_DATABASE_URL` | none | the owner of the schema, for migrations: [Two roles](#two-roles-in-the-database) |
| `CHARTER_PUBLIC_URL` | none | where the browser reaches the core: [Log in](/login/) |
| `CHARTER_LEARN_MEDIA` | `https://media.charterhq.io/learn` | where browsers take the films of the lessons from: an address or a path on the host of the core. `off` leaves the lessons as texts, and browsers ask no other host for them |
| `CHARTER_RELEASE_CHECK` | `on` | whether the core asks GitHub which releases are out: [A new release](/updates/#a-new-release). `off` – it does not |
| `CHARTER_API_TOKENS` | none | `name:token` pairs, separated by commas or lines. A token has at least 16 characters |
| `CHARTER_STEP_TIMEOUT` | `10m` | how long one step of a run may take, `1m` to `2h` |
| `CHARTER_METRICS_LISTEN` | none | the address of the numbers for [monitoring](/monitoring/), for example `:9090` |
| `CHARTER_WORKERS` | `20` | how many steps of runs one core does at once, `1` to `500`: [Steps at once](#steps-at-once) |
| `CHARTER_RUN_CHANGES_MAX` | `50` | how many changes one run makes at most when its scenario holds several, `1` to `500` |
| `CHARTER_RUN_TOKENS_MAX` | none | how many tokens one run of any agent takes at most, from `1000`. The lesser of this and the [limit of the agent](/tools/#the-token-limit) holds |
| `CHARTER_SCHEDULE_TZ` | UTC | the time zone of schedules without `CRON_TZ` |
| `CHARTER_BUILDER` | none | `<agent>/<connection>`: the agent that writes agents |

`CHARTER_STEP_TIMEOUT` covers the job of the step and, a minute less, a tool call (`call_timeout` of a server). The step of a core that died does not wait for it: [another one takes it over](/updates/#when-a-core-is-lost).

### Two roles in the database

The core works under a role that owns no table and is no superuser, `charter_app` in `deploy/compose`. Row-level security then keeps the data of each organization to itself, even in a query that forgot its organization. The owner of the schema migrates it through `CHARTER_MIGRATE_DATABASE_URL`, and `agentd` gives the role of `CHARTER_DATABASE_URL` its rights after every migration.

One role for both still works for an installation with one organization. `GET /v1/status` then says `tenancy.rls: bypassed`.

Back up with a role that has `BYPASSRLS`.

### Steps at once

A step waits for the model most of its time, and it holds its place while it waits. When every place is taken, new runs wait in the queue. Raise `CHARTER_WORKERS` if that happens while the core and the database have little to do.

| `CHARTER_WORKERS` | Memory of the core | Connections to PostgreSQL |
|---|---|---|
| `20` | 60 MB | 33 |
| `100` | 100 MB | 41 |
| `500` | 280 MB | 81 |

These are the peaks of one measurement with events of 30 KB and answers of 8 KB. Large files and long conversations take more memory, so leave room for them.

The number of connections grows with the setting. `pool_max_conns` in `CHARTER_DATABASE_URL` sets the main pool by hand. During an update two cores are connected, so `max_connections` of the server has to fit both. The provider of the model has limits of its own: with more steps at once it may refuse some calls.

## ClickHouse

| Variable | Default | What |
|---|---|---|
| `CHARTER_CH_URL` | none | the address over HTTP. Without it the journal is in PostgreSQL only |
| `CHARTER_CH_USER`, `CHARTER_CH_PASSWORD` | none | the login |
| `CHARTER_CH_DATABASE` | `default` | the database |
| `CHARTER_CH_ENSURE_SCHEMA` | on | `false` if you create the tables yourself |

## Mattermost

| Variable | Default | What |
|---|---|---|
| `CHARTER_MM_URL`, `CHARTER_MM_TOKEN` | none | the server and the token of the common bot. Without both the chat is off |
| `CHARTER_APPROVAL_SECRET` | none | required with the chat: signs the buttons of approvals |
| `CHARTER_MM_DEFAULT_CHANNEL` | none | the channel for answers that name none |
| `CHARTER_MM_BOTS` | none | `account:token` pairs of the bots of agents |
| `CHARTER_MM_SYSTEM` | `chat` | the name packages call this chat by |
| `CHARTER_MM_REFUSAL` | in English | the answer to a person the agent takes no requests from |
| `CHARTER_MM_APPROVE_LABEL`, `CHARTER_MM_REJECT_LABEL`, `CHARTER_MM_APPROVAL_NOTE` | in English | the texts of an approval card |

The texts for a pressed button are in [Architecture](/architecture/#drivers-and-the-core).

### Replace the bot

Direct messages belong to one bot and one person. Charter remembers the person, so agents go on writing to the same people from the new bot. Nobody enters a code again, and agents need no new version.

1. Update Charter while the old bot still works. At the start and every hour it reads whose direct messages it writes to.
2. Look at `chat_places` in `GET /v1/status` with a platform token. Go on when `pending` is `0`. If the field is not there, the first check has not finished.
3. Look through `unreachable`: the current bot cannot read these addresses. A deleted channel is no loss. If an agent still needs the address, add the bot to the channel or choose the place again in the settings of the agent.
4. Add the new bot to the channels agents write to. Charter does not do it for you.
5. Change `CHARTER_MM_TOKEN` and restart. Do not change `CHARTER_MM_URL` at the same time: another address is another server, with other people.

If the old bot is gone already, choose the places again in the settings of the agents. An answer in several parts may lose its rest if the restart comes in the middle of it. Bots in `CHARTER_MM_BOTS` are not covered.

## Set on other pages

| Variables | Page |
|---|---|
| `CHARTER_MODEL*`, `CHARTER_BIFROST_*` | [Model provider](/model-provider/) |
| `CHARTER_OIDC_*`, `CHARTER_COOKIE_PATH` | [Log in](/login/) |
| `CHARTER_PLATFORM`, `CHARTER_PLATFORM_GROUP` | [People and rights](/access/) |
| `CHARTER_DRAIN_*` | [Updates](/updates/) |
| `CHARTER_SECRETS_*`, `CHARTER_SECRET_*`, `CHARTER_VAULT_*` | [Secrets](/secrets/) |
| `CHARTER_RUNNER_*`, `CHARTER_SCRIPTS_*` | [Package scripts](/scripts/) |
| `CHARTER_REGISTRY_APPLIERS` | [The integrations file](/integrations-file/#apply-the-file) |
| `CHARTER_ACCESS_*`, `CHARTER_TRIAL_*`, `CHARTER_CANARY_*`, `CHARTER_PRIVATE_ADDRESSES` | [Installation settings](/integrations/#installation-settings) |
| `CHARTER_JOURNAL_BODIES`, `CHARTER_JOURNAL_MAX_*` | [Journal](/journal/) |
