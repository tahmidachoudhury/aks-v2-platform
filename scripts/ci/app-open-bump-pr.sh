#!/usr/bin/env bash
# Commits the pinned overlays and opens or updates the bump pull request, for
# the bump job in .github/workflows/app.yml.
#
# The branch is named for this run's commit. A re-run rebuilds it from main as
# it is now and force-pushes, so it updates the open pull request or, if that
# one merged or closed, opens a new one. The commit is the App's bot user's,
# so the history shows who made it. gh pr merge --auto merges at once if the
# checks have already passed.
#
# The script only ever touches a pull request the App opened from this repo.
# Anyone can open a fork pull request from a branch with the same name, and a
# same-repo one by someone else would be overwritten by the force-push, so the
# script stops before pushing. Another open bump pull request that sets a
# different tag in one of the same overlays will conflict with this one, so
# once this one opens, the script names it and the job fails. The same tag in
# the same overlay merges cleanly, so it isn't flagged.
#
# Reads: GH_TOKEN and APP_SLUG (the bump App's token and slug), RUN_URL,
# GITHUB_SHA, GITHUB_REPOSITORY, GITHUB_SERVER_URL, and the uncommitted
# changes under k8s/apps. Writes: the commit, the ci/bump-<sha> branch and the
# pull request, and OTHER_BUMPS (clashing bump pull requests) to GITHUB_ENV.
set -euo pipefail

branch=ci/bump-${GITHUB_SHA::12}
bot="${APP_SLUG}[bot]"
author="app/$APP_SLUG" # how gh names an App that authored a pull request
bot_id=$(gh api "users/$bot" --jq .id)
files=$(git diff --name-only -- k8s/apps)
pinned=$(while IFS= read -r file; do
  printf '%s: %s\n' "$(cut -d/ -f3 <<<"$file")" "$(sed -n 's/^    newTag: //p' "$file")"
done <<<"$files")
count=$(grep -c . <<<"$pinned")
if [ "$count" -eq 1 ]; then
  title="chore(k8s): bump ${pinned/: / to }"
else
  title="chore(k8s): bump $count dev image tags"
fi
body=$(printf 'Pins the tags that main pushed to ACR in %s.\n\n%s\n' "$RUN_URL" "$pinned")

open_prs=$(gh pr list --repo "$GITHUB_REPOSITORY" --state open --limit 200 \
  --json url,headRefName,isCrossRepository,author,files)
forks=$(jq -r --arg b "$branch" '.[] | select(.headRefName == $b and .isCrossRepository) | .url' <<<"$open_prs")
if [ -n "$forks" ]; then
  echo "::warning::Ignoring fork pull requests from a branch named $branch: $forks"
fi
foreign=$(jq -r --arg b "$branch" --arg author "$author" '.[]
  | select(.headRefName == $b and .isCrossRepository == false and .author.login != $author)
  | .url' <<<"$open_prs")
if [ -n "$foreign" ]; then
  echo "::error::$branch already has an open pull request the bump App didn't open: $foreign. Left untouched; close it, then re-run this job."
  exit 1
fi
url=$(jq -r --arg b "$branch" --arg author "$author" '[.[]
  | select(.headRefName == $b and .isCrossRepository == false and .author.login == $author)][0].url
  // empty' <<<"$open_prs")
# "<url> <branch> <overlays it shares with this one>" per other bump.
others=$(jq -r --arg b "$branch" --arg author "$author" --arg files "$files" '
  ($files | split("\n")) as $f | .[]
  | select(.isCrossRepository == false and .author.login == $author)
  | select(.headRefName | startswith("ci/bump-")) | select(.headRefName != $b)
  | [.url, .headRefName, ([.files[]?.path | select(IN($f[]))] | join(" "))]
  | select(.[2] != "") | @tsv' <<<"$open_prs")

git add -- k8s/apps
git -c user.name="$bot" -c user.email="$bot_id+$bot@users.noreply.github.com" \
  commit -q -m "$title" -m "$body"
git push --force "https://x-access-token:$GH_TOKEN@${GITHUB_SERVER_URL#https://}/$GITHUB_REPOSITORY.git" \
  "HEAD:refs/heads/$branch"

if [ -z "$url" ]; then
  url=$(gh pr create --repo "$GITHUB_REPOSITORY" --base main --head "$branch" --title "$title" --body "$body")
else
  echo "$url already exists for $branch, so the push updated it."
  gh api -X PATCH "repos/$GITHUB_REPOSITORY/pulls/${url##*/}" -f title="$title" -f body="$body" >/dev/null
fi
gh pr merge "$url" --repo "$GITHUB_REPOSITORY" --auto --merge
echo "$url merges once its gates pass."

clashing=
while IFS=$'\t' read -r other_url other_branch shared; do
  [ -n "$other_url" ] || continue
  read -ra shared_files <<<"$shared"
  differ=
  for file in "${shared_files[@]}"; do
    theirs=$(gh api -H "Accept: application/vnd.github.raw+json" \
      "repos/$GITHUB_REPOSITORY/contents/$file?ref=$other_branch" | sed -n 's/^    newTag: //p')
    if [ "$theirs" != "$(sed -n 's/^    newTag: //p' "$file")" ]; then
      differ+=" $file"
    fi
  done
  if [ -n "$differ" ]; then
    echo "::error::Another open bump pull request, $other_url, sets a different tag in$differ, so one of the two will conflict. If its other pins are still wanted, let it merge first, or re-run its bump job or start a manual run on main. Close it only if $url covers every file it touches."
    clashing+=" $other_url"
  fi
done <<<"$others"
if [ -n "$clashing" ]; then
  echo "OTHER_BUMPS=${clashing# }" >> "$GITHUB_ENV"
fi
