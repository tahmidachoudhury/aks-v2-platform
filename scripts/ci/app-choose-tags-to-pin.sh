#!/usr/bin/env bash
# Chooses the tags the bump job pins, for .github/workflows/app.yml. Writes
# "<tag> <service>" for each service to pin. A tag whose service main has
# changed again since is skipped without an error: the later commit's run pins
# its own tag, and pinning this one could undo it. The ACR lookups work as in
# the push job, so an auth or network error fails the step rather than reading
# as "not there".
#
# Reads: ACR_NAME, SERVICES (the changes job's JSON list), GITHUB_SHA, and the
# files under RUNNER_TEMP/pushed, one per service whose push passed, holding
# its tag. Needs az signed in and main checked out with its full history.
# Writes: RUNNER_TEMP/pins, and UNPINNED (the services it couldn't pin) to
# GITHUB_ENV.
set -euo pipefail

[[ "$ACR_NAME" =~ ^[a-z0-9]{5,50}$ ]] || { echo "The ACR_NAME secret is not a registry name." >&2; exit 1; }
# shellcheck disable=SC2153 # SERVICES comes from the job's env; services is a local
services=$(jq -r '.[]' <<<"$SERVICES")
git cat-file -e "$GITHUB_SHA^{commit}" \
  || { echo "::error::This run's commit, $GITHUB_SHA, isn't in main's history." >&2; exit 1; }
repos=$(az acr repository list --name "$ACR_NAME" -o tsv)
: > "$RUNNER_TEMP/pins"
unpinned=
expired_hint=
while IFS= read -r svc; do
  # The tag this run built, and the tag main's own run builds now.
  expected=$(git log -1 --format=%H "$GITHUB_SHA" -- "app/services/$svc" | cut -c1-12)
  latest=$(git log -1 --format=%H -- "app/services/$svc" | cut -c1-12)
  if [ "$expected" != "$latest" ]; then
    echo "$svc:$expected isn't pinned: main has changed $svc since, and that run pins its own tag."
    continue
  fi
  if [ ! -f "$RUNNER_TEMP/pushed/$svc" ]; then
    # The files last a day, so a re-run after that finds none at all.
    if [ -z "$expired_hint" ] && [ -z "$(ls -A "$RUNNER_TEMP/pushed" 2>/dev/null)" ]; then
      echo "::error::No push passed in this run, or its pushed-* artifacts have expired (they last a day). A manual run on main rebuilds and pins every service."
      expired_hint=shown
    fi
    echo "::error::$svc: its push didn't pass in this run, so it isn't pinned."
    unpinned+=" $svc"
    continue
  fi
  tag=$(<"$RUNNER_TEMP/pushed/$svc")
  if [ "$tag" != "$expected" ]; then
    echo "::error::$svc: push recorded $tag, but this run's commit gives $expected, so it isn't pinned."
    unpinned+=" $svc"
    continue
  fi
  tags=
  if grep -qxF "$svc" <<<"$repos"; then
    tags=$(az acr repository show-tags --name "$ACR_NAME" --repository "$svc" -o tsv)
  fi
  if ! grep -qxF "$tag" <<<"$tags"; then
    echo "::error::$svc:$tag isn't in ACR, so it isn't pinned."
    unpinned+=" $svc"
    continue
  fi
  printf '%s %s\n' "$tag" "$svc" >> "$RUNNER_TEMP/pins"
done <<<"$services"
echo "UNPINNED=${unpinned# }" >> "$GITHUB_ENV"
