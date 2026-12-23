---
title: Check a result
description: Send a wrong answer back to the model, find made-up quotes and build the text of an action from data.
---

The output schema says what shape a result has. Checks say whether it makes sense: the queue fits the category, the quote is real. They run after the schema and before anybody sees the answer.

## Add checks

Name a template in `scenario.yml`:

```yaml
spec:
  checks: {template: checks.tmpl}
```

The template prints one problem per line, and nothing when all is well:

```text
{{- if and (eq .output.queue "billing") (ne .output.category "billing") }}queue billing takes billing tickets only, the category is {{ .output.category }}
{{ end -}}
{{- with quote .output.reason "input" }}warning: the reason does not quote the ticket ({{ . }})
{{ end -}}
```

It is written like the response template. `where field value list` keeps the items of a list whose field has the value.

| The template prints | What the core does |
|---|---|
| nothing | goes on with the result |
| a line | sends the answer back to the model with the problems, up to two times. A third failure makes the run invalid |
| a line that starts with `warning: ` | writes it to the journal and goes on |

## Check that a quote is real

`quote` searches a text of the result in what the model got in this run:

```text
{{ quote .output.reason "input" }}
{{ quote .output.rule "knowledge" }}
{{ quote .output.text "tracker.get_issue" (source "wiki.get_page" "id" .output.pages) }}
```

| Where to search | What it covers |
|---|---|
| `"input"` | the input of the run |
| `"knowledge"` | the knowledge and the skills |
| `"tracker.get_issue"` | every answer of this function |
| `(source "wiki.get_page" "id" .output.pages)` | the answers to calls whose argument `id` is one of these values |
| nothing named | everything the model got |

| Answer | What it means |
|---|---|
| `""` | the quote is there |
| `other_source` | it is in another source of the run |
| `not_found` | it is nowhere |
| `unverifiable` | the answer it should be in was cut, or the quote has no letters or digits |

Only letters and digits are compared. Case, diacritics, JSON escapes, HTML entities and tags do not matter.

What the model read is kept until the run is recorded, up to `CHARTER_RUN_SOURCES_MAX_BYTES` (4 MiB by default). If the core asks the model again, it gets the same material as already read.

## Count findings in the journal

```yaml
spec:
  checks: {template: checks.tmpl, count: {items: findings, by: severity}}
```

The event of each check then says how many items of `findings` have each `severity`. `items` is an array of the result.

## Build the text of an action

Let the model give data and a template write the text people read:

```yaml
spec:
  action_render: [{field: body, template: comment.tmpl}]
```

The core draws the field `body` of the action arguments from the result.

`{{ thread }}` belongs to the [response template](/conversations/#cut-a-long-answer). In checks or in `action_render` it fails `validate`.
