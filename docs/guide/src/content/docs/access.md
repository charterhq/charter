---
title: People and rights
description: Log in, accounts, owners and API tokens.
---

Drivers, CI and `agentctl` call the API with bearer tokens from `CHARTER_API_TOKENS`. People log in through OpenID Connect (Keycloak or another provider): the code flow with PKCE, the core is a confidential client.

| Variable | Meaning |
|---|---|
| `CHARTER_PUBLIC_URL` | where the browser reaches the core, e.g. `https://host/charter/`; empty turns the UI login off. The callback is `<CHARTER_PUBLIC_URL>v1/auth/callback` |
| `CHARTER_OIDC_ISSUER` | issuer URL, e.g. `https://sso.example.com/realms/main`; empty leaves only the platform token login |
| `CHARTER_OIDC_CLIENT_ID`, `CHARTER_OIDC_CLIENT_SECRET` | the client of the core |
| `CHARTER_COOKIE_PATH` | path of the session cookie; by default the path of `CHARTER_PUBLIC_URL` |
| `CHARTER_PLATFORM` | names of API tokens of the platform: they see and change everything; names of people here give nothing |
| `CHARTER_PLATFORM_GROUP` | an OIDC group whose members have the platform role too, besides the role given in the core |

A person is `preferred_username`; groups come from the `groups` claim (Keycloak's group membership mapper, a leading `/` is dropped). A session lives in the database, the browser holds its id in an HttpOnly cookie; it ends after 8 hours without use, and every 15 minutes the core takes the groups again with the refresh token, so a person removed or blocked at the provider loses access; while the provider is down sessions keep their last groups. An open event stream checks the session and the role again every 15 seconds. A login is bound to the browser that started it, and a person named like an API token cannot log in. A request with the cookie that changes something must come from the origin of `CHARTER_PUBLIC_URL` with `X-Charter-Request: 1`. Endpoints of drivers and pipelines (launches, hooks, chat conversations, calls, packages, eval) take bearer tokens only. Waits of chat conversations are answered with the chat buttons.

A platform token may also trade its bearer token for the same browser session (`POST /v1/auth/token`, from the UI only): a way into the UI before the provider client exists or while the provider is down. `GET /v1/auth/config` says which logins the UI offers (without `CHARTER_PUBLIC_URL` none, and `missing` names the variable), `GET /v1/auth/login?return_to=/path` starts a login, `POST /v1/auth/logout` ends it and returns the provider's `logout_url`, `GET /v1/me` says who the caller is.

### Accounts and owners

A person has an account from the first login, keyed by the issuer and `sub` of the provider; the name and the email follow the provider at every login. Every agent has one owner, an account: a new agent belongs to whoever created the draft it was published from, or to the owner a platform token names (`agentctl publish --owner <account-id>`); agents from before accounts and those `agentd apply` installs belong to the service account of the platform. Agent names are global: the first takes a name.

What a caller sees is one scope. An owner sees their agents and everything of them, except what other people said to an agent in their own talks: runs, the journal, objects, their access in the registry of integrations; pauses, stops and starts them (not past a switch of the platform) and answers every wait of them. A person with a role on an object sees that object and nothing else of its agent. The platform sees and changes everything: it hands an agent to another account (`agentctl agents transfer <agent> <account-id>`, the former owner keeps no role on its objects), grants connections, and gives the platform role to people (`agentctl accounts platform <account-id> [--revoke]`; nobody gives it to themselves or takes it from themselves, a role from `CHARTER_PLATFORM_GROUP` is taken away at the provider). Someone else's agent, run, object or wait answers `404 not_found`, the same body as one that does not exist, checked before its state; a filter by someone else's agent answers empty. `agentctl accounts list` shows the accounts with their role and the days since the last login. Roles on objects belong to accounts: a person is added by account id or by a name only one account has (`422 unknown_person`, `ambiguous_person`).

| Bearer token | Acts as | May |
|---|---|---|
| platform (`CHARTER_PLATFORM`) | the service account | everything; gives the first platform role to a person |
| with an owner (`agentctl tokens owner <name> <account-id>`, `--clear`) | the account of its owner, from the next request | see, publish and evaluate the owner's agents and hand runs to them; not confirm a publication from a draft |
| service (any other) | nobody | hand runs to agents of the service account and to agents listed for it (`agentctl tokens agents <name> --add <agent>`), read back the runs it handed in; nothing else (`403`) |

A delivery id is kept per agent; a repeated delivery tells its run only to whom it is visible.
