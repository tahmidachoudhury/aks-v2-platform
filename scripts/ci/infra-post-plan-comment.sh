#!/usr/bin/env bash
# Posts the plan summary as a pull request comment, for the plan job in
# .github/workflows/infra.yml. One comment per root, edited in place on each
# push. A failed plan replaces it with a note, so an old plan never stands for
# new code.
#
# Reads: GH_TOKEN, REPO, PR, ROOT, SHA (the pull request head), RUN_URL,
# SUMMARY_OUTCOME (the summary step's outcome) and RUNNER_TEMP/summary.md.
# Writes: the comment, and RUNNER_TEMP/failed.md when the plan failed.
set -euo pipefail

body="$RUNNER_TEMP/summary.md"
if [ "$SUMMARY_OUTCOME" != success ]; then
  body="$RUNNER_TEMP/failed.md"
  # shellcheck disable=SC2016 # the backticks are Markdown, not a command
  printf '<!-- infra-plan:%s -->\n#### plan (%s)\n\nThe plan failed on commit `%s`. See the [run log](%s).\n' \
    "$ROOT" "$ROOT" "${SHA:0:12}" "$RUN_URL" > "$body"
fi
id=$(gh api --paginate "repos/$REPO/issues/$PR/comments" \
  --jq ".[] | select(.user.login == \"github-actions[bot]\" and (.body | startswith(\"<!-- infra-plan:$ROOT -->\"))) | .id" \
  | head -n 1)
if [ -n "$id" ]; then
  gh api -X PATCH "repos/$REPO/issues/comments/$id" -F "body=@$body" --silent
else
  gh api "repos/$REPO/issues/$PR/comments" -F "body=@$body" --silent
fi
