---
title: Package scripts
description: Give an agent code for work a model would guess at, and run it in a sandbox.
---

A script does what a model is bad at: counts, parses a file, reads a system by fixed rules. The model calls it as a function. The code runs in a sandbox on a runner of the installation, never in the core.

Scripts only read. To change something, use an [action](/agent-rights/).

## Add a script

Put the file into the package and name the function in `agent.yml`:

```yaml
spec:
  functions:
    - name: count_errors
      description: Count the errors of a log by type
      script: {path: scripts/count_errors.py}
      runtime: python3
      input_schema:
        type: object
        properties: {log: {type: string}}
        required: [log]
      limits: {timeout: 30s}
```

Then let a scenario use it: `script.count_errors` in its `tools`, or `script.*` for all of them.

The script gets its arguments as JSON on stdin and answers with stdout:

```python
import collections, json, sys

log = json.load(sys.stdin)["log"]
kinds = collections.Counter(line.split()[0] for line in log.splitlines() if line.strip())
print(json.dumps(kinds))
```

A working package is in [`examples/scripts-demo`](https://github.com/charterhq/charter/tree/main/examples/scripts-demo).

The folder of the script goes into the version with everything under it, so keep only what the script needs there. It takes UTF-8 text files.

## Start a runner

1. Set the address of the listener, `CHARTER_RUNNER_LISTEN=:8090`, and a token for each pool, `CHARTER_RUNNER_TOKENS=qa:<token>`. Keep the listener off the outside network.
2. Say whose scripts the pool runs, in the [integrations file](/integrations-file/):

   ```yaml
   scripts:
     pools:
       - {name: qa, agents: [ticket-triage]}
   ```

3. Start a runner. `deploy/runner/Dockerfile` builds it, and the compose profile `scripts` runs it on an internal network where it reaches agentd and nothing else.

`GET /v1/status` shows the runners, their state and the queue. An agent may be in several pools. A runner takes one call at a time, and the agent served longest ago goes first.

## Read a system from a script

A script has no network of its own. It asks the core, and the core adds the key:

```yaml
http_endpoints:
  - name: wiki
    url: https://wiki.example.com
    auth: {type: header, header: Authorization, scheme: Bearer, secret: wiki-read}
    prefixes: [/rest/api/content/]
    agents: [ticket-triage]
```

```python
import charter_http

page = charter_http.get("wiki", "/rest/api/content/123")
```

The function names the endpoint in its `endpoints: [wiki]`. Only GET and HEAD under the prefixes go through. A refusal comes to the script as 403, 502 or 504 with the header `X-Charter-Denied: <reason>`.

:::caution
A script reads everything the key can read under the prefixes, whoever started the run. Give endpoints a key that reads only what the agents need.
:::

## Pass big data without retyping it

A model should not copy a long answer into an argument. Mark the argument with `x-charter-ref: true`, and it takes the number of an answer instead:

```yaml
input_schema: {type: object, properties: {log: {type: string, x-charter-ref: true}}}
```

In such a run every answer of a function carries a number:

| The model sees | What it means |
|---|---|
| `{"ref": "s3", "answer": …}` | the whole answer |
| `[cut: N of M bytes; full: s3]` at the end | a part of it; the whole one is kept as `s3` |
| `not kept` | the answer is too big to keep |

The model passes `s3`. The script gets the answer byte for byte in the file `inputs/<argument>`, and the argument itself is `{"path", "bytes", "sha256"}`.

This works for a top-level string argument of a function script, and not for code a model wrote. The core refuses a number of another run, a made-up one and one that was not kept (`tool.script_denied`, reason `ref`). A run keeps up to `CHARTER_RUN_SOURCES_MAX_BYTES`.

## The sandbox

Each call runs as an unprivileged user without capabilities, on a read-only root. A seccomp filter leaves only unix sockets, so the script opens no connection of its own. Time, CPU, memory and output are limited, and the processes and files of a call are gone before the next one.

The sandbox protects the runner, the core and the network from the script. It does not protect the data your endpoints give to it. The boundary of trust is the host of the runner and its Docker, so give a pool for untrusted code a host of its own. The package itself is code, and its authors should review it like any other.

## Why a package is not published

| What you see | Why |
|---|---|
| refused | there is no listener for runners |
| refused | a limit is above the ceiling of the installation |
| refused | the timeout of the script and the wait for a runner do not fit in a step (`CHARTER_STEP_TIMEOUT`) |
| refused | a new agent takes a name that a pool or an endpoint already has |
| a warning, and the model does not get the function | the agent is in no pool, or the endpoint does not let it in |
| the warning `runner_missing` | no runner with this runtime is connected |

`dry_run` lists each script with its pools and says whether a runner is there. A package written in a conversation and published with `@publish` runs only the scripts of skill sources, never files of its own.

## What the journal shows

| Event | What happened |
|---|---|
| `tool.script_call` | a call: the digest, the runner, the time, the memory and the inputs with their hashes |
| `tool.script_net` | the traffic of a call |
| `tool.script_denied` | the core refused a request or a reference |
| `tool.script_limit` | the call went over a limit |
| `tool.script_busy` | no runner was free within `CHARTER_SCRIPTS_QUEUE_WAIT` |
| `tool.script_runner_missing` | there was no runner |
| `tool.script_aborted` | the call ended without a result |

If a script exits with an error, the model gets its code and the tail of stderr, masked. An evaluation runs scripts only for the platform team and the owner of the agent, and writes each call to the audit as `scripts.eval`.

## All fields of a function

| Field | What |
|---|---|
| `name`, `description` | what the model sees |
| `input_schema` | JSON Schema of the arguments |
| `script` | `{path}` in the package, or `{skill, path}` in a skill of a skill source |
| `runtime` | `python3` in the image of the runner |
| `argv`, `env` | constants for the script; `env` takes no `CHARTER_*` |
| `endpoints` | the HTTP endpoints it reads |
| `limits` | `timeout`, `cpu`, `memory`, `output` |

## Settings of the core

| Variable | Default | What |
|---|---|---|
| `CHARTER_RUNNER_LISTEN` | none | address of the listener for runners. Without it there are no scripts |
| `CHARTER_RUNNER_TOKENS[_FILE]` | none | `pool:token` pairs. A token has 16 or more characters and equals no API token |
| `CHARTER_SCRIPTS_QUEUE_WAIT` | `30s` | how long a call waits for a runner |
| `CHARTER_SCRIPTS_AGENT_CALLS` | `2` | calls of one agent at once |
| `CHARTER_SCRIPTS_MAX_ARGS` | `256Ki` | arguments of a call |
| `CHARTER_SCRIPTS_MAX_FILES` | `1Mi` | the folder of a script |
| `CHARTER_SCRIPTS_DEFAULT_TIMEOUT`, `_MAX_TIMEOUT` | `60s`, `10m` | time of a call: the default and the ceiling for a package |
| `CHARTER_SCRIPTS_DEFAULT_CPU`, `_MAX_CPU` | `30s`, `10m` | CPU time of all processes of a call |
| `CHARTER_SCRIPTS_DEFAULT_MEMORY`, `_MAX_MEMORY` | `256Mi`, `1Gi` | memory of all processes of a call. Keep the ceiling 192Mi under the memory of the runner |
| `CHARTER_SCRIPTS_DEFAULT_OUTPUT`, `_MAX_OUTPUT` | `1Mi`, `4Mi` | stdout of a call |
| `CHARTER_SCRIPTS_PROXY_REQUESTS` | `50` | requests to endpoints per call |
| `CHARTER_SCRIPTS_PROXY_RESPONSE`, `_PROXY_TOTAL` | `8Mi`, `32Mi` | body of one answer, bodies of all answers of a call |
| `CHARTER_SCRIPTS_PROXY_TIMEOUT` | `30s` | one request to an endpoint |

## Settings of a runner

| Variable | What |
|---|---|
| `CHARTER_RUNNER_URL` | the listener of the core, `wss://…` |
| `CHARTER_RUNNER_INSECURE` | `1` allows `ws://…`, for a runner on the host of the core |
| `CHARTER_RUNNER_TOKEN` | the token of the pool. The runner removes it from its environment at the start |
| `CHARTER_RUNNER_CA` | the certificate authority of the listener |
| `CHARTER_RUNNER_RUNTIMES` | `python3=/usr/local/bin/python3` |
| `CHARTER_RUNNER_EGRESS_PROBE` | an address to try at the start, to tell the core whether the network of the runner is closed. Empty skips the try |
