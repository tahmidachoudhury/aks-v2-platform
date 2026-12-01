# .github/rulesets

**TL;DR:** `main.json` is the ruleset that protects `main`. Every change reaches main through a pull
request, which merges with a merge commit once `infra-gate`, `app-gate` and `manifests-gate` pass.
No actor bypasses it, and the only way round is to disable it. GitHub doesn't read this folder, so
a change here does nothing until it is applied with the API.

## What it enforces

The ruleset targets the default branch and has four rules:

- `deletion` stops anyone deleting `main`.
- `non_fast_forward` stops force pushes to it.
- `pull_request` makes every change arrive through a pull request. It needs 0 approvals, because
  GitHub doesn't let authors approve their own pull requests and this repo has one author. It
  allows merge commits only, because they keep the pull request's commits. An image tag is the
  last commit that touched the service's folder, so a service whose folder only this pull request
  touched keeps the tag the pull request built and tested. A squash or rebase would always make
  new commits, and so new tags. If main also changed the folder after the branch was cut, the
  merge commit becomes the folder's last commit and main's tag differs. That is harmless: a pull
  request's image never leaves the runner, and main builds its own.
- `required_status_checks` needs `infra-gate`, `app-gate` and `manifests-gate` to pass.

The ruleset has no bypass actors, so the owner and the bump bot go through pull requests like
everyone else. The owner is an admin and can still disable it, which is the break glass below.

The three workflows run on every pull request with no paths filter, and each ends in a `*-gate`
job with `if: always()`. So every gate reports on every pull request, even when its jobs are
skipped. A gate that never reported would block the merge forever. Each check is pinned to the
GitHub Actions app (`integration_id` 15368), so a commit status or another app's check with the
same name can't satisfy it.

The checks aren't strict, so a pull request needn't be up to date with main before it merges.
Strict checks would leave a bump pull request on auto-merge waiting for an update whenever main
moved, and every open pull request would need main merged in after each merge.

For `app/` and `infra/`, the push to main checks the merged result again. Main builds and scans
each image again before it pushes to ACR, and an apply needs two approvals and a plan that matches
the reviewed one. `k8s/` and `argocd/` have no such second check: Argo CD syncs main whether or not
`manifests.yml` passes on the push. So two pull requests can each pass and still be invalid
together. With one author that risk is accepted. If it bites, merge main into the second pull
request and let its checks run again before merging it.

A check renamed in a workflow must be renamed in `main.json` too, and the ruleset updated.
Otherwise the old name never reports and every pull request blocks.

## Apply and update

The first time, create the ruleset from the repo root:

```sh
gh api -X POST repos/tahmidachoudhury/aks-v2-platform/rulesets --input .github/rulesets/main.json
```

After a change to `main.json`, find the ruleset's id and replace it:

```sh
gh api repos/tahmidachoudhury/aks-v2-platform/rulesets -q '.[] | select(.name == "main") | .id'
gh api -X PUT repos/tahmidachoudhury/aks-v2-platform/rulesets/<id> \
  --input .github/rulesets/main.json
```

## Break glass

Disable the ruleset only when a gate can't pass for a reason outside the change. Examples are a
GitHub Actions outage, an Azure sign-in that fails `infra-gate` on every pull request, or a gate
renamed in a workflow before the ruleset. Set `enforcement` to `disabled`:

```sh
jq '.enforcement = "disabled"' .github/rulesets/main.json \
  | gh api -X PUT repos/tahmidachoudhury/aks-v2-platform/rulesets/<id> --input -
```

While it is off, nothing protects main, and a pull request on auto-merge can merge without its
checks. Re-enable it straight after the fix lands, from `main.json` on an up-to-date main:

```sh
git switch main && git pull
gh api -X PUT repos/tahmidachoudhury/aks-v2-platform/rulesets/<id> \
  --input .github/rulesets/main.json
```

## Verify

The rules on main include all four, and the ruleset has no bypass actors:

```sh
gh api repos/tahmidachoudhury/aks-v2-platform/rules/branches/main -q '[.[].type] | sort'
gh api repos/tahmidachoudhury/aks-v2-platform/rulesets/<id> -q .bypass_actors
```

A direct push to main is rejected with `GH013`. It needs a commit main doesn't have, or git
reports "Everything up-to-date" instead. Fetch first, because a stale `origin/main` makes git
refuse the push locally before it reaches the ruleset. The push runs only while the ruleset
enforces `pull_request`, so the empty commit can't land on main by mistake:

```sh
git fetch origin
git switch -c push-test origin/main
git commit --allow-empty -m "test: push straight to main"
gh api repos/tahmidachoudhury/aks-v2-platform/rules/branches/main -q '.[].type' \
  | grep -qx pull_request && git push origin HEAD:main
git switch - && git branch -D push-test
```

The `infra` environment, which gates the apply, still needs a reviewer:

```sh
gh api repos/tahmidachoudhury/aks-v2-platform/environments/infra -q '[.protection_rules[].type]'
```

The output includes `required_reviewers`.
