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
