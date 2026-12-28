---
title: Code a model wrote
description: Give generated functions a pool of their own, and try them before they are published.
---

An agent like the reference builder can write the functions of an [integration](/integrations/) in a conversation. The installation runs such code only if you give it a separate pool of runners.

## Turn it on

Name a pool in the [integrations file](/integrations-file/) and start its runners as for any [package script](/scripts/#start-a-runner):

```yaml
scripts:
  pools:
    - {name: generated, agents: []}
owners:
  enabled: true
  generated_pool: generated
```

A version published from an object (`@publish`) marks its functions as written in a conversation. Where a function runs:

| Function | With `generated_pool` | Without it |
|---|---|---|
| of an integration, written by a model | that pool | does not run: `generated_off` |
| of an integration, written by people | that pool | the pools of the agent |
| any other, written by people | the pools of the agent | the pools of the agent |
| any other, written by a model | the publication is refused | the publication is refused |

## Isolate the pool

The runners of this pool take the code of every agent that has such functions.

- Give the pool a host of its own.
- Keep the compose profile of the runner: no capabilities, a read-only root, an empty read-only `/tmp` and an internal network.
- Run it under gVisor: `runtime: runsc` in Docker.

:::caution
Without gVisor the sandbox is the seccomp filter of the runner on the kernel of the host. It keeps a script from the network, the runner and the files of other calls. It does not stop a kernel bug that the allowed calls can reach.
:::

## Try a draft

A scenario that declares the built-in `@trial` offers the model `charter.trial`. It runs the canaries of the draft's integrations, and of the [systems it describes by requests](/package-systems/#say-how-to-try-it), on the access of the object's creator. The model learns:

- the outcome of each call and the statuses of the system;
- the shape of the answer as a JSON Schema, without values;
- for an agent already published, how the canaries of the published version go.

If somebody pastes a key into a conversation with such an agent, the core hides it before the model and the history see it.

With `read` the model asks for one read instead: `{"read": {"function": "tracker.search_issues", "args": {}}}`. It works for any system the draft is connected to, one of the catalog too, before there is a package. The answer has the arguments the function takes, the lists with their paths and lengths, and the shape, so a scenario can [gather](/gather/) by paths that exist. Only a function that reads is called, only in a run the owner of the draft started, and at most five times a run.

In an evaluation nothing is called: the case gives the answer of the trial in `trial`, and the answers of reads under `trial.read` by the name of the function.

### Limits of a trial

| Variable | Default | What |
|---|---|---|
| `CHARTER_TRIAL_CALLS` | `5` | calls of one trial |
| `CHARTER_TRIAL_TIMEOUT` | `60s` | time of the whole trial, under `CHARTER_STEP_TIMEOUT` |

## Publish

A publication from an object with integrations needs a working access of the owner, agreed to its operations. The person who confirms it sees:

- the rights;
- who will see what the agent reads;
- samples of the owner's data, masked.

After that the [canaries](/integrations/#when-an-integration-breaks) watch the published version.
