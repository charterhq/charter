---
title: Start an agent
description: Start a scenario by an event, a schedule, a call, a message or another run, and choose where the answer goes.
---

A scenario says what kind of thing starts it. A connection says where that comes from for one team, and where the answer goes. So one agent serves several teams, each with its own events and channels.

## Connect a team

The scenario names a logical source in `scenario.yml`:

```yaml
spec:
  triggers:
    - {type: event, source: alerts}
    - {type: schedule, source: smoke, schedule: "0 9 * * *"}
```

The connection of the team, `connections/<team>.yml`, binds the sources:

```yaml
spec:
  scenarios: [triage]
  triggers:
    alerts: {receiver: alertmanager}
    smoke: {schedule: "CRON_TZ=Europe/Berlin 0 9 * * *", input: {probe: true}}
  channels: {reply: support-triage, shadow: support-triage-shadow}
  status: active
```

A source the connection does not list does not start the agent for that team.

| Field | What |
|---|---|
| `scenarios` | the scenarios this team uses |
| `triggers.<source>.receiver` | the format of the events: `raw` by default, or `alertmanager` |
| `triggers.<source>.schedule`, `input` | the cron of the team and the input of the run. A schedule brings nothing else: without `input` the run gets an empty object, and a package whose input does not match `input_schema` does not load |
| `channels.reply` | the channel ID where answers go when the launch came from no thread |
| `channels.shadow` | the channel ID for answers in shadow |

| `status` | What runs |
|---|---|
| `active` | everything |
| `shadow` | the agent answers to the shadow channel only. No action runs unless its access says [`in_shadow`](/agent-rights/#shadow-and-evaluations) |
| `paused` | nothing starts |

## Ways to start

| Trigger type | How it reaches the core |
|---|---|
| `event` | `POST /v1/hooks/{agent}/{connection}/{source}` with a bearer token and a body in the format of the receiver. Or a [webhook](/webhooks/) with a key of its own |
| `schedule` | the core starts it by the cron |
| `call` | `POST /v1/agents/{agent}/scenarios/{scenario}/call?connection=&wait=` or `agentctl call` |
| `message` | a channel sends it, see [Conversations](/conversations/); or `agentctl say` |
| `run` | another scenario of the connection ended well |
| `object` | a person presses a button on an [object](/objects/) |

The answer goes to the thread the launch came from, or else to `channels.reply`.

### By a schedule

Every minute the leader of the job queue (River) starts what was due in the last 10 minutes, each occurrence once. A cron without `CRON_TZ` is read in the zone of `CHARTER_SCHEDULE_TZ`, UTC by default.

### By a call

```sh
echo '{"probe": true}' | agentctl call alert-triage triage support - 2m
```

With `wait`, up to `5m`, the answer has the status and the output of the finished run.

## Start one scenario after another

```yaml
spec:
  triggers:
    - {type: run, source: review}
```

This scenario starts when a run of `review` in the same connection ends with the status `ok`. It gets the same event and the same object, so one button may start a chain. The connection enables both scenarios and does not bind this source. A run that failed starts nothing.

## Start a scenario from a conversation

A conversation about an object may start scenarios with a trigger of type `object`. List them in the scenario a message starts:

```yaml
spec:
  triggers:
    - {type: message, source: requests}
  starts: [critique]
```

1. The model sees the scenarios in `object.actions` of its input, with their state.
2. When the person asks for one or agrees, the model names it in a field the core adds to its output.
3. The scenario starts in the transaction that saves the `state_ops` of the answer. It starts on behalf of the person, by the same rules as the button.
4. A card in the answer tells how each one ended.

A scenario with an `action` cannot be in `starts`: people start it themselves. In an evaluation nothing starts, and the check `{starts: [critique]}` compares [what would](/evaluate/#checks-of-a-case).

### Fields that belong to the core

Fields of the output whose names begin with `_charter_` belong to the core. Through them the model also names a conversation and an object created without a title, once it is clear what they are about. A name people gave stays.
