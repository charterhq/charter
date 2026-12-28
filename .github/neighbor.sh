#!/bin/bash
# Checks that an earlier release works with the database of this tree: both are at work while one replaces the other,
# and people go back to the one before. Needs CHARTER_TEST_DATABASE_URL and the tags of git.
#   neighbor.sh supported              the supported releases, the oldest first
#   neighbor.sh tests <release>        the tests of the release on the schema of this tree
#   neighbor.sh together <release>     the core of the release and of this tree on one database
#   neighbor.sh runners <release>      its runner with this core and its core with this runner; needs docker
#   neighbor.sh packages               the packages of every release load here, brought to the form of today
# <release> is a tag, "previous" or "oldest".
set -euo pipefail
cd "$(dirname "$0")/.."

last() { # the last migration of a release; without one, of this tree
  if [ $# -gt 0 ]; then git ls-tree --name-only "$1" migrations/; else ls -d migrations/*; fi | sed -nE 's|^migrations/([0-9]{5})_.*|\1|p' | sort -n | tail -1 | sed 's/^0*//'
}
supported() {
  local oldest tag
  oldest=$(sed -nE 's/^const Oldest = ([0-9]+)$/\1/p' migrations/embed.go)
  [ -n "$oldest" ] || { echo "no migrations.Oldest" >&2; exit 1; }
  for tag in $(git tag -l 'v[0-9]*' --merged HEAD --sort=v:refname); do
    if [ "$(last "$tag")" -ge "$oldest" ]; then echo "$tag"; fi
  done
}

what=${1:?tests, together, runners or supported}
if [ "$what" = supported ]; then supported; exit; fi
if [ "$what" = packages ]; then
  dir=$(mktemp -d)
  trap 'rm -rf "$dir"' EXIT
  for tag in $(git tag -l 'v[0-9]*' --merged HEAD --sort=v:refname); do
    mkdir "$dir/$tag"
    git ls-tree -r --name-only "$tag" | sed -n 's|/agent\.yml$||p' | grep -v /eval/packages/ | xargs git archive "$tag" | tar -x -C "$dir/$tag"
  done
  [ -n "$(ls "$dir")" ] || { echo "no tags of releases" >&2; exit 1; }
  CHARTER_PUBLISHED=$dir go test -count=1 -run '^TestPublishedPackagesLoad$' ./internal/pkg
  exit
fi
all=$(supported)
case ${2:?a tag, previous or oldest} in
  previous) tag=$(tail -1 <<<"$all") ;;
  oldest) tag=$(head -1 <<<"$all")
    if [ "$tag" = "$(tail -1 <<<"$all")" ] && [ -n "$tag" ]; then echo "the oldest supported release is the previous one: checked there"; exit; fi ;;
  *) tag=$2 ;;
esac
# a release that raises Oldest over the one before it supports nobody until it is out itself
[ -n "$tag" ] || { echo "no supported release before this one"; exit; }
echo "== $what: $tag, migrations up to $(last "$tag"), here up to $(last)"

root=$PWD
tmp=$(mktemp -d)
template=
finish() {
  cd /
  git -C "$root" worktree remove --force "$tmp/tree" 2>/dev/null || true
  rm -rf "$tmp"
  if [ -n "$template" ]; then psql -q "$CHARTER_TEST_DATABASE_URL" -c "DROP DATABASE IF EXISTS $template"; fi
}
trap finish EXIT
git worktree add -q --detach "$tmp/tree" "$tag"

case $what in
  tests)
    template=charter_neighbor_$$
    psql -q "$CHARTER_TEST_DATABASE_URL" -v ON_ERROR_STOP=1 -c "CREATE DATABASE $template"
    url=$(sed -E "s|(//[^/]+/)[^?]*|\1$template|" <<<"$CHARTER_TEST_DATABASE_URL")
    CHARTER_DATABASE_URL=$url go run ./cmd/agentd migrate
    have=$(psql -Atq "$url" -c 'SELECT max(version_id) FROM goose_db_version')
    if [ "$have" -le "$(last "$tag")" ]; then echo "no migration since $tag: its own tests have checked this schema"; exit; fi
    cp internal/testdb/testdb.go "$tmp/tree/internal/testdb/testdb.go"
    skips=$(sed -E 's/#.*//; s/[[:space:]].*//; /^$/d' .github/neighbor-skip.txt)
    tests=$(grep -v / <<<"$skips" | paste -sd '|' -)
    packages=$(grep / <<<"$skips")
    cd "$tmp/tree"
    # the packages that open a database; what needs none has passed in the release
    grep -rl --include='*_test.go' 'internal/testdb"' cmd drivers internal | xargs -n1 dirname | sort -u | grep -vxF "$packages" | sed 's|^|./|' |
      CHARTER_TEST_TEMPLATE_DB=$template CHARTER_TENANT_STRICT=1 xargs go test -count=1 -skip "^($tests)\$"
    ;;
  together)
    (cd "$tmp/tree" && go build -o "$tmp/agentd" ./cmd/agentd)
    CHARTER_NEIGHBOR_AGENTD=$tmp/agentd CHARTER_TENANT_STRICT=1 go test -count=1 -v -run '^TestNeighbor' ./cmd/agentd
    ;;
  runners)
    docker build -q -f deploy/runner/Dockerfile -t charter-runner:this .
    docker build -q -f "$tmp/tree/deploy/runner/Dockerfile" -t charter-runner:earlier "$tmp/tree"
    echo "== the runner of $tag, this core"
    CHARTER_ATTACK_RUNNER=charter-runner:earlier go test -count=1 -run '^TestAttacks$' ./internal/scripts
    echo "== this runner, the core of $tag"
    (cd "$tmp/tree" && CHARTER_ATTACK_RUNNER=charter-runner:this go test -count=1 -run '^TestAttacks$' ./internal/scripts)
    ;;
  *) echo "unknown: $what" >&2; exit 2 ;;
esac
