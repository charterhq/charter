---
title: Updates
description: Replace the core while agents work, give it time to finish, and go back to the release before.
---

You can replace a core at any time, with agents at work. With a proxy in front the UI stays up; without one it is away for a few seconds.

## A new release

The core asks GitHub which releases of Charter are out, about every 45 minutes. When there is a newer one, people with the platform role see a dot on their avatar, red for a security fix. **About Charter** in the same menu lists the releases you missed, marks security fixes and breaking changes, and shows how to update. Nobody else sees any of it.

The request says nothing about your installation, not even its version. GitHub sees the address it comes from, like with any request. A proxy in `HTTPS_PROXY` is used. To turn the check off, set `CHARTER_RELEASE_CHECK=off` and restart the core.

A release appears once its images are ready, which takes some time after it is announced.

## Check your agents before an update

A release may check a package more strictly or enforce a limit it only counted before. Ask the new one what it would find in your database, while the old one works:

```sh
CHARTER_IMAGE=ghcr.io/charterhq/charter:<new version> docker compose run --rm --no-deps agentd check
```

Without Compose run `agentd check` of the new release with `CHARTER_DATABASE_URL`. It only reads, takes no migration and needs no other setting. It names:

- agents a new version of which cannot be published until something in them is mended. They go on working;
- agents published from Git whose files there need the form of the new release;
- drafts that do not load any more;
- agents whose runs of the last 30 days went over their [token limit](/tools/#the-token-limit) or over half of it.

If you set `CHARTER_RUN_TOKENS_MAX`, pass it too. The command is there from the release after 0.41.0.

## After the installer

Run the [installer](/#quick-start) again. It downloads the latest release, keeps the data and the settings and restarts the core, [without a proxy](#without-a-proxy). If the installation has no `CHARTER_SECRETS_KEY`, it adds one to `.env`: [keep a copy](/secrets/#keep-secrets-in-charter). For a set version:

```sh
curl -fsSL https://charterhq.io/install.sh | sh -s -- --version 0.40.0
```

## With your own compose files

```sh
cd deploy/compose
docker compose -f charter.yml -f proxy.yml up -d                 # once: HAProxy in front of the core
CHARTER_IMAGE=ghcr.io/charterhq/charter:0.40.0 ./update.sh       # the new core starts, the old one leaves
```

After a change of the settings alone run `./update.sh --force`. If the script was broken off, run it again: it goes on from where it is.

## Give the core time to stop

Docker kills a container 10 seconds after the signal and Kubernetes after 30, unless told otherwise. A core killed in the middle of a step has that step [done again](#when-a-core-is-lost) by another one, a minute later and at the price of its calls to the model. So set a longer limit: `stop_grace_period` in Compose, `terminationGracePeriodSeconds` in Kubernetes.

The core logs the number it needs at the start as `stop_grace_period_at_least`. It is the sum of:

- `CHARTER_DRAIN_NOTICE`;
- `CHARTER_DRAIN_TIMEOUT`;
- the longest `call_timeout` of your servers and systems or, with runners, `CHARTER_SCRIPTS_MAX_TIMEOUT` if that is longer;
- one minute.

| Setting | Default | What |
|---|---|---|
| `CHARTER_DRAIN_TIMEOUT` | `CHARTER_STEP_TIMEOUT` | how long the core waits for the work it has begun |
| `CHARTER_DRAIN_NOTICE` | `0s` | the least time from the signal to the end of HTTP, for a proxy to see that the core is leaving |

## With a proxy

This is the recommended way. The new core starts next to the old one and takes new work at once. Any proxy that watches `/readyz` will do; `deploy/compose/proxy.yml` has HAProxy and needs Compose 2.24 or newer.

In Kubernetes use a Deployment. These are the parts that matter:

```yaml
spec:
  strategy:
    rollingUpdate: {maxUnavailable: 0}
  template:
    spec:
      terminationGracePeriodSeconds: 790   # stop_grace_period_at_least of your core
      containers:
        - name: agentd
          image: ghcr.io/charterhq/charter:0.40.0
          env:
            - {name: CHARTER_DRAIN_NOTICE, value: 10s}
          readinessProbe: {httpGet: {path: /readyz, port: 8080}}
          livenessProbe: {httpGet: {path: /healthz, port: 8080}}
```

Two cores take twice the connections to PostgreSQL: up to 39 each with the default [`CHARTER_WORKERS`](/settings/#steps-at-once). The default limit of the server is 100.

## Without a proxy

`docker compose up -d` stops the old core first. No step is cut and messages are still taken, but new work waits until the old core has ended its own, at most the time limit of a step. Then the UI is away for a few seconds.

- A schedule missed by more than 10 minutes is skipped.
- Watch a single core by `/healthz`. By `/readyz` a proxy would hide it for the whole time it finishes.

## What happens to work in progress

1. On `SIGTERM` the core takes no more work from the queue and ends the steps it has begun. What comes meanwhile goes to the queue, for whichever core is there.
2. When `CHARTER_DRAIN_TIMEOUT` is over, or on a second signal, unfinished steps go to another core at once.
3. The other core asks the model again. A change already made in another system is not made again.
4. The old core still waits for a change or a message that is on its way.

A run handed over loses no attempt. Its journal has the event `run.handed_over`.

## When a core is lost

A core may end without a word: its host is off, or the process was killed. Another core takes its work over when it has not been heard of for a minute. Runs go on within two minutes, whatever `CHARTER_STEP_TIMEOUT` is. A single core does the same for itself once it is back.

- The step begins again and the model is asked again. The calls of the lost core stay in the cost of the run and do not count in its limits.
- A change in another system that was on its way is not made again. Such a run ends as failed and says to check by hand.
- Each loss costs the run one of its 5 attempts. A run that takes the core with it every time ends as failed.
- A core that was only silent and comes back leaves the run alone. If it fell silent in the very moment of posting a message, that message may come twice.

The journal of the run has the event `run.handed_over` with the reason `lost` and the names of both cores. Work of a core before this release still waits for `CHARTER_STEP_TIMEOUT` plus 5 minutes.

## When the database goes away

PostgreSQL may restart, or a standby may become the primary. The cores need no restart: they go on within half a minute after a server takes writes again.

Name every server in the address, and a core finds the one that takes writes:

```sh
CHARTER_DATABASE_URL=postgres://charter_app:change-me@db-1,db-2,db-3:5432/charter?sslmode=require
```

One address that always leads to the primary works as well. Then the half minute begins when the address leads to the new one. Charter does not promote a standby and does not switch off the old primary: that is the work of the tool that runs your cluster.

- While there is no database, events are refused with 503 and `Retry-After`. What was answered with 202 is kept.
- A step that is done waits up to 5 minutes for the database to keep its result, so the model is not asked again.
- Messages of a chat wait up to 10 minutes in the core that heard them.
- Schedules and deadlines go on within a minute and a half. A schedule missed by more than 10 minutes is skipped.
- `GET /readyz` says `database_unavailable`, also when the server only reads.

What the primary confirmed and no standby had is lost with it. To lose nothing, have the primary wait for a standby (`synchronous_standby_names`). With one standby its loss then stops every write, so run two and wait for any one of them. A standby is not a backup. The whole installation is on [High availability](/high-availability/).

A pooler between the core and PostgreSQL has to keep a session for each connection, like PgBouncer with `pool_mode = session`.

## Go back to the release before

Start its image, or run the installer with `--version`. The first release with images is 0.40.0. The database needs no restore. Let the newer core end its work first.

Releases before 0.42.0 do not know [sign-ins](/connect-system/#sign-in-instead-of-a-key). Agents that work by one stop there and go on after you come back to the newer release. A stay of several weeks may outlast the access at the service: then the person signs in again.

## When a release does not start

A release that does not fit the database or the cores at work stops at the start and leaves the database as it is. The log and the exit of `agentd` name the case:

| Error | What it means | What to do |
|---|---|---|
| `core_too_old` | the new release removes what a core at work still uses. The message names the cores | update them to a release in between first, or stop them. A core that died without a word counts as gone after a minute |
| `schema_too_new` | a later release has removed what this one needs | start a later release. The way back to this one is a restore of the database |

A migration that finds a table in use steps back after 10 seconds and tries again, 10 times in all. The core at work goes on meanwhile.
