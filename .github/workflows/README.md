# .github/workflows

GitHub Actions workflows: unit tests for each Go service (`test.yml`), image builds for each
service, OpenTofu plan and apply, and checks on manifests (`manifests.yml`). Workflows
authenticate to Azure with OIDC federated to Entra ID, never stored secrets.

`manifests.yml` builds every kustomization that isn't a Component, runs `helm lint --strict` on
the `argocd/apps` chart and renders it with `values.example.yaml`, and checks the output with
kubeconform against the Kubernetes schemas for the cluster's version and the CRDs catalog. It runs
on every pull request, with no paths filter, so its `manifests-gate` job reports on each one and can
be a required check, and on a push to main that changes `k8s/` or `argocd/`. kustomize,
kubeconform and helm are release binaries pinned by version and SHA256. The two schema sources are
pinned to a commit, and the Kubernetes version to 1.37.0: bump them by hand when an operator
upgrade brings a new CRD version or the cluster moves to a new minor version.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
