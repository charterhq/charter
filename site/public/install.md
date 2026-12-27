# Install Charter

This page is for an AI agent that installs Charter for a person. Charter is a self-hosted platform for AI agents: https://github.com/charterhq/charter. It runs in Docker with its own Postgres and listens on this machine only.

Follow the steps in order. When a step fails, show the person the error and stop. Do not delete containers, volumes or files that you did not create.

## 1. Check the machine

- `git --version`, `docker --version` and `docker compose version` must work, and `docker info` must reach a running Docker. If something is missing, ask the person before you install it.
- Port 8080 must be free: `lsof -nP -iTCP:8080 -sTCP:LISTEN` prints nothing. If it is taken, tell the person which program holds it and stop.
- Ask the person where to put Charter. The default is a folder `charter` in the current one. If the folder exists, or `docker compose ls -a` shows `charter-quickstart`, Charter may be installed already: ask before you go on.

## 2. Get Charter

```sh
git clone --depth 1 https://github.com/charterhq/charter charter
cd charter
```

If the person chose another folder, put it in place of the last word. Run every command below from this folder.

## 3. Write the settings

This creates the passwords and the token of the administrator, and prints none of them. Do it once: the database keeps the first passwords, so new ones in the file would not fit.

```sh
(umask 077
token=$(openssl rand -hex 24) owner=$(openssl rand -hex 24) app=$(openssl rand -hex 24)
awk -v token="$token" -v owner="$owner" -v app="$app" '{
  sub(/admin:change-me/, "admin:" token)
  gsub(/change-me-three/, app)
  gsub(/change-me-too/, owner)
  print
}' deploy/compose/quickstart.env.example > deploy/compose/quickstart.env)
```

## 4. Let the person enter the model

Charter needs a model provider with an OpenAI-compatible API. Ask the person to open `deploy/compose/quickstart.env` in an editor, fill in three lines and tell you when it is done:

- `CHARTER_MODEL_URL`, the base address of the provider with its version path, such as `https://api.example.com/v1`;
- `CHARTER_MODEL_KEY`, the key; for a provider without keys, any word;
- `CHARTER_MODEL`, the name of the model.

The key is a secret. Do not ask for it in the chat, and do not print the file. To check the lines without showing them:

```sh
grep -E '^CHARTER_MODEL(_URL|_KEY)?=.+' deploy/compose/quickstart.env | grep -vc 'api.example.com'   # 3
```

## 5. Start

```sh
docker compose -f deploy/compose/quickstart.yml up -d
```

The first start downloads Postgres and builds Charter from the source. It takes several minutes, so give the command a long timeout or run it in the background. The line `ghcr.io/charterhq/charter:latest error from registry: denied` is expected: the build starts after it. The container `builder` does its work once and ends with `Exited (0)`.

Then wait until Charter answers:

```sh
for i in $(seq 60); do curl -fs http://127.0.0.1:8080/v1/auth/config >/dev/null && echo ready && break; sleep 2; done
```

`ready` says nothing about the model: the first conversation shows whether the address and the key are right.

If it does not say `ready`, read `docker compose -f deploy/compose/quickstart.yml logs --tail 50`.

## 6. Hand it over

Tell the person:

- Charter is at http://127.0.0.1:8080/ui/.
- The token to sign in is in `deploy/compose/quickstart.env`, on the line `CHARTER_API_TOKENS`, after `admin:`. They open the file themselves.
- The first thing to do is to press **Create an agent** and describe a job.
- `docker compose -f deploy/compose/quickstart.yml stop` stops Charter, and `up -d` starts it again. The data stays.

The guide is at https://docs.charterhq.io/.
