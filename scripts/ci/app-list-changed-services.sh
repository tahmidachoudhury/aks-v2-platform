#!/usr/bin/env bash
# Lists the app/services folders a pull request or push changed, for the
# changes job in .github/workflows/app.yml.
#
# A pull request diffs its head against the merge base with its base branch.
# A push diffs before..after. When before is all zeros or no longer exists, as
# after a force push, there is no range to trust, so every service builds
# rather than risk missing one. A change to app.yml or to one of its scripts
# (scripts/ci/app-*.sh) builds every service too, and so does a manual run.
#
# Reads: EVENT (github.event_name), BASE_SHA and HEAD_SHA (the pull request's
# base and head), BEFORE and AFTER (the push range), GITHUB_OUTPUT.
# Writes to GITHUB_OUTPUT: services, a JSON list of folder names, and any,
# true or false.
set -euo pipefail

all=$(for dir in app/services/*/; do basename "$dir"; done)
range=
case "$EVENT" in
  pull_request)
    range="$BASE_SHA...$HEAD_SHA" ;;
  push)
    if [[ ! "$BEFORE" =~ ^0+$ ]] && git cat-file -e "$BEFORE^{commit}" 2>/dev/null; then
      range="$BEFORE..$AFTER"
    fi ;;
esac

if [ -z "$range" ]; then
  echo "No commit range for this $EVENT, so every service builds."
  changed=$all
else
  # --no-renames lists a moved file under its old path too, so the
  # folder it left still builds; quotePath keeps non-ASCII names whole.
  files=$(git -c core.quotePath=false diff --name-only --no-renames "$range")
  if grep -qxE -e '\.github/workflows/app\.yml' -e 'scripts/ci/app-[^/]*\.sh' <<<"$files"; then
    echo "app.yml or one of its scripts changed in $range, so every service builds."
    changed=$all
  else
    changed=$(grep -o '^app/services/[^/]*/' <<<"$files" | cut -d/ -f3 | sort -u || true)
  fi
fi

# A service whose folder is gone has nothing left to build. A folder
# with no Dockerfile stays in, so its build fails rather than being
# skipped. read takes each name whole, spaces and all.
services=$(while IFS= read -r svc; do
  if [ -n "$svc" ] && [ -d "app/services/$svc" ]; then printf '%s\n' "$svc"; fi
done <<<"$changed" | jq -Rnc '[inputs]')
echo "Services to build: $services"
echo "services=$services" >> "$GITHUB_OUTPUT"
if [ "$services" = "[]" ]; then
  echo "any=false" >> "$GITHUB_OUTPUT"
else
  echo "any=true" >> "$GITHUB_OUTPUT"
fi
