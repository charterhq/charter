---
title: People and rights
description: Who sees which agents, how to give roles and hand agents over, and what API tokens may do.
---

Every agent has one owner, and people see only what is theirs. Use this page to give someone a role, hand an agent to another person or issue a token for CI. How people get in is on [Log in](/login/).

```sh
agentctl accounts list                             # accounts, their role and last login
agentctl accounts platform <account-id>            # give the platform role
agentctl agents transfer ticket-triage <account-id>
```

## Accounts and owners

A person gets an account at the first login. Its key is the issuer and `sub` of the provider; the name and the email follow the provider at every login.

| Agent | Owner |
|---|---|
| published from a draft | whoever created the draft |
| published with a platform token | the account in `agentctl publish --owner <account-id>` |
| installed with `agentd apply`, or older than accounts | the service account of the platform |

Names of agents are global: the first agent takes the name.

## Who sees what

| Who | Sees | May |
|---|---|---|
| the owner of an agent | the agent and everything of it: runs, the journal, objects, its access in the registry of integrations | pause, stop and start it, except past a switch of an administrator; answer all its approvals |
| a person with a role on an object | that object and nothing else of its agent | what the role allows |
| an administrator of the organization | every agent of the organization | change them, transfer them, grant connections |
| the platform team | the same in the default organization, and the installation | also give the platform role, bind tokens, manage secrets and integrations |

Colleagues talk to an agent once its owner [opens it](/manage-agents/#open-an-agent-to-colleagues). It gives them the chat and their own talks, and nothing else of this table.

An owner does not see what other people said to the agent in their own talks.

Someone else's agent, run, object or approval answers `404 not_found`, the same body as one that does not exist. This is checked before its state. A filter by someone else's agent gives an empty list.

An approval in a chat has its buttons there. The owner of the agent and administrators may also answer it in Charter.

### Roles on objects

Roles belong to accounts. Add a person by account id, or by a name only one account has. Otherwise the answer is `422 unknown_person` or `422 ambiguous_person`.

## Give the platform role

| Way | How to take it back |
|---|---|
| `agentctl accounts platform <account-id>` | the same with `--revoke` |
| membership in the OIDC group of `CHARTER_PLATFORM_GROUP` | at the provider |

The first person who logs in to a new installation gets the platform role and administers the organization. Log in yourself right after the installation, before you give the address to others. With `CHARTER_PLATFORM_GROUP` set nobody gets the role this way: the provider says who has it.

Later give the role to more people, or to another person who then takes it from you. Nobody gives it to themselves or takes it from themselves.

`agentctl accounts list` marks accounts with no login for 30 days or more, with the number of days.

## Hand an agent to another person

```sh
agentctl agents transfer ticket-triage <account-id>
```

An administrator does this. The new owner has to be a member of the same organization. The former owner keeps no role on the objects of the agent. Its [connections to systems](/connect-system/#what-the-owner-should-know) and proved channels are removed, so the new owner connects their own.

## API tokens

Drivers, CI and `agentctl` call the API with bearer tokens from `CHARTER_API_TOKENS`. What a token may do depends on its kind:

| Token | Acts as | May |
|---|---|---|
| platform: its name is in `CHARTER_PLATFORM` | the service account | do what the platform team may, and give the first platform role |
| with an owner | the account of its owner, from the next request | see, publish and evaluate the agents of the owner and hand runs to them. It cannot confirm a publication from a draft |
| service: any other | nobody | hand runs to agents of the service account and to agents listed for it, and read those runs. Everything else is `403` |

```sh
agentctl tokens owner ci-support <account-id>          # the token acts as this account
agentctl tokens owner ci-support --clear               # it is a service token again
agentctl tokens agents alerts --add ticket-triage      # one more agent for a service token
```

## Settings

| Variable | What |
|---|---|
| `CHARTER_API_TOKENS` | `name:token` pairs |
| `CHARTER_PLATFORM` | names of API tokens of the platform team. Names of people here give nothing |
| `CHARTER_PLATFORM_GROUP` | an OIDC group whose members have the platform role too, besides those given it in Charter |
