# .github/workflows

GitHub Actions workflows for checks, image builds and scans for each Go service (`app.yml`),
OpenTofu plan and apply (`infra.yml`), and manifest checks (`manifests.yml`). Workflows
authenticate to Azure with OIDC federated to Entra ID, never stored secrets.

The longer steps in `app.yml` and `infra.yml` call Bash scripts in [`scripts/ci`](../../scripts/ci)
by relative path, so each workflow reads as a list of steps. A script is named for the workflow
that calls it, `app-*.sh` or `infra-*.sh`, and its header says which variables it reads and what it
writes. A change to a workflow's scripts counts as a change to the workflow. `shellcheck.yml` runs a
pinned shellcheck over every `.sh` file under `scripts/` and `.github/scripts`. It runs on a pull
request or a push to main that changes `scripts/**`, `.github/scripts/**` or `shellcheck.yml`
itself. That paths filter means it isn't a required check.

`app.yml` finds which `app/services` folders a pull request or a push to main changed. Each one
gets gofmt, go vet and go test, a docker build tagged with the last commit that touched the folder,
and a Trivy scan. The full report goes to code scanning under `trivy-<service>`. A fixable HIGH or
CRITICAL finding fails the build. The `changes` job fails if any copy of the shared OTel
files differs ([Tracing and metrics](../../k8s/apps/README.md#tracing-and-metrics)).

On main, once a service's build passes, the `push` job pushes its scanned image to ACR as
`<service>:<tag>`, the name the dev overlays pin. This covers a push to main and a manual run on
main. It signs in to Azure as `id-gh-app` with OIDC. It is the only job that can get a token, so go
test never holds one. Pull requests and runs on other branches never sign in.

A tag already in ACR isn't pushed again, and pushes of one service run one at a time across runs.
Each tag is then locked with `--write-enabled false`, which stops an accidental overwrite or delete.
AcrPush can lift the lock, so it does not protect against a compromised main build.

The `bump` job then pins each pushed tag in its service's dev overlay, on the same `newTag` line
`make pin-images` edits. It pins a service only if its push passed in this run and its tag is in
ACR, which it reads as `id-gh-app`. A GitHub App commits the change to `ci/bump-<sha>`, opens a
pull request and turns on auto-merge. A pull request opened with `GITHUB_TOKEN` would start no
workflows, so its gates would never report. The bump pull request goes through the ruleset like any
other and merges once its gates pass. It touches only `k8s/`, so its merge doesn't start `app.yml`
again, and Argo CD syncs only the Applications whose overlay changed.

A service isn't pinned if its push failed or recorded a different tag, or its tag isn't in ACR. The
same goes for an overlay without exactly one `newTag` line. Each case turns the run red, but the
others are still pinned. The job skips a service that main has changed since the run's commit,
because that later commit's run pins its own tag. If every overlay already pins its tag, no pull
request opens.

A re-run rebuilds `ci/bump-<sha>` from main as it is now and updates its open pull request, or
opens a new one. Bumps for the same commit, such as a push run and a manual run, take turns. The
`pushed-*` artifacts that tell `bump` what to pin last a day. After that, "Re-run failed jobs" pins
nothing, since it runs `bump` without them. "Re-run all jobs" or a manual run on main rebuilds and
pins.

If someone closes a bump pull request without merging it, its tags stay unpinned and main stays
green. Re-run the run's `bump` job within a day, or start a manual run on main.

The job only touches a pull request the App opened from this repo. It ignores a fork pull request
from a branch with the same name. If someone else has an open pull request on `ci/bump-<sha>`, the
job fails without pushing, so close that pull request and re-run the job.

Two bump pull requests that set different tags in the same overlay conflict, so the second to merge
gets stuck. The run that opens the second one still opens it, then names the other and fails. If
the other pull request's remaining pins are still wanted, let it merge first. Then re-run this
run's `bump` job within a day, or start a manual run on main. Close the other pull request only if
the new one covers every overlay it touches. Two that set the same tag merge cleanly, so the job
doesn't flag them.

A change to `app.yml` or its scripts, or a manual run, builds every service. The workflow runs on
every pull request with no paths filter, so its `app-gate` job reports on each one and is a
required check. Trivy is a release binary pinned by version and SHA256 in the workflow.

Each push to main diffs only its own commits, so the next push doesn't rebuild a service whose main
run failed, for example on a Trivy DB rate limit. To recover, use "Re-run failed jobs", or a manual
run, which builds every service.

`manifests.yml` runs `.github/scripts/validate-manifests.sh`, which checks what Argo CD applies. The
script:

1. Builds every kustomization that isn't a Component.
2. Runs `helm lint --strict` on the `argocd/apps` chart and renders it with `values.example.yaml`.
3. Builds each Application's sources from that render, the way Argo CD does.

A source with a `kustomize` block is built after its images and patches are applied, so a base
change that breaks an inline patch fails. A patch can break three ways: it errors, as when the
worker's Service Bus trigger moves off index 0; its target matches no resource, which kustomize
would skip in silence; or it leaves one of the bases' `*_FROM_ARGOCD` or `ACR_LOGIN_SERVER`
placeholders in the output. Each chart is pulled at the version its Application pins and rendered with its `k8s/<name>`
values file and `valuesObject`. A value the chart's schema refuses, or one that renders an invalid
manifest, fails. traefik, cert-manager and the OpenTelemetry Collector refuse an unknown key. The
other charts ignore one, as Argo CD would.

The script checks each output with kubeconform against the Kubernetes schemas for the cluster's
version and the CRDs catalog, both pinned to a commit in the script. Those schemas have none for
CustomResourceDefinition, so the CRDs the charts install are skipped. Every check runs, then the job
fails if any did. A field in an Application that the script can't apply also fails. To run the same
checks, run the script from the repo root. It needs kustomize, helm, kubeconform, yq and jq.

The workflow runs on every pull request with no paths filter, so the `manifests-gate` job reports on
each one and is a required check. It also runs on a push to main that changes `k8s/`, `argocd/`,
`manifests.yml` or the script.

kustomize, kubeconform and helm are release binaries pinned by version and SHA256. kustomize and
helm use the versions Argo CD bundles. Charts are pinned by version in their Applications. Each
component README gives the command to run the same check on its own folder.

`infra.yml` finds which OpenTofu roots under `infra` a pull request or a push to main changed. A
root changes with its own folder or any module it calls. Each one gets `tofu fmt -check`,
`tofu validate` and tflint with the azurerm ruleset, configured in `infra/.tflint.hcl`. A pull
request also plans `persistent` and `platform` as `id-gh-infra-plan`, with
`-lock=false -refresh=false`. It posts each plan as a comment with addresses, actions and counts
only. GUIDs, IP addresses and names are masked. `argocd` needs a live cluster to plan, so it is
validated only.

A push to main that changes `persistent`, or a manual run on main, applies it as `id-gh-infra`
behind two approvals in the `infra` environment. The first starts a refreshed plan, shown on its
job page. The second starts the apply, which plans again and stops unless its actions match the
reviewed plan. Both jobs let the runner's IP through the Key Vault firewall and remove it at the
end. They stop first if `KEY_VAULT_ALLOWED_IP_RANGES` is empty or differs from the vault's rules.
They also stop on any change to `module.github_oidc` or the identity group, which CI can't write.
Apply those by hand. CI never applies `platform`. Both jobs stop if main has changed
`infra/persistent`, a module it calls, `infra/.tflint.hcl`, `infra.yml` or its scripts since the
run's commit, other than Markdown, so a re-run never applies old code. A merge that changes only
another root, such as `platform`, doesn't plan `persistent` and doesn't stop a run already waiting
either.

Only one review or apply runs at a time. GitHub keeps one running and one pending job, so a later
run waits and a third replaces the pending one, which shows as cancelled. A job waiting for
approval holds its place, so an apply left unapproved holds the queue until it is approved,
rejected or times out. To recover from either case, start a manual run on main.

The workflow runs on every pull request with no paths filter, so the `infra-gate` job reports on
each one and is a required check. On a push to main it runs when `infra`, `infra.yml` or its scripts
change, but not when the only `infra` files changed are Markdown and `infra.yml` and its scripts are
unchanged. Markdown never marks a root as changed either, and the jobs' check against main ignores
it. So a README change never waits for approval, holds the apply queue or stops a run already
waiting. Every value comes from a repository secret, so the public log masks it. The plan, review
and apply jobs send their tofu output and the firewall steps' az output through the same filter as
the comment. It masks GUIDs, long base64 and hex IDs, and IPv4 addresses. The check job's fmt and
validate output isn't filtered, since it only echoes committed code. Errors from azure/login itself,
with their trace and correlation IDs, can't be filtered. The plan file never leaves the runner, so
the raw plan is only available by running it locally.

OpenTofu comes from setup-opentofu. tflint and its ruleset are release binaries. All are pinned by
version and SHA256.

## The bump App

The `bump` job commits and opens pull requests as the GitHub App `aks-v2-bump-tahmidachoudhury`.
Its installation covers this repo only and grants contents and pull requests read and write, and
metadata read. Two repository secrets hold it:

| Secret | Value |
| --- | --- |
| `BUMP_APP_ID` | The App ID. The job passes it as `client-id`, which GitHub accepts |
| `BUMP_APP_PRIVATE_KEY` | A private key generated on the App's page |

The key doesn't expire. To rotate it, generate a new key on the App's page and store it:

```sh
gh secret set BUMP_APP_PRIVATE_KEY -R tahmidachoudhury/aks-v2-platform < key.pem
```

Then delete the old key on the App's page and delete `key.pem`.

Both are repository secrets, so any workflow run by a pull request from a branch in this repo can
read them, not just main. Fork pull requests get no secrets. Moving them to an environment that
only main can use is a follow-up. A job that names an environment gets that environment's OIDC
subject, and `id-gh-app` trusts only the main branch subject. So the App-token steps first need a
job of their own, apart from `bump`'s Azure sign-in.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
