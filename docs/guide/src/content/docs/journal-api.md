---
title: Journal API
description: Requests, filters, answers and errors of the journal.
---

Use the API to build a report or to watch runs from your own tool. It shows the caller the same runs as the [journal](/journal/) in the web UI.

This request returns the failed and invalid runs of the last 24 hours, without those of the agent `builder`:

```http
GET /v1/journal/runs?period=24h&status=failed,invalid&agent!=builder
```

## Requests

| Request | What it returns |
|---|---|
| `GET /v1/journal/runs` | the runs of the window, newest first |
| `GET /v1/journal/runs/{id}` | a run with its steps |
| `GET /v1/journal/runs/{id}/steps/{seq}/body` | the body of a step |
| `GET /v1/journal/runs/{id}/steps/{seq}/context` | what a model call saw |
| `GET /v1/journal/runs/{id}/neighbors` | up to 5 runs before and 5 after, of the same conversation or, without one, of the same object |
| `GET /v1/journal/facets` | the values of each field with their counts, over the window and the other filters |
| `GET /v1/journal/stats` | the numbers of the window and of the one before it |
| `GET /v1/journal/histogram` | the runs by time |

`GET /v1/runs/{id}` is outside of the journal. Its `usage` is the sum over all attempts of the run. A run that [changes other systems](/actions/) has `actions` there, each with its `state` and `reason`, and `changes_done` of `changes_total`.

## Window

| Parameter | What |
|---|---|
| `period` | `15m`, `1h`, `24h`, `7d`, `30d` or `90d`. Without a window it is `24h` |
| `from`, `to` | times in RFC 3339, in place of `period` |
| `tz` | the time zone of the columns of the histogram, UTC by default |

## Filters

The fields are `status`, `category`, `agent`, `scenario`, `connection`, `trigger`, `model`, `polarity`, `outcome` and `outcome_source`. The platform team also has `owner`.

| You write | You get |
|---|---|
| `status=failed,invalid` | runs with one of the values |
| `agent!=builder` | runs without the value |
| `trigger=-` | runs that have no value. A facet gives such a value as `""` |
| `error=true` | runs with a failed step or a status other than `ok` |

The values of `category` are in [Categories of runs](/journal/#categories-of-runs).

## Pages and updates

- `limit` is from 1 to 200, 50 by default.
- `cursor` takes `next_cursor` of the page before.
- `since` returns only what changed after that time, together with the stuck runs. It works for windows up to 24 hours and without `cursor`.

## A run with many steps

A run of more than 5000 steps comes with `steps_truncated`: its stages, its failed steps with the steps above them and the last 1000. The sums cover all steps.

## Body of a step

| `state` | What it means |
|---|---|
| `stored` | the body is here |
| `expired` | it was deleted after its retention |
| `none` | the step never had one |

Each read is recorded in `audit` as `journal.body`.

## Context of a model call

The answer has the instructions, the run input and the calls of the same attempt, with tool results in place. It is up to 2 MB. When it is over, older calls go first.

- The run input is masked and clipped by `CHARTER_JOURNAL_MAX_BODY`. It comes only while the body of the first call of that stage is kept.
- `partial` is always `true`: the answer schema the driver adds, tool definitions and the text of files are not kept.
- Each read is recorded in `audit` as `journal.context`.

## Numbers

`stats` compares the window with the window of the same length before it:

- runs, finished and ok;
- p50 and p95 of the duration, without the wait for an approval;
- tokens, and the cost with the number of runs whose price is unknown;
- stuck runs;
- the counts and sums behind the [numbers of the benefit](/run-results/#the-numbers-in-the-journal).

`retention_days` says how long runs are kept.

## Histogram

`group` is `status` (the default), `category` or `agent`. Empty columns come too.

| Window | Column |
|---|---|
| up to 2 hours | a minute |
| up to a day | 10 minutes |
| up to 7 days | an hour |
| up to 90 days | a day, from the local midnight of `tz` |
| longer | a week |

## Errors

| Status | When |
|---|---|
| 400 | a wrong window, filter, cursor or limit; `code` names which |
| 403 `content_closed` | the run answers in a talk of another person |
| 404 | there is no such run or step, or the caller may not see it |
| 409 `not_model_call` | the context of a step that is not a model call |
| 503 `unavailable` | the database is busy; try again |

The journal reads through a pool of connections of its own, so heavy reports do not take connections from the runs.
