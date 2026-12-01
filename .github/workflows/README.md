# .github/workflows

GitHub Actions workflows: unit tests for each Go service (`test.yml`), image builds for each
service, OpenTofu plan and apply, and checks on manifests (`manifests.yml`). Workflows
authenticate to Azure with OIDC federated to Entra ID, never stored secrets.

`manifests.yml` builds every kustomization that isn't a Component, renders the `argocd/apps`
chart with `values.example.yaml`, and checks the output with kubeconform against the Kubernetes
schemas and the CRDs catalog. It runs on every pull request, with no paths filter, so its
`manifests-gate` job reports on each one and can be a required check. kustomize, kubeconform and
helm are release binaries pinned by version and SHA256 in the workflow.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
