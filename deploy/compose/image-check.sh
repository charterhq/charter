#!/usr/bin/env bash
# Checks built images before people get them: the quick start comes up from the image of the core alone, and
# the runner takes its first steps in its sandbox. No model is needed.
#   deploy/compose/image-check.sh <image of the core> <image of the runner> [version]
# Needs docker, curl and jq, and port 8080. The stack is removed with its volume at the end.
set -euo pipefail
core=${1:?image of the core} runner=${2:?image of the runner} version=${3:-}
cd "$(dirname "$0")"
work=$(mktemp -d)
cp -R quickstart.yml quickstart.env.example initdb "$work"
cd "$work"
# without the build section: a missing image must fail here and not be built from the checkout
sed '/^  build: /d' quickstart.yml >image.yml
export CHARTER_IMAGE=$core
compose() { docker compose -p charter-image-check -f image.yml "$@"; }
cleanup() { compose down -v >/dev/null 2>&1 || true; rm -rf "$work"; }
trap cleanup EXIT
fail() { echo "FAIL: $*" >&2; compose logs --tail 50 >&2 || true; exit 1; }

secret() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
token=$(secret) owner=$(secret) app=$(secret)
sed -e "s/admin:change-me/admin:$token/" -e "s/change-me-three/$app/g" -e "s/change-me-too/$owner/g" \
  -e 's/^CHARTER_MODEL_KEY=.*/CHARTER_MODEL_KEY=none/' -e 's/^CHARTER_MODEL=.*/CHARTER_MODEL=none/' quickstart.env.example >quickstart.env

compose up -d
base=http://127.0.0.1:8080
api() { curl -fsS -H "Authorization: Bearer $token" "$base$1"; }
for _ in $(seq 120); do curl -fsS "$base/readyz" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "$base/readyz" >/dev/null || fail "the core is not ready in two minutes"
curl -fsS "$base/v1/auth/config" | jq -e '.missing == []' >/dev/null || fail "settings are missing"
curl -fsS "$base/ui/" | grep -q '<div id="root"' || fail "no web UI"
api /v1/agents | jq -e '[.. | .name? // empty] | index("builder")' >/dev/null || fail "the reference builder is not there"
got=$(api /v1/status | jq -r .version)
[[ -z "$version" || "$got" == "$version" ]] || fail "the core says version $got, want $version"

# the runner: its python has charter_http, it writes to /work as its own user, and it asks for its settings
sandbox=(docker run --rm --read-only --cap-drop ALL --security-opt no-new-privileges --network none
  --tmpfs "/work:size=64m,mode=0700,uid=64198,gid=64198")
"${sandbox[@]}" --entrypoint python3 "$runner" -c 'import charter_http, os; open("/work/x", "w").close(); assert os.getuid() == 64198' ||
  fail "python of the runner"
if out=$("${sandbox[@]}" "$runner" 2>&1); then fail "the runner started without its settings"; fi
grep -q CHARTER_RUNNER_TOKEN <<<"$out" || fail "the runner says: $out"
echo "OK: $core ($got, $(docker image inspect -f '{{.Architecture}}' "$core")) and $runner"
