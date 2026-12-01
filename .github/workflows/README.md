# .github/workflows

GitHub Actions workflows for checks, image builds and scans for each Go service (`app.yml`),
OpenTofu plan and apply, and manifest checks (`manifests.yml`). Workflows authenticate to Azure
with OIDC federated to Entra ID, never stored secrets.

`app.yml` finds which `app/services` folders a pull request or a push to main changed. Each one
gets gofmt, go vet and go test, a docker build tagged with the last commit that touched the folder,
and a Trivy scan. The full report goes to code scanning under `trivy-<service>`. A fixable HIGH or
CRITICAL finding fails the build.

On main, once a service's build passes, the `push` job pushes its scanned image to ACR as
`<service>:<tag>`, the name the dev overlays pin. This covers a push to main and a manual run on
main. It signs in to Azure as `id-gh-app` with OIDC. It is the only job that can get a token, so go
test never holds one. Pull requests and runs on other branches never sign in.

A tag already in ACR isn't pushed again, and pushes of one service run one at a time across runs.
Each tag is then locked with `--write-enabled false`, which stops an accidental overwrite or delete.
AcrPush can lift the lock, so it does not protect against a compromised main build.

A change to `app.yml`, or a manual run, builds every service. The workflow runs on every pull
request with no paths filter, so its `app-gate` job reports on each one and can be a required
check. Trivy is a release binary pinned by version and SHA256 in the workflow.

Each push to main diffs only its own commits, so the next push doesn't rebuild a service whose main
run failed, for example on a Trivy DB rate limit. To recover, use "Re-run failed jobs", or a manual
run, which builds every service.

`manifests.yml` builds every kustomization that isn't a Component. It runs `helm lint --strict` on
the `argocd/apps` chart and renders it with `values.example.yaml`. It checks each output with
kubeconform against the Kubernetes schemas for the cluster's version and the CRDs catalog, both
pinned to a commit in the workflow. Every check runs, then the job fails if any did.

It runs on every pull request with no paths filter, so the `manifests-gate` job reports on each one
and can be a required check. It also runs on a push to main that changes `k8s/`, `argocd/` or
`manifests.yml` itself.

kustomize, kubeconform and helm are release binaries pinned by version and SHA256. kustomize and
helm use the versions Argo CD bundles. Each component README gives the command to run the same
check on its own folder.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
