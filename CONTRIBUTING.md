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

Without `CHARTER_TEST_DATABASE_URL` the tests that need the database are skipped. For the web UI (Node 22), run `npm ci`, `npm test` and `npm run build` in `web/`. `make web` builds it into `internal/webui/dist`, the next `go build` embeds it, agentd serves it at `/ui/`. `make web-dev` runs it with hot reload against agentd on `CHARTER_DEV_API` (default `http://localhost:8080`). To log in locally, start Keycloak with `docker compose -f deploy/compose/dev.yml --profile oidc up -d --wait` (realm `charter`, users `jane.doe`, `john.roe`, `pat.lee`, the password is the name) and run agentd with the variables in the header of `deploy/compose/dev.yml`.

## Pull requests

1. Branch from `main` and keep the change focused on one thing.
2. Add or update tests for behaviour changes. `make lint`, `make test` and the web build must pass; CI runs the same.
3. Write the commit message as one line in English that says what changes, in the style of `git log`.
4. A new dependency must have a permissive license (MIT, BSD, Apache-2.0, ISC and the like). GPL-family licenses are not accepted, they would block dual licensing. Code copied from another project goes into [THIRD_PARTY.md](THIRD_PARTY.md) with its source and license.
5. Fill in the PR template. A maintainer reviews it, and CI must be green before merge.

## AI-assisted contributions

Using AI tools is fine. You are responsible for every line you submit: understand it, test it, and say in the PR description if a substantial part was generated.

## License

Charter is licensed under the [GNU AGPL v3](LICENSE). On your first pull request a bot asks you to sign the [Contributor License Agreement](CLA.md) by replying with one comment, and it covers your later pull requests too. You keep the copyright in your work; the CLA lets the maintainer also offer Charter under other terms, such as a hosted version, while the code stays open under the AGPL. Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
