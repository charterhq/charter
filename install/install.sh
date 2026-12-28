#!/bin/sh
# Charter installer for Linux and macOS: checks the machine, installs Docker when it is missing, writes .env
# with generated secrets, asks for your model provider and starts the released images. Run it again to upgrade.
#
#   curl -fsSL https://charterhq.io/install.sh | sh
#   curl -fsSL https://charterhq.io/install.sh | sh -s -- --yes --port 8090
#
# Env: CHARTER_DIR (~/charter), CHARTER_PORT (8080), CHARTER_VERSION (latest release), CHARTER_YES=1,
#      CHARTER_MODEL_URL, CHARTER_MODEL_KEY, CHARTER_MODEL (the provider, asked otherwise),
#      CHARTER_COMPOSE_FILE (a local compose file, for testing a branch).
# It sends nothing about you or the machine anywhere.
set -eu

REPO=charterhq/charter
MIN_MEM_MB=1024
MIN_DISK_MB=2048

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
die() { printf '\nError: %s\n' "$*" >&2; exit 1; }
has() { command -v "$1" >/dev/null 2>&1; }

usage() {
  say "Usage: install.sh [--yes] [--dir DIR] [--port PORT] [--version VERSION] [--hide-token]"
  say "Installs Charter with Docker, or upgrades the one in DIR."
  say "  --yes         agree to every question; without CHARTER_MODEL_* the model is left for later"
  say "  --hide-token  do not print the sign-in token, only say where it is"
}

