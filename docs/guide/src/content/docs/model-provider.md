---
title: Model provider
description: Connect an OpenAI-compatible provider or a Bifrost gateway, choose models by class and set prices.
---

Agents need a model, so this is the first thing to set. Any provider will do that has an OpenAI-compatible `chat/completions` with streaming, the JSON response format and tool calls.

```sh
CHARTER_MODEL_URL=https://api.example.com/v1
CHARTER_MODEL_KEY=<key>
CHARTER_MODEL=my-model
```

`CHARTER_MODEL_URL` is the base address with the version path, as in the OpenAI SDK. A local provider without a key takes any string as the key.

## Provider or gateway

Set one family of variables. With both the core does not start.

| Variables | Where requests go |
|---|---|
| `CHARTER_MODEL_URL`, `CHARTER_MODEL_KEY` | straight to the provider: `<url>/chat/completions` |
| `CHARTER_BIFROST_URL`, `CHARTER_BIFROST_KEY` | to a Bifrost gateway: `<url>/v1/chat/completions`, with `x-bf-*` headers that name the run, the agent and the scenario |

## Models by class

A package names a class of model, such as `fast`, and the installation says which model that is:

```sh
CHARTER_MODEL=my-model
CHARTER_MODEL_CLASSES={"fast":"my-small-model","reasoning-light":"my-model"}
CHARTER_MODEL_PARAMS={"reasoning-light":{"max_tokens":16384,"temperature":0.2}}
```

| Variable | What |
|---|---|
| `CHARTER_MODEL` | the model for classes `CHARTER_MODEL_CLASSES` does not name. Without that map, for every class |
| `CHARTER_MODEL_CLASSES` | the model of each class |
| `CHARTER_MODEL_PARAMS` | request parameters of each class |
| `CHARTER_MODEL_WINDOWS` | the context window of each class in tokens, for example `{"fast":128000}`. `"*"` is for the other classes. With fallbacks behind a gateway give the smallest window. It sets [how much of a conversation](/conversations/#what-the-agent-gets) an agent remembers and [how much of the files](/attachments/#what-the-model-gets) it reads at once |

## Prices

`CHARTER_MODEL_PRICES` gives USD per 1M tokens. The key is `provider/model`, `provider` or, for a direct provider, the name of the model:

```sh
CHARTER_MODEL_PRICES={"my-model":{"input":3,"cached_input":0.3,"output":15}}
```

A call without a price has no cost in the record of the run: `null`, not 0. A call that ends without usage has an unknown cost.

## Timeouts

| Variable | Default | Range | What |
|---|---|---|---|
| `CHARTER_MODEL_IDLE_TIMEOUT` | `120s` | `10s` to `30m` | how long the stream of an answer may go without a part before the call is cut |
| `CHARTER_STEP_TIMEOUT` | `10m` | `1m` to `2h` | how long one step of a run may take, calls to the model included |

Raise `CHARTER_STEP_TIMEOUT` for agents whose model reads and thinks for long, for example to `30m` for a review of a large document. It also limits a tool call (`call_timeout` of a server), which gets a minute less.

## When a call fails

| What happened | What the core does |
|---|---|
| The gateway timed out, or the stream broke or went silent | repeats the step once, then fails the run with the cause |
| The provider refused the request itself, for example with 400 | fails the run at once |
| Another error | tries the step up to 5 times |

The core always asks for a stream (`stream: true`). A provider that answers that with 400 fails every run.
