# Install Charter

This page is for an AI agent that installs Charter for a person. Charter is a self-hosted platform for AI agents: https://github.com/charterhq/charter. It runs in Docker with its own Postgres on Linux, macOS and Windows, and listens on this machine only.

Follow the steps in order. When a step fails, show the person the error and stop. On Windows the installer prints `Error:` and still ends with code 0, so read what it printed. Do not delete containers, volumes or files that you did not create.

## 1. Check the machine

- Linux and macOS: 1 GB of memory. Windows: 4 GB, and Windows 10 version 2004 or later. Everywhere 2 GB of free disk and a 64-bit x86 or ARM processor. The installer checks this too.
- `docker info` must reach a running Docker, and `docker compose version` must be 2.23.1 or newer. If Docker is missing or not running, tell the person and ask what to do: the installer can install it, but that changes the machine and needs the rights of an administrator.
  - Linux: Docker Engine, with `sudo`. If you cannot enter a password, ask the person to run the command of step 2 in their own terminal.
  - macOS: Colima, only if Homebrew is there. Without Homebrew the person installs Docker Desktop first.
  - Windows: WSL 2 and Docker Desktop. The person confirms the prompts of Windows and presses **Skip** when Docker asks to sign in.
- For a new installation port 8080 must be free. If it is taken, ask the person for another one and add `--port <number>` (`-Port <number>` on Windows) in step 2.
- If the folder `charter` in the home folder has an `.env`, Charter is installed already. The same command upgrades it and keeps the data and the settings: ask before you go on, and skip step 3 if the model is set.

## 2. Install

The installer writes generated passwords and a sign-in token into `.env`, downloads the images of the last release and starts them. It can be read before it runs: https://charterhq.io/install.sh, https://charterhq.io/install.ps1.

Linux and macOS:

```sh
curl -fsSL https://charterhq.io/install.sh | sh -s -- --yes --hide-token
```

Windows, in PowerShell:

```powershell
& ([scriptblock]::Create((irm https://charterhq.io/install.ps1))) -Yes -HideToken
```

`--yes` agrees to every question, also to installing Docker. The download takes a few minutes on a slow line, so give the command a long timeout. It ends with the address of Charter and its folder, `charter` in the home folder. Use the address it printed in the steps below.

On a Windows without WSL 2 it stops and asks for a restart: tell the person, and run the same command after it.

## 3. Let the person enter the model

Charter needs a model provider with an OpenAI-compatible API. Ask the person to open the `.env` of that folder in an editor, fill in three lines and tell you when it is done:

- `CHARTER_MODEL_URL`, the base address of the provider with its version path, such as `https://api.example.com/v1`; for a model on this machine `http://host.docker.internal:<port>/v1`;
- `CHARTER_MODEL_KEY`, the key, in single quotes if it has a dollar sign; for a provider without keys, any word;
- `CHARTER_MODEL`, the name of the model.

The key is a secret, and so is the rest of the file. Do not ask for the key in the chat, and do not print the file.

Then, in that folder:

```sh
docker compose up -d
```

On a Linux where the installer has just installed Docker it answers `permission denied`: run it, and every other `docker` command here, with `sudo`.

If the installer said that it uses `sudo` for Docker, write `sudo docker compose` here and below. Charter is ready when http://127.0.0.1:8080/readyz answers 200, usually within a minute.

## 4. Hand it over

Tell the person:

- Charter is at http://127.0.0.1:8080/ui/, or at the port you chose. It listens on that machine only. If it is a server, they open it from their computer after `ssh -L 8080:127.0.0.1:8080 <server>`.
- The token to sign in is in `.env`, on the line `CHARTER_API_TOKENS`, after `admin:`. They open the file themselves.
- The first thing to do is to press **Create an agent** and describe a job. That conversation also shows whether the address and the key of the model are right.
- The same command as in step 2 upgrades Charter and keeps the data. `docker compose stop` in the folder stops it, `docker compose up -d` starts it again.

The guide is at https://docs.charterhq.io/.