parse_args() {
  YES=${CHARTER_YES:-0}
  DIR=${CHARTER_DIR:-$HOME/charter}
  PORT=${CHARTER_PORT:-}
  VERSION=${CHARTER_VERSION:-latest}
  HIDE=0
  while [ $# -gt 0 ]; do
    case "$1" in
      -y | --yes) YES=1 ;;
      --dir) DIR=${2:?--dir needs a value}; shift ;;
      --port) PORT=${2:?--port needs a value}; shift ;;
      --version) VERSION=${2:?--version needs a value}; shift ;;
      --hide-token) HIDE=1 ;;
      -h | --help) usage; exit 0 ;;
      *) usage; die "unknown option: $1" ;;
    esac
    shift
  done
  VERSION=${VERSION#v}
  case "$DIR" in /*) ;; *) DIR=$PWD/$DIR ;; esac
  case "$PORT" in *[!0-9]*) die "--port is a number" ;; esac
}

# Questions go to the terminal even when the script itself comes through a pipe.
# In a subshell: dash ends the whole script when a redirection of `:` fails.
terminal() { [ "$YES" != 1 ] && (: </dev/tty) 2>/dev/null; }

ask() {
  [ "$YES" = 1 ] && return 0
  terminal || die "no terminal to ask \"$1\"; run again with --yes to agree to everything"
  printf '%s [y/N] ' "$1" >/dev/tty
  read -r answer </dev/tty || answer=
  case "$answer" in y | Y | yes | Yes) return 0 ;; *) return 1 ;; esac
}

fetch() {
  if has curl; then
    curl -fsSL "$1" -o "$2"
  elif has wget; then
    wget -qO "$2" "$1"
  else
    die "neither curl nor wget is installed"
  fi
}

as_root() {
  if [ "$(id -u)" = 0 ]; then
    "$@"
  elif has sudo; then
    sudo "$@"
  else
    die "this step needs root: run the installer as root or install sudo"
  fi
}

port_busy() {
  if has ss; then
    [ -n "$(ss -Hltn "sport = :$1" 2>/dev/null)" ]
  elif has lsof; then
    # by its words and not by its code: the lsof of BusyBox takes no filter and always succeeds
    lsof -nP -iTCP:"$1" -sTCP:LISTEN 2>/dev/null | grep -q '(LISTEN)'
  elif has nc; then
    nc -z 127.0.0.1 "$1" >/dev/null 2>&1
  else
    return 1
  fi
}

check_system() {
  step "Checking this machine"
  OS=$(uname -s)
  case "$OS" in
    Linux | Darwin) ;;
    *) die "$OS is not supported; on Windows use https://charterhq.io/install.ps1" ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64 | aarch64 | arm64) ;;
    *) die "$(uname -m) is not supported: the images are built for 64-bit x86 and ARM" ;;
  esac
  if [ "$OS" = Linux ]; then
    mem_mb=$(awk '/^MemTotal:/ { print int($2 / 1024) }' /proc/meminfo)
  else
    mem_mb=$(($(sysctl -n hw.memsize) / 1048576))
  fi
  # a machine sold as 1 GB reports a little less
  [ "$mem_mb" -ge $((MIN_MEM_MB - 128)) ] || die "Charter needs at least 1 GB of memory, this machine has ${mem_mb} MB"
  probe=$DIR
  while [ ! -d "$probe" ]; do probe=$(dirname "$probe"); done
  disk_mb=$(df -Pk "$probe" | awk 'NR == 2 { print int($4 / 1024) }')
  [ "$disk_mb" -ge "$MIN_DISK_MB" ] || die "Charter needs 2 GB of free disk at $probe, there is ${disk_mb} MB"

  UPGRADE=0
  if [ -f "$DIR/.env" ]; then
    grep -q '^CHARTER_API_TOKENS=' "$DIR/.env" || die "$DIR has an .env of another program; pick another folder with --dir"
    UPGRADE=1
    old=$(value CHARTER_PORT)
    [ -n "$PORT" ] || PORT=$old
  fi
  PORT=${PORT:-8080}
  if [ "$UPGRADE" = 0 ] || [ "$PORT" != "$old" ]; then
    port_busy "$PORT" && die "port $PORT is taken by another program; pick another one with --port"
  fi
  say "OK: $OS $(uname -m), ${mem_mb} MB memory, ${disk_mb} MB free disk, port $PORT"
}

ensure_docker() {
  step "Checking Docker"
  has docker || install_docker
  DOCKER=docker HINT=docker
  docker info >/dev/null 2>&1 || start_docker
  if ! docker info >/dev/null 2>&1; then
    if [ "$OS" = Linux ] && as_root docker info >/dev/null 2>&1; then
      # fresh Docker on Linux: the user is not in the docker group yet
      DOCKER="as_root docker" HINT="sudo docker"
      say "Using sudo for Docker. To drop it: sudo usermod -aG docker $(id -un), then sign in again."
    else
      die "Docker is installed but does not answer; start it and run the installer again"
    fi
  fi
  compose=$($DOCKER compose version --short 2>/dev/null) || die "Docker Compose v2 is missing: https://docs.docker.com/compose/install/"
  # configs with their content in the compose file came with 2.23.1
  if ! printf '%s\n' "${compose#v}" | awk -F'[.-]' '{ exit !($1 > 2 || ($1 == 2 && ($2 > 23 || ($2 == 23 && $3 >= 1)))) }'; then
    die "Docker Compose $compose is too old, 2.23.1 or newer is needed: update Docker"
  fi
  say "OK: $($DOCKER --version), Compose ${compose#v}"
}

install_docker() {
  if [ "$OS" = Linux ]; then
    ask "Docker is not installed. Install Docker Engine with the official script from get.docker.com?" ||
      die "Charter runs in Docker; install it and run the installer again: https://docs.docker.com/engine/install/"
    script=$(mktemp)
    fetch https://get.docker.com "$script"
    as_root sh "$script" || die "the Docker install script failed; see https://docs.docker.com/engine/install/ for your distribution"
    rm -f "$script"
    if has systemctl; then as_root systemctl enable --now docker; fi
    return
  fi
  if ! has brew; then
    say "Docker is not installed. Pick one, then run the installer again:"
    say "  - Docker Desktop: https://docs.docker.com/desktop/setup/install/mac-install/"
    say "    (large companies need a Docker license for it);"
    say "  - Homebrew (https://brew.sh): the installer then sets up Colima, a free Docker engine."
    die "Docker is required"
  fi
  ask "Docker is not installed. Install Colima, the Docker CLI and Compose with Homebrew?" ||
    die "Charter runs in Docker; install it and run the installer again"
  brew install colima docker docker-compose
  # Homebrew's Compose is a CLI plugin outside Docker's search path
  mkdir -p "$HOME/.docker/cli-plugins"
  ln -sfn "$(brew --prefix)/opt/docker-compose/bin/docker-compose" "$HOME/.docker/cli-plugins/docker-compose"
  colima start --cpu 2 --memory 2 --disk 20
}

start_docker() {
  if [ "$OS" = Linux ]; then
    if has systemctl; then as_root systemctl start docker || true; fi
  else
    case "$(docker context show 2>/dev/null)" in
      colima) colima status >/dev/null 2>&1 || colima start ;;
      orbstack) open -ga OrbStack ;;
      *) open -ga Docker 2>/dev/null || true ;;
    esac
  fi
  say "Waiting for Docker to start (up to 2 minutes)..."
  i=0
  while [ $i -lt 60 ]; do
    docker info >/dev/null 2>&1 && return 0
    [ "$OS" = Linux ] && as_root docker info >/dev/null 2>&1 && return 0
    sleep 2
    i=$((i + 1))
  done
}

# Letters and digits only: the passwords go into addresses of the database.
secret() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }

# The value of a line of .env, without its quotes.
value() { sed -n "s/^$1=//p" "$DIR/.env" | tail -n 1 | sed "s/^'\(.*\)'\$/\1/"; }

# Sets KEY=VALUE in .env and keeps the other lines; the copy holds secrets, so nobody else can read it.
# The value goes through the environment, not the arguments: other users see those.
keep() {
  (
    umask 077
    KEEP_KEY=$1 KEEP_VALUE=$2 awk '
      BEGIN { key = ENVIRON["KEEP_KEY"]; line = key "=" ENVIRON["KEEP_VALUE"] }
      index($0, key "=") == 1 { if (!done) print line; done = 1; next }
      { print }
      END { if (!done) print line }' "$DIR/.env" >"$DIR/.env.new"
  )
  mv "$DIR/.env.new" "$DIR/.env"
}

# Removes KEY from .env.
drop() {
  (umask 077; KEEP_KEY=$1 awk 'index($0, ENVIRON["KEEP_KEY"] "=") != 1' "$DIR/.env" >"$DIR/.env.new")
  mv "$DIR/.env.new" "$DIR/.env"
}

# A stack of the same project started from another folder would be replaced, and its data with it.
check_other_stack() {
  here=$(cd "$DIR" 2>/dev/null && pwd -P || printf '%s' "$DIR")
  others=$($DOCKER ps -a --filter "label=com.docker.compose.project=charter" \
    --format '{{.Label "com.docker.compose.project.working_dir"}}' | sort -u)
  printf '%s\n' "$others" | while read -r other; do
    [ -z "$other" ] || [ "$(cd "$other" 2>/dev/null && pwd -P || printf '%s' "$other")" = "$here" ] ||
      die "Charter already runs from $other; upgrade it there with --dir $other"
  done
  if [ "$UPGRADE" = 0 ] && $DOCKER volume inspect charter_postgres >/dev/null 2>&1; then
    die "there is a database of an earlier Charter (Docker volume charter_postgres), and its passwords were in the .env that is gone.
Put that .env back into $DIR, or delete the data for good: $HINT volume rm charter_postgres"
  fi
}

prepare_dir() {
  check_other_stack
  step "Preparing $DIR"
  mkdir -p "$DIR" 2>/dev/null || as_root sh -c "mkdir -p '$DIR' && chown $(id -u):$(id -g) '$DIR'"
  target=$DIR/compose.yaml
  if [ -n "${CHARTER_COMPOSE_FILE:-}" ]; then
    cp "$CHARTER_COMPOSE_FILE" "$target.new"
  else
    if [ "$VERSION" = latest ]; then
      url=https://github.com/$REPO/releases/latest/download/compose.release.yml
    else
      url=https://github.com/$REPO/releases/download/v$VERSION/compose.release.yml
    fi
    fetch "$url" "$target.new" || {
      rm -f "$target.new"
      die "could not download $url
A release that came out minutes ago may still be on its way: try again a little later, or pick an earlier one with --version"
    }
  fi
  if [ "$UPGRADE" = 0 ]; then
    owner=$(secret) app=$(secret)
    (
      umask 077
      cat >"$DIR/.env" <<ENV
# Written by the Charter installer; it holds secrets. After a change: docker compose up -d
CHARTER_PORT=$PORT
CHARTER_PUBLIC_URL=http://127.0.0.1:$PORT/
# the token to sign in with is the part after "admin:"
CHARTER_API_TOKENS=admin:$(secret)
CHARTER_PLATFORM=admin
CHARTER_DATABASE_URL=postgres://charter_app:$app@postgres:5432/charter?sslmode=disable
CHARTER_MIGRATE_DATABASE_URL=postgres://charter:$owner@postgres:5432/charter?sslmode=disable
POSTGRES_PASSWORD=$owner
CHARTER_APP_PASSWORD=$app
CHARTER_JOURNAL_RETENTION_DAYS=90
# The model provider: an address with an OpenAI-compatible API, its key and the name of the model
CHARTER_MODEL_URL=
CHARTER_MODEL_KEY=
CHARTER_MODEL=
ENV
    )
    say "Created .env with generated passwords and a sign-in token"
  elif [ "$(value CHARTER_PORT)" != "$PORT" ]; then
    [ "$(value CHARTER_PUBLIC_URL)" != "http://127.0.0.1:$(value CHARTER_PORT)/" ] || keep CHARTER_PUBLIC_URL "http://127.0.0.1:$PORT/"
    keep CHARTER_PORT "$PORT"
  fi
  # where Charter is on this machine: it names the folder in the command that upgrades it
  folder=$(cd "$DIR" && pwd -P)
  case "$folder" in
    *"'"*) drop CHARTER_FOLDER ;;
    *) keep CHARTER_FOLDER "'$folder'" ;;
  esac
  mv "$target.new" "$target"
}

# The key that encrypts the secrets kept in the database; without it nobody can save a key of a system in the UI.
# An installation that has one keeps it: with another key the saved secrets could not be read. Compose is asked and
# not .env alone, since the key may come from an override file.
ensure_secrets_key() {
  settings=$(cd "$DIR" && $DOCKER compose config) || die "Compose cannot read the settings in $DIR"
  if printf '%s\n' "$settings" | grep -E '^ *CHARTER_SECRETS_KEY(_FILE)?: *[^ ]' | grep -qv ': *""$'; then return 0; fi
  keep CHARTER_SECRETS_KEY "$(head -c 32 /dev/urandom | base64)"
  say "Added CHARTER_SECRETS_KEY to .env. Keep a copy of it: without it the secrets saved in Charter cannot be read."
}

# In single quotes Compose takes a value as it is; without them it would replace a dollar sign.
keep_model() {
  case "$2" in *"'"*) die "$1 cannot hold a single quote" ;; esac
  keep "$1" "'$2'"
}

read_line() { printf '%s' "$1" >/dev/tty; read -r line </dev/tty || line=; }
read_secret() {
  printf '%s' "$1" >/dev/tty
  trap 'stty echo </dev/tty; exit 130' INT TERM
  stty -echo </dev/tty
  read -r line </dev/tty || line=
  stty echo </dev/tty
  trap - INT TERM
  printf '\n' >/dev/tty
}

choose_model() {
  url=${CHARTER_MODEL_URL:-} key=${CHARTER_MODEL_KEY:-} model=${CHARTER_MODEL:-}
  if [ -z "$url$key$model" ]; then
    [ -z "$(value CHARTER_MODEL_URL)" ] || [ -z "$(value CHARTER_MODEL)" ] || return 0
    terminal || return 0
    step "Your model provider"
    say "Agents need a model with an OpenAI-compatible API. Press Enter at the address to do it later."
    read_line "Address, for example https://api.example.com/v1: " && url=$line
    [ -n "$url" ] || return 0
    read_secret "Key (not shown; Enter if the provider needs none): " && key=$line
    read_line "Model: " && model=$line
  fi
  # inside the container this machine has another name
  url=$(printf '%s' "$url" | sed -E 's#^(https?://)(localhost|127\.0\.0\.1)([:/]|$)#\1host.docker.internal\3#')
  [ -z "$url" ] || keep_model CHARTER_MODEL_URL "$url"
  [ -z "$model" ] || keep_model CHARTER_MODEL "$model"
  if [ -n "$key" ]; then keep_model CHARTER_MODEL_KEY "$key"
  elif [ -z "$(value CHARTER_MODEL_KEY)" ]; then keep_model CHARTER_MODEL_KEY none; fi
}

start_charter() {
  step "Starting Charter"
  cd "$DIR"
  $DOCKER compose up -d --remove-orphans --quiet-pull || die "Charter did not start; see the logs: cd $DIR && $HINT compose logs"
  say "Waiting for Charter to answer on port $PORT..."
  i=0
  while [ $i -lt 90 ]; do
    if fetch "http://127.0.0.1:$PORT/readyz" /dev/null 2>/dev/null; then return 0; fi
    sleep 2
    i=$((i + 1))
  done
  die "Charter did not start; see the logs: cd $DIR && $HINT compose logs"
}

finish() {
  version=$(sed -n 's/.*charterhq\/charter:\([^}]*\)}.*/\1/p' "$DIR/compose.yaml" | head -n 1)
  step "Charter ${version:-} is running"
  on='' off=''
  if [ -t 1 ]; then on=$(printf '\033[1;32m') off=$(printf '\033[0m'); fi
  say ""
  say "${on}  Open:   http://127.0.0.1:$PORT/ui/${off}"
  if [ "$UPGRADE" = 1 ]; then
    say "${on}  Sign in as before: agents, talks and settings are kept.${off}"
  elif [ "$HIDE" = 1 ]; then
    say "  Token:  in $DIR/.env, the part of CHARTER_API_TOKENS after \"admin:\""
  else
    say "${on}  Token:  $(value CHARTER_API_TOKENS | sed 's/^admin://')${off}"
  fi
  say ""
  if [ -z "$(value CHARTER_MODEL_URL)" ] || [ -z "$(value CHARTER_MODEL)" ]; then
    say "No model yet: fill in CHARTER_MODEL_URL, CHARTER_MODEL_KEY and CHARTER_MODEL in $DIR/.env,"
    say "then: cd $DIR && $HINT compose up -d"
  else
    say "Press \"Create an agent\" and describe a job."
  fi
  if [ "$OS" = Linux ] && [ -z "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ]; then
    say "Charter listens on this machine only. From your computer: ssh -L $PORT:127.0.0.1:$PORT <this server>"
  fi
  say ""
  say "Folder:   $DIR (settings and the token are in .env)"
  say "Logs:     cd $DIR && $HINT compose logs -f"
  say "Upgrade:  run this installer again"
  say "Guide:    https://docs.charterhq.io/"
}

main() {
  parse_args "$@"
  check_system
  ensure_docker
  prepare_dir
  ensure_secrets_key
  choose_model
  start_charter
  finish
}

# The last line: a download cut in the middle runs nothing.
main "$@"
