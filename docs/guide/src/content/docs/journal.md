---
title: Journal
description: See what an agent did in each run, what it cost and what went wrong.
---

The journal keeps every run of every agent, step by step. Open it when an agent answered wrong, a run hangs, or you want to know what an agent costs.

## Who sees what

| Caller | Runs |
|---|---|
| the platform team (`CHARTER_PLATFORM`, `CHARTER_PLATFORM_GROUP`) | every run |
| the owner of an agent | the runs of their agents |
| a service token | none |

An owner sees that a run answered another person in a talk with the agent, but not what was said there.

## Find a run

Open the "Journal" tab in the web UI, pick a window and add filters. The usual questions:

| Question | Filter |
|---|---|
| What failed? | errors, or the status `failed` or `invalid` |
| What hangs? | the category stuck |
| What did people dislike? | the polarity negative |
| What does one agent do? | the agent |

The window, the filters, the open run and step and the view of the steps are in the address, so a link opens the same view. The browser remembers your default window.

- Drag over the histogram to zoom into a stretch. Its legend filters by outcome.
- Live mode asks for changes every 10 seconds. It works for windows up to 24 hours and only while the tab is shown.
- New runs wait in an "N new" row while the feed is scrolled, a run is open or live mode is paused.
- A number shows its change against the previous window only past 5%. The color says whether it got better.

## Categories of runs

Each run has one category, taken in this order:

| Category | In the API | Which runs |
|---|---|---|
| stuck | `stuck` | an approval more than 60 seconds past its deadline, or no change of stage and no job for longer than the rescue time |
| running | `running` | any other unfinished run |
| positive, negative, neutral | `positive`, `negative`, `neutral` | the run has a [result or a rating](/run-results/) |
| not successful | `failed` | the run ended with a status other than `ok` |
| a conversation turn | `conversation` | an answer to a message, without a result |
| results not declared | `undeclared` | the agent declares no results |
| no result | `no_outcome` | results are declared, and the run came to none |

## Read a run

A run has stages, and a stage has steps: calls of the model and of tools, the action, the delivery of the answer. Each step has its status, error and time. A model call also has tokens and cost.

The run panel shows the steps as a tree and as a waterfall on one time scale. Selecting a step in one selects it in the other. A stretch without steps longer than 10% of the run, like a wait for approval, is squeezed to a break.

- ↑ and ↓ move between steps, ← and → between runs.
- A run of more than 5000 steps shows its stages, its failed steps with the steps above them, and the last 1000 steps. The sums still cover all steps.
- The usage of a run is the sum over all attempts, failed ones included. It is settled against the total the model driver reports.

### What a step keeps

| Step | Body |
|---|---|
| a model call | what the call added to the conversation and what the model answered |
| a tool call | the arguments and the result |
| an action | the parameters and the answer |
| a delivery | the message |

The run input and the results of tools are kept once, and model calls refer to them. The instructions of a model stage are kept once per text, by hash.

### What the model saw

A model call reads as a chat: what it added, then the answer with its tool calls and reasoning, all as inert text. You can also open the context of the call: the instructions, the run input and the earlier calls of the same attempt with tool results in place.

The context is not the exact request. The answer schema the driver adds, the tool definitions and the text of files are not kept.

## Privacy and retention

Keys, tokens and passwords of the settings are masked before anything is written. Bodies are masked first and clipped after. Every read of a body or a context goes to the audit as `journal.body` or `journal.context`.

To keep no bodies for one agent, write this in its `agent.yml`:

```yaml
spec:
  journal: {bodies: false}
```

| Variable | Default | What |
|---|---|---|
| `CHARTER_JOURNAL_BODIES` | `on` | `off` stops new bodies for the installation |
| `CHARTER_JOURNAL_MAX_BODY` | 256 KiB | the input and the output of one step, each, in bytes |
| `CHARTER_JOURNAL_MAX_RUN_BODIES` | 50 MiB | all bodies of one run, in bytes |
| `CHARTER_JOURNAL_BODY_RETENTION_DAYS` | `30` | after how many days bodies are deleted. `0` keeps them |

- Turning bodies off does not delete the ones already kept: they stay until their retention.
- Retention covers the bodies of every run, those of objects and conversations too. The rows of the steps stay.
- Instructions go a day after that, once no run uses them.
- How long the runs themselves stay is `CHARTER_JOURNAL_RETENTION_DAYS`, described in [Settings](/settings/#how-long-runs-are-kept).

## When a run is recorded in part

| What happened | What you see |
|---|---|
| The bodies of a run went over the limit | the steps go on without bodies, and the run gets one `run.warning` |
| The run has more than 10 000 steps | the journal records the first 10 000 and counts the rest |
| A write of a step did not finish in 2 seconds | the steps of that attempt are no longer written. The run goes on, and the journal notes how many steps it missed |

## Next

- [Results and ratings](/run-results/): say what a good run is and count it.
- [Journal API](/journal-api/): requests, filters and answers.
