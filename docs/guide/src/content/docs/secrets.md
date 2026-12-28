---
title: Secrets
description: Where keys live, how the integrations file names them, and how Vault and Charter keep them.
---

The integrations file never holds a key. It names a secret by reference and says which address its value may go to:

```yaml
secrets:
  - {name: jira-token, ref: "file:jira/token", origin: "https://jira-mcp.example.com"}
```

Values never reach the journal, events, statuses or the model: the core masks them from the start.

## Where a value can live

| Reference | Where the core reads it |
|---|---|
| `env:CHARTER_SECRET_<NAME>` | the environment, or the file named by the same variable with `_FILE` |
| `file:<path>` | a file inside `CHARTER_SECRETS_DIR` |
| `vault:<path>#<key>` | Vault KV v2 |
| `db:<name>` | the database of Charter, encrypted |

## A key for each agent

Put `{agent}` into the reference, and every agent gets its own value. `fallback` in the `auth` of the server names the secret for agents that have none:

```yaml
secrets:
  - {name: gateway-agent-key, ref: "env:CHARTER_SECRET_MCP_AGENT_{agent}", origin: "https://tools-gw.example.com"}
  - {name: gateway-fallback-key, ref: "env:CHARTER_SECRET_MCP__FALLBACK", origin: "https://tools-gw.example.com"}

mcp_servers:
  - name: gateway
    url: https://tools-gw.example.com/mcp
    refs: "*"
    auth: {type: agent_header, header: Authorization, scheme: Bearer, secret: gateway-agent-key, fallback: gateway-fallback-key}
```

The agent `ticket-triage` reads `CHARTER_SECRET_MCP_AGENT_TICKET_TRIAGE`.

## Keep secrets in Charter

Set `CHARTER_SECRETS_KEY` to 32 random bytes in base64. Charter then keeps values in its database under AES-256-GCM. The keys owners enter for their agents need it too. The [installer](/#quick-start) writes one into `.env`, and an upgrade adds it if there is none.

```sh
printf %s "$TOKEN" | agentctl secrets set jira-token   # the value comes from stdin
agentctl secrets delete jira-token
```

Every replica uses a new value within 2 seconds. `GET /v1/secrets` shows the secrets, their status and who set them, but never the values.

To change the key itself, put the old one into `CHARTER_SECRETS_KEY_OLD` and the new one into `CHARTER_SECRETS_KEY`, then run `agentctl secrets rekey`.

:::caution
If you lose the key, the values cannot be read. You will have to set the `db` secrets again. Keep a copy of it, apart from the backups of the database.
:::

## Vault

| Variable | Default | What |
|---|---|---|
| `CHARTER_VAULT_ADDR` | none | turns Vault on. The active node or a balancer: redirects are refused |
| `CHARTER_VAULT_MOUNT` | `secret` | the mount of `vault:` references |
| `CHARTER_VAULT_PREFIX` | `charter` | the path before them |
| `CHARTER_VAULT_TOKEN` | none | a token by value. The core renews it at half of its time to live |
| `CHARTER_VAULT_TOKEN_FILE` | none | the file of Vault Agent. The core reads it every minute and after a 403 |

Use a periodic token or Vault Agent. With a token that cannot be renewed the secrets fail once it expires.

- The core reads values again every 5 minutes. If Vault is down, it keeps the last value.
- When a server refuses a key with 401 or 403, the core reads it again at once, at most once in 10 seconds per reference.
- If the token cannot read the prefix, every secret is an error. This way an agent never goes on the fallback key by mistake.
