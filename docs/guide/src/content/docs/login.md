---
title: Log in
description: Let people into the web UI through OpenID Connect or with a platform token.
---

People log in through an OpenID Connect provider, such as Keycloak. Until you have one, the platform team gets into the UI with an API token.

```sh
CHARTER_PUBLIC_URL=https://charter.example.com/
CHARTER_OIDC_ISSUER=https://sso.example.com/realms/main
CHARTER_OIDC_CLIENT_ID=charter
CHARTER_OIDC_CLIENT_SECRET=<secret>
```

## Set up the provider

1. Create a confidential client with the authorization code flow and PKCE.
2. Allow the callback `<CHARTER_PUBLIC_URL>v1/auth/callback`. In the example it is `https://charter.example.com/v1/auth/callback`.
3. Put the groups of a person into the `groups` claim. In Keycloak this is the group membership mapper; a leading `/` is dropped.
4. Set the variables above and restart the core.

The name of a person in Charter is `preferred_username`. A person named like an API token cannot log in.

## Log in with a token

A token named in `CHARTER_PLATFORM` opens the same browser session. Use it before the client of the provider exists, or while the provider is down. It needs `CHARTER_PUBLIC_URL`.

## When access ends

| What happens | What the core does |
|---|---|
| 8 hours without use | the session ends |
| the provider removes or blocks a person | the session ends at the next check. The core takes the groups again every 15 minutes, with the refresh token |
| the provider is down | sessions keep their last groups |
| an administrator removes a person from the organization | the keys the person gave are erased, and their agents stop at those systems. Hand an agent over, and the new owner enters a key |
| a role or a session ends while an event stream is open | the stream notices within 15 seconds |

:::caution
A person blocked at the provider cannot log in, but their agents go on with their keys. Remove the person from the organization in Charter too.
:::

A session lives in the database. The browser holds only its id, in an HttpOnly cookie. A login is bound to the browser that started it.

## Settings

| Variable | What |
|---|---|
| `CHARTER_PUBLIC_URL` | where the browser reaches the core, for example `https://host/charter/`. Empty turns the login to the UI off |
| `CHARTER_OIDC_ISSUER` | the address of the issuer. Empty leaves only the login with a platform token |
| `CHARTER_OIDC_CLIENT_ID`, `CHARTER_OIDC_CLIENT_SECRET` | the client of the core |
| `CHARTER_COOKIE_PATH` | the path of the session cookie. By default the path of `CHARTER_PUBLIC_URL` |

## API

| Request | What |
|---|---|
| `GET /v1/auth/config` | which logins the UI offers. Without `CHARTER_PUBLIC_URL` there are none, and `missing` names the variable |
| `GET /v1/auth/login?return_to=/path` | starts a login |
| `POST /v1/auth/token` | trades a platform token for a session, from the UI only |
| `POST /v1/auth/logout` | ends the session and returns `logout_url` of the provider |
| `GET /v1/me` | who the caller is |

A request with the cookie that changes something must come from the origin of `CHARTER_PUBLIC_URL`, with `X-Charter-Request: 1`.

A session does not open the endpoints of drivers and pipelines: launches, hooks, chat conversations, calls, packages and eval take [API tokens](/access/#api-tokens) only.
