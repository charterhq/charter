# scripts-demo

A package script as a function of an agent. `scripts/wordcount.py` counts the words of a text and
imports its neighbour `scripts/textlib.py`; the scenario `count` declares `script.wordcount`, the model
calls it, a runner of the installation runs it in a sandbox.

To run it, the installation needs a runner listener, the agent published, then a pool that takes its
calls (a name the registry of integrations knows is not given to a new agent, so the pool comes second):

```sh
# agentd
CHARTER_RUNNER_LISTEN=:8090
CHARTER_RUNNER_TOKENS=demo:<a token of 16+ characters>
```

```yaml
# integrations file
scripts:
  pools:
    - {name: demo, agents: [scripts-demo]}
```

and a runner: `docker compose -f deploy/compose/charter.yml --profile scripts up -d runner`.

## Reading a system through the core

`scripts/netprobe.py` (scenario `probe`) reads the endpoint `demo` with `charter_http`: the script has no
network, its request goes to the socket of the call, the core checks it and puts the key. It also tries
what the core refuses – a POST, a path with `%2e%2e`, an endpoint the function does not declare and a
redirect to another origin – and prints the reason of each refusal.

```yaml
# integrations file
secrets:
  - {name: demo-token, ref: "env:CHARTER_SECRET_DEMO", origin: "http://localhost:8097"}
http_endpoints:
  - name: demo
    url: http://localhost:8097
    auth: {type: header, scheme: Bearer, secret: demo-token}
    prefixes: [/api/]
    agents: [scripts-demo]
```

The key reaches the system and nothing else: not the script, not the journal, not the logs.
