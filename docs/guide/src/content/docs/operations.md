---
title: Running Charter
description: Start the core, publish an agent, check that it works, and find the page for the next task.
---

This page is for whoever runs an installation of Charter: the first start, the everyday commands and the checks. Longer tasks have pages of their own.

| Task | Page |
|---|---|
| <span id="model-provider"></span>Connect a provider or a gateway, name models, set prices | [Model provider](/model-provider/) |
| Let people log in through your OpenID Connect provider | [Log in](/login/) |
| Give people roles, hand agents over, issue tokens | [People and rights](/access/) |
| <span id="agents"></span>Pause or stop an agent, stop a run, turn an agent live | [Control agents](/manage-agents/) |
| <span id="updates"></span>Replace the core while agents work | [Updates](/updates/) |
| Outlive the loss of a server | [High availability](/high-availability/) |
| Collect numbers and set alerts | [Monitoring](/monitoring/) |
| <span id="drivers"></span>Look up a variable, or set how long runs are kept | [Settings](/settings/) |

## First run

The [installer](/#quick-start) puts Charter into the folder `charter` of your home folder: `compose.yaml` with the version, and `.env` with the settings and generated passwords. The database, the core and the reference builder are there, so you can ask for an agent at once.

| Option | Variable | What |
|---|---|---|
| `--yes` | `CHARTER_YES=1` | agree to every question; the model is left for later |
| `--dir` | `CHARTER_DIR` | another folder |
| `--port` | `CHARTER_PORT` | another port than 8080 |
| `--version` | `CHARTER_VERSION` | a set version instead of the latest release |
| `--hide-token` | | do not print the sign-in token |

```sh
curl -fsSL https://charterhq.io/install.sh | sh -s -- --port 8090
```

In PowerShell the options are `-Yes`, `-Dir`, `-Port`, `-Version` and `-HideToken`:

```powershell
& ([scriptblock]::Create((irm https://charterhq.io/install.ps1))) -Port 8090
```

After a change of `.env` run `docker compose up -d` in the folder. A model that runs on the same machine has the address `http://host.docker.internal:<port>/v1`.

### From a checkout

```sh
cp deploy/compose/quickstart.env.example deploy/compose/quickstart.env
# fill in the provider, an API token and the database passwords
CHARTER_IMAGE=charter:local docker compose -f deploy/compose/quickstart.yml up -d
```

`CHARTER_IMAGE=charter:local` builds the image from the checkout; without it the image of the last release runs. `deploy/compose/quickstart-check.sh` checks the whole path, from `up` to an answer of the builder. It takes the provider from `QS_MODEL_URL`, `QS_MODEL_KEY` and `QS_MODEL`.

### For work

For a lasting installation start from `deploy/compose/charter.yml`. The settings of its drivers are in `deploy/compose/charter.env.example`.

## Run

`agentd` is the core. It works with the database directly:

```sh
agentd apply examples/ticket-triage   # load a package into the registry
agentd serve                          # start the API on CHARTER_LISTEN
```

`agentctl` calls the API of a running core. Every [release](https://github.com/charterhq/charter/releases/latest) has it as one file for Linux, macOS and Windows. It needs `CHARTER_URL` and `CHARTER_TOKEN`:

```sh
agentctl status                        # cores, drivers and runners
agentctl runs ticket-triage            # the latest runs of an agent
agentctl run <run-id>                  # one run with its steps
agentctl cancel <run-id> "old version" # stop a run before its action
```

`agentctl` without arguments lists every command.

## What works without a driver

The core starts without a model, tools, a chat or ClickHouse, and logs a warning for each missing driver. There are no stubs: a run that needs a missing driver fails at once, and its error names the settings to set.

| Missing | What happens |
|---|---|
| the model | every run fails |
| tools | an action or a step with tools fails |
| a chat | a run that should answer in a chat fails |
| ClickHouse (`CHARTER_CH_URL`) | the journal is in PostgreSQL only: the runs themselves |

A run with no place to answer keeps its answer in the run. Examples are a call of a scenario and a webhook without a reply address.

## Check that it works

| Check | What it tells |
|---|---|
| `GET /healthz` | 200 while the process lives. It says nothing of the database: a restart does not heal a core without its database |
| `GET /readyz` | 200 while requests may come to this core, else 503 with `starting`, `draining` or `database_unavailable` |
| `agentctl ready` | asks `/readyz` from inside the container |
| `GET /v1/status`, `agentctl status` | which drivers are configured and which settings are missing, the runners, and every core |

`GET /v1/status` is for the platform team and API tokens. Each core in it has its version, its state, the work it has begun, the time until which a leaving core waits, and `lost` if it has been silent for a minute.
