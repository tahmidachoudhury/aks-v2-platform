#!/usr/bin/env bash
# Lists the OpenTofu roots under infra that a pull request or push changed,
# for the changes job in .github/workflows/infra.yml.
#
# The commit range is worked out as in app-list-changed-services.sh: a pull
# request diffs its head against the merge base, a push diffs before..after,
# and with no range to trust every root counts as changed. A root changes when
# a file changes in its folder or in a module it calls, read from the
# source = "../modules/<name>" lines in its .tf files. Markdown under infra
# never counts, as in the push paths and the head check, so a README beside a
# change to another root doesn't plan its own root. A change to infra.yml, to
# one of its scripts (scripts/ci/infra-*.sh) or to infra/.tflint.hcl changes
# every root, and so does a manual run.
#
# Reads: EVENT (github.event_name), BASE_SHA and HEAD_SHA (the pull request's
# base and head), BEFORE and AFTER (the push range), GITHUB_OUTPUT.
# Writes to GITHUB_OUTPUT: roots and plans (JSON lists), and persistent and
# any (true or false).
set -euo pipefail

all=$(for dir in infra/*/; do
  name=$(basename "$dir")
  if [ "$name" != modules ]; then printf '%s\n' "$name"; fi
done)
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
  echo "No commit range for this $EVENT, so every root counts as changed."
  changed=$all
else
  files=$(git -c core.quotePath=false diff --name-only --no-renames "$range" | { grep -v '^infra/.*\.md$' || true; })
  if grep -qxE -e '\.github/workflows/infra\.yml' -e 'scripts/ci/infra-[^/]*\.sh' -e 'infra/\.tflint\.hcl' <<<"$files"; then
    echo "infra.yml, one of its scripts or infra/.tflint.hcl changed in $range, so every root counts as changed."
    changed=$all
  else
    changed=$(while IFS= read -r root; do
      prefixes=$(printf 'infra/%s/\n' "$root"
        grep -ho 'source *= *"\.\./modules/[^"/]*' "infra/$root"/*.tf \
          | sed 's|.*"\.\./|infra/|; s|$|/|' || true)
      while IFS= read -r prefix; do
        if awk -v p="$prefix" 'index($0, p) == 1 { found = 1 } END { exit !found }' <<<"$files"; then
          printf '%s\n' "$root"
          break
        fi
      done <<<"$prefixes"
    done <<<"$all")
  fi
fi

roots=$(while IFS= read -r root; do
  if [ -n "$root" ]; then printf '%s\n' "$root"; fi
done <<<"$changed" | jq -Rnc '[inputs]')
plans=$(jq -c 'map(select(. == "persistent" or . == "platform"))' <<<"$roots")
echo "Roots changed: $roots"
{
  echo "roots=$roots"
  echo "plans=$plans"
  echo "persistent=$(jq 'index("persistent") != null' <<<"$roots")"
  echo "any=$(jq 'length > 0' <<<"$roots")"
} >> "$GITHUB_OUTPUT"
