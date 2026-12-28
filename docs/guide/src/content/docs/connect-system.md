---
title: Connect a system
description: Add a system to the installation, then connect an agent to it with a key of its owner.
---

There are two steps. The system is added once: by its address in the interface, or in the [integrations file](/integrations-file/). After that every owner connects their agent to it with a key of their own.

## Add a server from the catalog

An administrator opens **Settings**, **Integrations**. Under **Can be added** are the official MCP servers of well-known services: GitHub, Linear, Notion, Sentry, Slack and others. Charter knows their addresses and which header takes the key.

1. Choose a service and enter a key. **Where to get a key** opens the page of the service about it. For most of them you can [sign in](#sign-in-instead-of-a-key) instead, and that stands first.
2. Charter shows what the server can read and change.
3. Press **Add**.

Some services ask for more: Datadog for a region, Plane for a workspace, Close for what the key may do. A few let you in without a key.

n8n, GitLab Self-Managed, Mattermost, YouTrack and Home Assistant have an MCP server inside. Enter the address you open them at in the browser, and Charter adds the path. You can add several of them, each with its own name. If yours is in a private network, Charter asks before it goes there.

Some services want something done on their side first: an administrator there turns MCP on or lets Charter in. The form says so.

The list comes with the release and needs no internet to be shown.

## Add an MCP server by its address

An administrator opens **Settings**, **Integrations** and presses **Add your MCP**. No file and no restart is needed.

1. Enter a name, the address of the server and a key. The key goes in `Authorization: Bearer`; another header is under **More**.
2. If the address is private or has no https, Charter asks before it goes there. Who may allow it is set by [`CHARTER_PRIVATE_ADDRESSES`](/integrations/#installation-settings).
3. Charter shows what the server can read and change, by the server's own word, and whether it refused a wrong key.
4. Press **Add**. The server and the key are kept together.

When there are several people in the organization, the form asks who can connect: only you, or everybody with their own key. A server that takes a wrong key too stays with the key of one person.

A server that takes no pasted key says so, and the form offers to [sign in](#sign-in-instead-of-a-key).

A server that asks for no key is added with **Without a key**. Everybody in the organization can connect it, and all agents act there as one account: the server does not know who comes, only the journal of Charter does. Each owner still allows what their agent may do.

The address of a server does not change later: remove the server and add it anew. Removing it erases every key to it.

For Charter in Docker, `localhost` is the container of Charter itself. Use the name of the service or `host.docker.internal`.

## Sign in instead of a key

Many services let a person sign in on their own page, so there is no key to look for. Press **Sign in**, allow Charter on the page that opens in a new tab and go back to Charter. The form goes on by itself.

What comes of it stands among your keys and works like one: it serves any of your agents, and you allow each of them apart.

- Charter renews the access by itself, also for an agent that works once a month.
- If the service lets you in no more, the key says **Sign in again**. The bot writes to you too if you confirmed your direct messages with it for one of the agents. After you sign in to the same account, what you allowed holds.
- Some services end every sign-in after a while, Notion after 180 days. The bot reminds you a week before.
- Deleting the key erases the access in Charter, and Charter asks the service to end it too. You are told what the service said. If it did not confirm, remove Charter from the connected applications there.
- If you have another key by the same sign-in, the service is not asked until you delete the last one: some services end all of them at once.
- The service is asked too when an administrator takes the key back, removes the system, or removes the person from the organization.

Where people open Charter decides how they come back from the page of the service:

| `CHARTER_PUBLIC_URL` | What happens |
|---|---|
| `https://…`, also inside a private network | the browser comes back by itself |
| `http://127.0.0.1:…` or `http://localhost:…` | the browser comes back by itself |
| `http://` and another address, such as a server at home | the last page does not open. Copy its address from the browser and paste it into the form |

Systems of the integrations file take keys only.

### A service that wants an application

Slack lets in only an application your organization made there. An administrator makes it once, and after that everybody just signs in with an account of their own.

1. In **Settings**, **Integrations** choose Slack. The form has a link that opens Slack with the application filled in: the address of Charter, the rights and the rest.
2. Create it in your workspace and copy the Client ID and the Client Secret into the form.
3. Press **Sign in**. The application is kept only when you come back signed in, so a mistake in the secret breaks nothing.
4. Press **Add**.

The form also has a picture for the application, so that people see whom they let in.

Charter never shows the secret again and sends it to that service only. An application of Slack works in one workspace.

Slack sends the browser back to `https://` only. If Charter is opened by `http://`, also on your own computer, the last page does not open: copy its address and paste it into the form.

An MCP server you add by its address may want an application too. The form then shows the address to enter there as the redirect URL, and takes the Client ID and the Client Secret.

To change it later, open the system and choose **Application** in its menu:

- a new secret of the same application: nobody signs in again, and agents that waited go on;
- another application: those who signed in by the old one stay with it until they sign in again;
- Charter moved to another address: add the new address to the application and sign in, the secret is not asked for.

If the service stops accepting the application, agents wait and the page of the system says so to administrators.

The rest of this page is for the file.

## 1. Describe the system

### Jira, from the library

Charter has the requests for Jira built in. Name the functions agents may use:

```yaml
systems:
  - name: jira
    connector: jira
    variant: cloud          # or server
    own_address: true       # each owner enters the address of their Jira
    functions: {get_issue: {}, search_issues: {}, assign_issue: {}}
```

A function the list does not name is not there, so an update of Charter opens nothing by itself.

### A system with an MCP server

Give the address of the server, what the person enters and what each function does:

```yaml
systems:
  - name: tracker
    title: Tracker
    mcp: {url: "https://mcp-tracker.example.com/mcp"}
    addresses: ["https://tracker.example.com"]
    auth:
      hint: "Profile, access tokens"
      fields: [{name: key, secret: true}]
      headers: [{name: X-Tracker-Token, value: "{key}"}]
    check: {function: list_projects, args: {limit: 1}, expect: "$[0].key"}
    functions:
      list_projects: {title: "List projects", effect: read}
      get_issue: {title: "Read an issue", effect: read}
      assign_issue: {title: "Assign an issue", effect: change, expect: "$.issue.key",
                     args: {issue_key: "the key of the issue", assignee: "the login of the person"}}
```

- `check` is the call that proves a key works.
- `effect` separates reading from changing. A change always goes through the owner.
- `expect` is the path in the answer that says the change is done.

### Every function of a server

With `tools: all` the functions you did not describe may be used too:

```yaml
systems:
  - name: tracker
    mcp: {url: "https://mcp-tracker.example.com/mcp"}
    tools: all
    functions:
      list_projects: {title: "List projects", effect: read}
      assign_issue: {title: "Assign an issue", effect: change, undo: true, target: issue_key, expect: "$.issue.key"}
      # closed, whatever the server offers
      rewrite_page: {title: "Rewrite a page", effect: change, allowed: false, reason: "the server loses pictures"}
      # open without one argument: it names a file on the disk of the server
      update_issue: {title: "Change the fields of an issue", effect: change, expect: "$.issue.key", closed_args: [attachments]}
```

| A function you did not describe | What happens |
|---|---|
| the server marks it `readOnlyHint` | it reads. The owner allows it once |
| any other, a deletion too | it changes. The owner answers every time; "by itself" needs a description with `undo` and `target` |
| the server changes the mark or the arguments | it stops until the owner looks again |
| the server adds a new one | people and the builder see it. No agent gets it by itself |

The list comes from the server the first time a person connects the system, so until then only the described functions are seen.

Without `expect` a change counts as done when the answer has no error in it. The journal says that the result was not checked.

:::caution
You trust the marks of this server. Before you open it, read its list and close:

- functions that take a path of a file: they may send a file from the disk of the server;
- functions that read but show secrets: tokens, variables of pipelines, public links to files;
- functions that do the same as one you closed.

A question to the owner does not protect from these: the one who asks is the one who allows.
:::

### A system without an MCP server

The core can send the requests itself. Each function then carries its `request` and the fields of the `answer`: see [Connectors](/integrations-file/#connectors).

## 2. Apply the file

```sh
agentctl integrations apply integrations.yaml --dry-run
agentctl integrations apply integrations.yaml
```

The dry run shows what changes and which references to secrets do not work. The file applies as a whole or not at all.

Keys of owners are kept in Charter, so `CHARTER_SECRETS_KEY` has to be set: see [Secrets](/secrets/#keep-secrets-in-charter).

## 3. Connect an agent

The owner of the agent does this in one of two places:

- in the settings of the agent, with **Connect a system**. This needs no model;
- in the conversation with the builder, which shows the same card.

The card asks for a key first: one the owner has already, or a new one with a name. The core tries it at once with `check` and shows the system's own words if the key is not taken. Then the owner chooses what to allow, and the core writes it into the draft.

## 4. Look after the keys

A key is entered once and serves any agent of its owner. What an agent may do with it is allowed to each agent apart. **Settings**, **Integrations** lists the systems. The page of a system shows the keys of the person, the agents with each key and what agents can do there.

| The person | What happens |
|---|---|
| replaces a key, the account is the same | all its agents go on with the new one at once |
| replaces a key with one of another account | its agents stop until the owner allows each of them anew |
| enters a key the system does not take | the old one stays |
| deletes a key | its agents stop, or go on with another key the person chooses |
| takes an agent off a system | the key is kept, and the other agents go on |

Any replacement closes the open questions of the agents about their changes. Where the system does not say whose a key is, Charter asks the person.

An administrator sees in **Keys of people** whose keys the organization works with, without the keys and their names, and can take one back. A mark in the menu says that a key does not work.

## 5. Switch tools off

The page of a system in **Settings**, **Integrations** lists what agents can do there, with a switch for each tool.

- **Off** is off for every agent of the person from the next call. What each agent was allowed is kept and comes back with the switch. Open questions about the tool close.
- **On** gives nobody anything: the owner still allows the tool to each agent.
- With `tools: all`, a tool that changes the system and appears after the first connection comes switched off and marked as new. One that only reads comes on.
- An administrator closes a tool **for the organization** on the same page. It is stronger than the switches of people, and links people send are not read by a closed tool either.

A closed tool is closed for agents connected to this system. An agent whose own package describes the same system, a server under `mcp_servers` and package scripts are not covered.

While an earlier version of the core is still at work during an update, tools cannot be switched off. An earlier version knows no switches: before going back to one, stop the system or take the keys back.

## Audit

A key that was typed and not kept is in the audit log as `key.rejected`: the system does not take it, or it is of another account. The entry has the account when the system names it, never the key. A person may type 30 keys in an hour.

A system that an agent describes in its own package keeps its key in that agent.

## What the owner should know

- The key stays in the core and goes to that system only. Neither the agent nor the model sees it.
- The connection belongs to the agent and its owner. It moves from the draft into the published agent.
- What was allowed for a new version starts to work once every connection of the agent runs that version.
- Taken back, the connection stops at once. The key is kept until its owner deletes it.
- If the agent is given to another owner, its connections are removed and the keys stay with the owner before.
- A system without `isolated_keys` takes the key of one person. It is free again when that person deletes the key, not when the agent is taken off.
- If the owner is removed from the organization, the keys are erased and the agent stops at the systems.

## Stop a system for everyone

```sh
agentctl systems stop jira "moving to another server"
agentctl systems resume jira
```

An administrator stops a system for the agents of the organization. The platform team can add `--everywhere` to stop it for the whole installation. The connections stay and work again after `resume`.
