---
title: Knowledge, skills and parameters
description: Give an agent facts, instructions and settings that differ by team.
---

An agent gets three kinds of material besides its instructions. All of them are files or values of the package, so a version always has the same ones.

| | What it is | Example |
|---|---|---|
| Knowledge | facts the model reads as data | who is on duty, a list of products |
| Skill | instructions the model follows | how to review a requirement |
| Parameter | a value a team sets | the queues of the team |

## Add knowledge

Put the file under `knowledge/` and name it in `agent.yml`:

```yaml
spec:
  knowledge: [{path: knowledge/people.yml}]
```

Write the same line in a connection when only one team needs the file. The core does not read knowledge from other repositories.

Knowledge and skills together take up to 256 KiB per agent. If you have more, give the agent a tool that searches it.

## Add a skill

A skill is a folder of the package with a `SKILL.md`:

```yaml
spec:
  skills: [{path: skills/review, files: [SKILL.md, reference.md]}]
```

Without `files` the model gets `SKILL.md` alone. Scripts in the folder do not run by themselves, and `validate` says so. To run one, declare it as a [function](/scripts/).

`metadata.version` in the front matter of `SKILL.md` is the version its owner gives:

```markdown
---
metadata:
  version: "1.4"
---
```

The journal shows which skills of which version a run had. It shows this version apart from the version of the package or the tag, and so does the publish summary.

### A skill from a git repository

A skill may live in a repository of its owner. The platform team names the repository in the [integrations file](/integrations-file/):

```yaml
secrets:
  - {name: skills-read, ref: "file:git/skills-read", origin: "https://git.example.com"}

skill_sources:
  - name: team-skills
    url: https://git.example.com/qa/skills.git
    auth: {type: basic, username: reader, secret: skills-read}
    agents: [req-review]
```

The secret is bound to the origin of the repository, as the keys of servers are. The package then names the folder and the tag:

```yaml
spec:
  skills: [{source: team-skills, path: skills/req-review, version: v0.4.0}]
```

The core fetches the folder when a new version of the package is published and keeps a snapshot with the commit. Runs, replicas and a repeated publication of the same version never read git.

| What happened | What the core does |
|---|---|
| The tag was moved to another commit | refuses the publication: `409 skill_moved` with both commits |
| Git does not answer, and there is a snapshot | warns and uses the snapshot |

To get past a moved tag, name a new tag. Or the platform team forgets the snapshot, and the next publication fetches the folder again:

```sh
agentctl skills forget <source> <path> <tag>
```

## Add parameters

A scenario declares its parameters as JSON Schemas:

```yaml
spec:
  params:
    queues:
      type: array
      items: {type: string}
      default: [l1, l2]
    language: {type: string}
```

A connection sets the values of its team, and they are checked against these schemas:

```yaml
spec:
  params: {language: English, queues: [billing]}
```

A parameter without a default, like `language` here, has to be set by every connection that enables the scenario. The response template sees the values as `.params`.

## Change the model settings of a scenario

An agent has one model, `spec.model` in `agent.yml`. A scenario may change its parameters. For example, where speed matters more than depth:

```yaml
spec:
  model_params: {reasoning: low}
```

`model_params` goes over `spec.model.params` key by key.

## What the model gets, in order

1. The persona.
2. The instructions of the scenario.
3. The skills.
4. The knowledge of the agent.
5. The knowledge of the connection.
6. The parameters.
