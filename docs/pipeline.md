# Deployment pipeline

**TL;DR:** A payment-service change goes live through two pull requests with no manual step. In P9-11 it took 6 min 47 s from merge to the new code running. The developer's pull request runs three gates. Its merge starts `app.yml`, which builds, scans and pushes payment-service only. The bump pull request pins the new tag in the dev overlay and merges itself. Argo CD then syncs payment-service alone and rolls it one pod at a time. CI never touches the cluster: GitHub Actions builds images and applies the `persistent` root behind two approvals, and Argo CD does every deploy.

## A payment-service change, commit to live traffic

The times are from [P9-11](drills.md#p9-11-confirm-the-pipeline-deploys-only-what-changed), which merged a one-line change to payment-service on 2 December 2026.

1. **Pull request.** The developer changes `app/services/payment-service` on a branch and opens a pull request. `app.yml`, `infra.yml` and `manifests.yml` run on every pull request with no paths filter. Each ends in a gate job: `app-gate`, `infra-gate` and `manifests-gate`. In `app.yml`, the `changes` job diffs the branch against its merge base and finds only payment-service. `build (payment-service)` runs gofmt, go vet and go test. It builds the image, tagged with the first 12 characters of the last commit that touched the folder, and scans it with Trivy. A fixable HIGH or CRITICAL finding fails the build. `push` and `bump` skip, the pull request never signs in to Azure, and its image never leaves the runner. `infra.yml` finds no root changed, `manifests.yml` validates every kustomization as it does on every pull request, and both gates pass.
2. **Merge.** The ruleset on main allows changes only through a pull request, uses merge commits, and needs all three gates to pass ([rulesets](../.github/rulesets/README.md)). A merge commit keeps the branch's commits, so the tag main builds matches the tag the pull request tested, unless main also changed the folder in the meantime.
3. **Build on main.** The push to main changes `app/services/**`, so `app.yml` runs again. `changes` diffs the push's own commits and lists payment-service only, so one build leg runs. In P9-11 the run started at 11:14:41.
4. **Push to ACR.** The `push` job signs in as `id-gh-app` with OIDC. In `app.yml`, only push and bump can get an Azure token, both as `id-gh-app` and only on main. That identity holds AcrPush and nothing else. The job pushes `payment-service:<tag>` and locks the tag with `--write-enabled false`, so nothing can overwrite it. A tag already in ACR isn't pushed again. In P9-11 the tag was locked at 11:16:42.
5. **Bump pull request.** The `bump` job sets the `newTag` line in `k8s/apps/payment-service/overlays/dev/kustomization.yaml`. A GitHub App commits it to `ci/bump-<sha>`, opens a pull request and turns on auto-merge. The App is needed because a pull request opened with `GITHUB_TOKEN` starts no workflows, so its gates would never report. The bump runs the same three gates and merges itself once they pass. It touches only `k8s/`, so it doesn't start `app.yml` again. In P9-11 bump PR [#237](https://github.com/tahmidachoudhury/aks-v2-platform/pull/237) merged at 11:17:41.
6. **Argo CD sync.** Each service is its own Argo CD Application tracking main. Argo CD polls the repo about every three minutes, sees that only the payment-service overlay changed, and auto-syncs that Application. The other eight run no operation. In P9-11 the sync started at 11:21:25, 3 min 44 s after the bump merged.
7. **Rollout.** The Deployment adds one new pod (`maxSurge: 1`). It removes an old pod only once the new pod passes `/healthz` (`maxUnavailable: 0`). The old pod leaves the Service endpoints, waits out a 5 s `preStop` sleep, fails `/healthz` while it drains and finishes its requests within the 45 s grace period ([Rollouts](../k8s/apps/README.md#rollouts)). If no new pod is Ready within 5 minutes, the rollout is marked failed, the old pods keep serving and Argo CD shows the service Degraded. Then follow the [rollback runbook](../argocd/README.md#rollback). In P9-11 the new pod logged `Payment service starting` at 11:21:28 and the rollout finished at 11:21:40.
8. **Live traffic.** Traefik receives requests on the public host and sends every path to api-gateway. The gateway checks the JWT and forwards `/api/payments` to `http://payment-service:8083`, whose endpoints now hold only new pods.

Only payment-service got a new ReplicaSet. The other eight kept their generations, and their last Argo CD operations stayed at the morning sync.

## How app and infra changes stay apart

Each workflow runs on main only for its own paths, signs in as its own identity, and has its own way to production:

| Workflow | Runs on a push to main that changes | What happens on main | Identity |
| --- | --- | --- | --- |
| `app.yml` | `app/services/**`, `app.yml` or its scripts, `scripts/ci/app-*.sh` | Builds, scans and pushes each changed service, then opens the bump pull request | `id-gh-app`, AcrPush only |
| `infra.yml` | `infra/**`, `infra.yml` or its scripts, `scripts/ci/infra-*.sh` | Checks each changed root. Applies `persistent` only, after two approvals in the `infra` environment. Never applies `platform` | `id-gh-infra`, only from the `infra` environment |
| `manifests.yml` | `k8s/**`, `argocd/**` or `manifests.yml` | Validates every kustomization and the `argocd/apps` chart. Deploys nothing | None |

- An app change can't start an infra apply, and an infra change can't build an image. A change that touches both runs both workflows, each on its own part.
- Pull request plans run as `id-gh-infra-plan`, which can read but change nothing. `id-gh-infra` trusts only the `infra` environment, so no branch push or manual run skips the reviewers ([github-oidc](../infra/modules/github-oidc/README.md)).
- The bump pull request changes only `k8s/`, so it never starts `app.yml` or `infra.yml`.
- The `platform` and `argocd` roots are applied from a laptop with `make up` each morning and destroyed with `make down` each evening ([infra](../infra/README.md)). CI plans `platform` on pull requests and validates `argocd`, but applies neither.

## Where Argo CD fits

Argo CD is the only thing that deploys to the cluster. No workflow holds cluster credentials or runs `kubectl`. CI's last step is a commit to Git, and Argo CD applies what is in Git.

- OpenTofu installs Argo CD and one root Application from `infra/argocd`. The root renders the [`argocd/apps`](../argocd/apps) chart into one Application per `k8s/` folder and one per service, synced in waves ([How the cluster comes up](../argocd/README.md#how-the-cluster-comes-up)).
- Every Application auto-syncs with selfHeal, and all but `data` prune. A merged change deploys with no click, and Argo CD reverts a hand edit to a managed field ([Sync policy](../argocd/README.md#sync-policy)).
- To roll back, revert the bump in Git, then revert or fix the source change. `kubectl rollout undo` doesn't hold, since selfHeal puts Git's tag back ([Rollback](../argocd/README.md#rollback)).
- Migrations run as an Argo CD hook in their own Application, in the wave before the services. Day to day, a migration merges before the release that needs it ([Database migrations](architecture-decisions.md#database-migrations)).
