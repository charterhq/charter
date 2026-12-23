# Contributing to Charter

Thanks for taking the time to help. Bug reports, ideas, docs fixes and code are all welcome.

## Before you start

- **Bugs**: open an issue with the steps to reproduce. Search existing issues first.
- **Security issues**: never in public issues, see [SECURITY.md](SECURITY.md).
- **Larger changes**: open an issue before writing code, so we agree on the approach and you don't lose work.

## Development setup

Requirements: Go (the version in `go.mod`), Docker, Node 22 for the web UI.

```sh
docker compose -f deploy/compose/dev.yml up -d --wait
export CHARTER_TEST_DATABASE_URL='postgres://charter:charter@localhost:55432/charter?sslmode=disable'
make lint
make test
```

Without `CHARTER_TEST_DATABASE_URL` the tests that need the database are skipped. A test gets a copy of a migrated database, `charter_template_<digest of the migrations>`, which stays in the cluster for the next run; every change of the migrations leaves one more. Drop those you no longer need with `DROP DATABASE`. For the web UI (Node 22), run `npm ci`, `npm test` and `npm run build` in `web/`. `make web` builds it into `internal/webui/dist`, the next `go build` embeds it, agentd serves it at `/ui/`. `make web-dev` runs it with hot reload against agentd on `CHARTER_DEV_API` (default `http://localhost:8080`). To log in locally, start Keycloak with `docker compose -f deploy/compose/dev.yml --profile oidc up -d --wait` (realm `charter`, users `jane.doe`, `john.roe`, `pat.lee`, the password is the name) and run agentd with the variables in the header of `deploy/compose/dev.yml`.

## Pull requests

1. Branch from `main` and keep the change focused on one thing.
2. Add or update tests for behaviour changes. `make lint`, `make test` and the web build must pass; CI runs the same.
3. Write the commit message as one line in English that says what changes, in the style of `git log`.
4. A new dependency must have a permissive license (MIT, BSD, Apache-2.0, ISC and the like). GPL-family licenses are not accepted, they would block dual licensing. Code copied from another project goes into [THIRD_PARTY.md](THIRD_PARTY.md) with its source and license.
5. Fill in the PR template. A maintainer reviews it, and CI must be green before merge.

## Changes of the database

While an installation is updated, the core of the release before works next to the new one on the schema of the new one, and people go back to it when something is wrong. So:

- **Add in any release, remove later.** A new table, a column with a default or one that may be `NULL` can come at any time. First a release stops using the old one; the migration that removes it comes two weeks after that release at the earliest. A rename is an addition and a removal.
- **The migration that removes raises the oldest supported schema** to the number of the last migration of the release that stopped using what is removed: in `core_schema.oldest`, with an `UPDATE` in the migration, and in `migrations.Oldest`. If that release has no migration of its own, give it an empty one: releases are told apart by migrations. A core that knows less then refuses to start (`schema_too_new`), and the migration refuses to run while such a core is at work (`core_too_old`).
- **An update of River that brings migrations of its queue** raises it too, to a migration of the same change: `TestQueueSchema` reminds of it.
- **A migration waits 10 seconds for a lock**, steps back and tries again, 10 times: the core at work goes on in between. So a migration changes one busy table per transaction and may be run again from its start. An index on a table with data is built in a Go migration with `concurrently`, which has no such bound.
- **A new kind of job goes to a new queue**, which the core of the release before does not listen to.
- **A new state of a run** is first read by a release and written two weeks after it.

CI checks the release before and the oldest supported one: their tests on the new schema, their core next to the new one, their runner with the new core and the other way round. To run it yourself (needs `psql` and the tags of git): `.github/neighbor.sh tests previous`, `together` and `runners`. A test that says nothing about a later schema goes to `.github/neighbor-skip.txt` with the reason; any other failure means that the migration has to change.

## AI-assisted contributions

Using AI tools is fine. You are responsible for every line you submit: understand it, test it, and say in the PR description if a substantial part was generated.

## License

Charter is licensed under the [GNU AGPL v3](LICENSE). On your first pull request a bot asks you to sign the [Contributor License Agreement](CLA.md) by replying with one comment, and it covers your later pull requests too. You keep the copyright in your work; the CLA lets the maintainer also offer Charter under other terms, such as a hosted version, while the code stays open under the AGPL. Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
