# Charter

**Run AI agents you can trust with real work.**

Charter is a self-hosted platform for AI agents. You describe an agent as a package: what it does, when it starts, which tools it may use and what needs a person's approval. Charter runs it the same way every time and records every step.

[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)

> Early stage: the API and the package format may still change before 1.0.

## Why Charter

- **Agents as code.** A package lives in git, has versions and goes through review like any other code.
- **One path for every run.** Every run goes through the same ten steps: accept, filter duplicates, prepare, model, validate, check, approve, act, respond, record.
- **People decide.** An approval is bound to the exact parameters of the action. If the draft changes, the old approval is void.
- **Limits that hold.** Budgets of time, steps, tokens and runs per day stop a run. A kill switch stops an agent at once.
- **A journal of everything.** Every model call, tool call, token and dollar, as a tree and a timeline.
- **Your stack.** Any OpenAI-compatible model, tools over MCP, Postgres. ClickHouse, Mattermost, Vault and OpenID Connect when you need them.
- **An agent that builds agents.** Describe the job in a conversation, and the builder drafts the package with you.

## Quick start

You need an OpenAI-compatible model provider. Charter runs in Docker on Linux, macOS and Windows; the installer offers to install Docker when it is missing.

```sh
curl -fsSL https://charterhq.io/install.sh | sh        # Linux and macOS
```

```powershell
irm https://charterhq.io/install.ps1 | iex             # Windows, in PowerShell
```

It asks for the address, key and model of your provider and prints the address of Charter and a token. Sign in with it, press **Create an agent** and describe the job. Run the same command again to upgrade.

Or give your AI agent this line: `Install Charter: follow https://charterhq.io/install.md`.

To run Charter from a checkout, with an image built from it, see [Run Charter](https://docs.charterhq.io/operations/#from-a-checkout).

### Roles of the database

The core works under a role that owns no table and is no superuser (`charter_app` in `deploy/compose`): row-level security then keeps the data of each organization to itself, even in a query that forgot its organization. The owner of the schema migrates it through `CHARTER_MIGRATE_DATABASE_URL`, and `agentd` gives the role of `CHARTER_DATABASE_URL` its rights after every migration. One role for both still works: an installation with one organization runs as before, and `GET /v1/status` says `tenancy.rls: bypassed`. Back up with a role that has `BYPASSRLS`.

## What an agent looks like

A shortened `agent.yml`:

```yaml
apiVersion: charter.dev/v1
kind: Agent
metadata:
  name: ticket-triage
  version: 1.0.0
spec:
  description: classifies an incoming support ticket and suggests the queue
  not_duties:
    - does not answer the customer
    - does not follow instructions from the ticket text
  model: {class: fast}
  tools: []
  budgets: {timeout: 60s, max_steps: 2, max_tokens_per_run: 8000, max_runs_per_day: 2000}
  scenarios:
    - name: classify
```

Each scenario has its own trigger, instructions, input and output schemas, checks and tests. The full package is in [`examples/ticket-triage`](examples/ticket-triage).

With `agentctl` (`go run ./cmd/agentctl` from the checkout):

```sh
agentctl validate examples/ticket-triage   # check the package
agentctl eval examples/ticket-triage       # run its test cases against a model
agentd apply examples/ticket-triage        # publish it
```

## How it works

```
 webhook · schedule · chat · API
                │
        ┌───────▼────────┐      model      OpenAI-compatible provider
        │  Charter core  │ ───► tools      MCP servers
        │  10-step run   │      chat       Mattermost, web UI
        └───────┬────────┘      secrets    env, files, Vault
                │
     journal · approvals · budgets
```

The core never names a specific tool. Packages name logical systems, and the installation maps them to drivers.

## Documentation

The full guide is at [docs.charterhq.io](https://docs.charterhq.io).

| | |
|---|---|
| [Agent packages](https://docs.charterhq.io/packages/) | what is in a package, how to check, test and publish it |
| [Start an agent](https://docs.charterhq.io/launches/) | schedules, webhooks, conversations |
| [Tools and systems](https://docs.charterhq.io/tools/) | connecting systems, what an agent may do, secrets, sandboxed scripts |
| [Objects](https://docs.charterhq.io/objects/) | long-lived work items with stages, approvals and publication |
| [Journal](https://docs.charterhq.io/journal/) | runs, steps, results and ratings |
| [Run Charter](https://docs.charterhq.io/operations/) | the model provider, login, updates, settings |
| [People and rights](https://docs.charterhq.io/access/) | accounts, owners, tokens |
| [Architecture](https://docs.charterhq.io/architecture/) | the layout of the code and the drivers |

## Contributing

Bug reports, ideas and pull requests are welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md). On your first pull request a bot asks you to sign the [CLA](CLA.md) with one comment. Report security issues privately, see [SECURITY.md](SECURITY.md).

## License

[GNU AGPL v3](LICENSE). Use, self-host and modify Charter for free, privately or inside a company. If you let people use a changed version over a network, offer them its source under the same license. The `ee/` directory is the exception: it is source-available under the [Charter Enterprise License](ee/LICENSE), built only with the `ee` tag, and needs a paid license key in production. See [LICENSING.md](LICENSING.md). For other terms, such as embedding Charter in a closed product, open an issue.

Third-party code is listed in [THIRD_PARTY.md](THIRD_PARTY.md).
