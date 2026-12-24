#!/usr/bin/env bash
# Summarises a saved plan for the plan comment and the job page, for the plan,
# review and apply jobs in .github/workflows/infra.yml.
#
# Reads: ROOT, RUNNER_TEMP/plan.tfplan, LOG_FILTER, the TF_VAR_* names it
# masks (acr_name, key_vault_name, state_storage_account_name,
# servicebus_namespace_name), SHA (the commit to name), RUN_URL,
# GITHUB_OUTPUT and GITHUB_STEP_SUMMARY. Needs tofu initialised for the root.
# Writes: plan.json, changes.txt, forbidden.txt and summary.md in RUNNER_TEMP,
# the summary to GITHUB_STEP_SUMMARY, and digest and forbidden to
# GITHUB_OUTPUT.
set -euo pipefail

tofu -chdir="infra/$ROOT" show -json "$RUNNER_TEMP/plan.tfplan" 2> >(sed -E "$LOG_FILTER" >&2) \
  > "$RUNNER_TEMP/plan.json"

# One line per resource that changes, sorted: its action, then its
# address. The main jobs compare these lines by their hash.
jq -r '.resource_changes[]? | select(.change.actions != ["no-op"])
  | "\(.change.actions | if length > 1 then "replace" else .[0] end) \(.address)"' \
  "$RUNNER_TEMP/plan.json" | LC_ALL=C sort > "$RUNNER_TEMP/changes.txt"
echo "digest=$(sha256sum "$RUNNER_TEMP/changes.txt" | cut -d' ' -f1)" >> "$GITHUB_OUTPUT"
counts=$(jq -r '[.resource_changes[]?.change.actions]
  | "\(map(select(index("create"))) | length) to add, \(map(select(. == ["update"])) | length) to change, \(map(select(index("delete"))) | length) to destroy"' \
  "$RUNNER_TEMP/plan.json")

# CI has no write role on its own identities or their group, so a
# change there has to be applied by hand.
awk '$1 != "read" && ($2 ~ /^module\.github_oidc\./ || $2 == "azurerm_resource_group.identity")' \
  "$RUNNER_TEMP/changes.txt" > "$RUNNER_TEMP/forbidden.txt"

# The table goes through LOG_FILTER and the secret names are replaced.
# Everything else in the summary is fixed text.
export MASK_VALUES
# shellcheck disable=SC2154 # the TF_VAR_* names come from the job's env
MASK_VALUES=$(printf '%s\n' "$TF_VAR_acr_name" "$TF_VAR_key_vault_name" \
  "$TF_VAR_state_storage_account_name" "$TF_VAR_servicebus_namespace_name")
mask() {
  sed -E "$LOG_FILTER" | perl -pe '
    BEGIN { @values = grep { length } split /\n/, $ENV{MASK_VALUES} }
    for my $v (@values) { s/\Q$v\E/***/g }'
}

{
  echo "<!-- infra-plan:$ROOT -->"
  echo "#### plan ($ROOT)"
  echo
  if [ -s "$RUNNER_TEMP/changes.txt" ]; then
    echo "Plan: $counts, on commit \`${SHA:0:12}\`."
    echo
    echo "| Action | Address |"
    echo "| --- | --- |"
    mask < "$RUNNER_TEMP/changes.txt" | while read -r action address; do
      echo "| $action | \`$address\` |"
    done
  else
    echo "No changes, on commit \`${SHA:0:12}\`."
  fi
  if [ -s "$RUNNER_TEMP/forbidden.txt" ]; then
    echo
    echo "**This touches module.github_oidc or the identity group, which CI can't"
    echo "write. Apply persistent by hand before this reaches main.**"
  fi
  echo
  echo "Addresses, actions and counts only, with IDs, IP addresses and names masked."
  echo "The full plan is in the [run log]($RUN_URL)."
} > "$RUNNER_TEMP/summary.md"
cat "$RUNNER_TEMP/summary.md" >> "$GITHUB_STEP_SUMMARY"
echo "forbidden=$([ -s "$RUNNER_TEMP/forbidden.txt" ] && echo true || echo false)" >> "$GITHUB_OUTPUT"
