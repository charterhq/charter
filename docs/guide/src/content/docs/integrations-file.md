---
title: The integrations file
description: Every section and field, how to apply the file and how to see what works.
---

The file lives in git of the installation and lists the systems agents reach. A full example: [`examples/integrations.yaml`](https://github.com/charterhq/charter/tree/main/examples/integrations.yaml).

| Section | What it describes |
|---|---|
| `secrets` | references to keys and the addresses they may go to: [Secrets](/secrets/) |
| `mcp_servers` | MCP servers with a key of the installation |
| `access` | functions with side effects and who may call them: [What an agent may do](/agent-rights/) |
| `systems` | systems an owner connects with a key of their own |
| `links_for` | agents that read links people send |
| `scripts`, `http_endpoints` | runners of scripts and what scripts read: [Package scripts](/scripts/) |
| `owners` | what owners may connect by themselves: [Installation settings](/integrations/#installation-settings) |

## Apply the file

```sh
agentctl integrations apply <file> [--dry-run] [--revision r] [--expect r] [--prune]
```

The command sends the file to `POST /v1/integrations/apply`. A file applies as a whole or not at all. A dry run shows:

- the diff and the status of every reference to a secret;
- the functions with side effects;
- what each agent declares, sees and misses.

The platform team and the tokens of `CHARTER_REGISTRY_APPLIERS` may apply a file. A token of CI applies only references already bound to their origin. A new binding, `--takeover` and `--unbind` are for the platform team.

In a rollout, `agentd integrations apply <file> --only-if-empty` writes the file straight into the database before the replicas start.

## MCP servers

| Field | What |
|---|---|
| `refs` | the refs the server serves: `[jira]`, or `"*"` for every other one. An installation has one such gateway |
| `read` | functions to read, by ref. An agent that declares the ref sees them |
| `agents` | who uses the server: `"*"` by default, `[]` for nobody |

## Systems

| Field | What |
|---|---|
| `mcp.url` | the MCP server. `plain_http: true` allows `http://` inside the network of the installation |
| `category` | what kind of system it is, for the list in **Settings**, **Integrations**. `tasks`, `docs`, `code`, `chat`, `monitoring`, `testing` and `data` are shown in the language of the person, any other word as it is |
| `about` | one line on what agents do there |
| `addresses` | where the system is |
| `auth.type` | `header`, the default: a key in a header. `none`: the server asks for no key, so `auth.fields`, `auth.headers`, `check` and `isolated_keys` are left out |
| `auth.fields` | what the person enters |
| `auth.headers` | the headers it goes in, with `{key}` and `{address}` |
| `check` | the call that proves a key |
| `functions` | the functions agents may use; one that is not named is not there |
| `auto` | `true` lets owners allow some changes without asking |
| `orgs` | the organizations that see the system, by their address. `"*"` means every one; without the key it is the default one |
| `isolated_keys` | `true` says you checked the server: the key of one session never works in another |
| `retries_changes` | `true` closes the changes of a server that repeats them by itself |
| `tools: all` | every function the server shows may be used, also those not described here: see [Every function of a server](/connect-system/#every-function-of-a-server). Only with `mcp` |

### Functions of a system

| Field | What |
|---|---|
| `title` | the name people read |
| `effect` | `read` or `change` |
| `args` | the arguments and what goes there. A scenario is written by them before anybody connected the system |
| `expect` | for a change: the path of the answer that says it is done |
| `undo`, `target` | the change can be put back, and which argument says what it changes |
| `recipient` | who a message goes to |
| `answer` | for a change: values of its answer the [next changes](/actions/#use-a-value-of-an-earlier-step) may take, `{key: {path: "$.issue.key"}}`. Each is one string or number. The model still sees the whole answer |
| `creates` | the field of `answer` with the id of what the change makes. A later change of the same system may work on that thing |
| `show` | for a change: how to read the name of a value people would see as a number |
| `allowed: false`, `reason` | the function is closed, and why |
| `closed_args` | arguments no call may have; the model does not see them. Only with `mcp` |

A status is often a number. With `show` the person who is asked reads "In progress", and the number next to it:

```yaml
move_issue:
  title: Change the status
  effect: change
  target: issue_key
  expect: "$.issue.key"
  show:
    transition_id: {function: list_transitions, args: {issue_key: "{issue_key}"}, items: "$[*]", match: "$.id", title: "$.name"}
```

Charter calls `function` before it asks. Among `items` it takes the one whose `match` is the value, and shows its `title`. The agent has to have the right to that function too. When the name is not found, people see the number. `show` changes nothing in what is sent.

`GET /v1/systems` lists the systems of the organization. An agent with `{builtin: catalog}` in its knowledge reads the same list, without the addresses of servers.

## Connectors

A system without `mcp` is reached by the core itself.

`connector: jira` with `variant: server` or `cloud` takes the way in and the requests from [the library](https://github.com/charterhq/charter/tree/main/connectors).

For a system of your own each function has a `description`, an `input_schema`, a `request` (`method`, `path`, `query`, `body`) and an `answer` with the fields the model gets ([its forms](/package-systems/#say-what-the-agent-gets)). `{name}` stands for a whole argument: a piece of the path, a value of the query or of the body. It does not work inside a text.

`own_address: true` lets each owner enter their address. It has to be `https://` and outside of private networks (`owners.private_networks`, `owners.hosts`).

| Answer to a change | How the core counts it |
|---|---|
| 2xx | done |
| 4xx | the system refused |
| a redirect, 408, 5xx, no answer | the outcome is unknown |

## Links people send

A person can send the builder a link to a page or a folder, and the core reads it with the key of that person. `links` of a system says which addresses it knows:

```yaml
links:
  - url: "/pages/viewpage.action?pageId={id}"
    read: {function: get_page, args: {page_id: "{id}"}, text: "$.text", title: "$.title", version: "$.version"}
```

| In `url` | Stands for |
|---|---|
| `{id}` | one segment, or the value of a parameter |
| `{path+}` | one segment or more |
| `{rest*}` | any number of segments |

- The first template that fits is taken, so put longer ones first. `root: true` marks a template of names alone, like `/{project+}`; it is tried last. `except` names segments such an address never has.
- The scheme, the host and the port have to be those of `addresses`.
- The system needs `isolated_keys: true` and `max_result_bytes` of about a megabyte. A longer text is cut there.
- `encoding` in `read` is the path to the encoding of the text: `base64` or plain.

For a folder or a repository write `list` in place of `read`:

| Field of `list` | What |
|---|---|
| `items` | the paths of the files in an answer |
| `entries` | all entries of an answer |
| `page` | how many entries a full page has. A full page is never taken for the last one, whatever the server says |
| `next` | the argument that takes the next page and where its value comes from |
| `item` | the address of a file, with `{item}` for its path |

The person gives the key once for all their drafts, in the card of the chat or on the page of the system in **Settings**. The core reads only addresses that person sent, and for a folder only the files in it. This is no connection of an agent, and no agent gets the key.

`links_for: [builder]` at the top of the file names the agents that read links. Without it only the builder of the installation does (`CHARTER_BUILDER`). Each read is `link.read` in the audit, without the address.

## HTTP endpoints

An endpoint has an origin (`url`), a header with a key of the installation (`auth`), path `prefixes` and the `agents` that may read it. The core:

- sends only GET and HEAD without a body, under a prefix at a segment boundary;
- refuses dot segments, encoded slashes and secrets in the URL;
- drops all headers but a short list and adds the key;
- follows a redirect only within the endpoint;
- limits the requests, the size and the time of a call.

The runner gives the script a socket, `CHARTER_HTTP_SOCK`, and the module `charter_http` reads it.

## API for connections

| Request | What |
|---|---|
| `GET /v1/agents/{name}/systems/{system}` | the state of a connection |
| `PUT` to the same address | the key and the address |
| `POST …/consent` | what the owner allows |
| `POST /v1/systems/{name}/stop` | stops a system |

The first three take `?object=<draft>&functions=a,b&scenario=<name>`. `placement` in the answer names the scenario, the action that gives way and the files that change. `CHARTER_ACCESS_RATE` limits the calls of a connection. No rule in `access` takes the place of a connection the owner took back.

## See what works

These requests are for the platform team.

| Request | What it shows |
|---|---|
| `GET /v1/integrations/servers` | servers with the worst fresh status of the replicas, every replica, the functions a server listed and the statuses of its secrets. A check older than 10 minutes does not count |
| `GET /v1/integrations/access?agent=` | for each scenario: what the agent declares, sees in the loop and in the action, and misses, with the line of the file that gives it. Also its accesses, the servers where it runs on the fallback key and the calls refused in the last 7 days |
| `GET /v1/integrations/events?agent=&kind=&since=&cursor=&limit=` | the `tool.*` events, the newest first. They go with the journal after `CHARTER_JOURNAL_RETENTION_DAYS` |
