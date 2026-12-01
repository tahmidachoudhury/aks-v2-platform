# .github/workflows

GitHub Actions workflows for this repo: unit tests for each Go service (`test.yml`), image builds for each service, OpenTofu plan and apply, and manifest checks (`manifests.yml`). Workflows authenticate to Azure with OIDC federated to Entra ID, never stored secrets.

`manifests.yml` runs `make validate-manifests`. This builds every kustomization that isn't a Component and runs `helm lint --strict` on the `argocd/apps` chart. It renders the chart with `values.example.yaml` and checks the output with kubeconform against the Kubernetes schemas for the cluster's version and the CRDs catalog. The schema pins live in the Makefile, so a local run checks exactly what CI does.

The workflow runs on every pull request, with no paths filter, so its `manifests-gate` job reports on each one and can be a required check. It also runs on a push to main that changes `k8s/`, `argocd/` or `manifests.yml`.

kustomize, kubeconform and helm are release binaries pinned by version and SHA256. kustomize and helm use the versions Argo CD bundles.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
