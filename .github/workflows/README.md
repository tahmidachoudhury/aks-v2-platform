# .github/workflows

GitHub Actions workflows for this repo: Go unit tests (`test.yml`), image builds, OpenTofu plan and
apply, and manifest checks (`manifests.yml`). Workflows authenticate to Azure with OIDC federated
to Entra ID, never stored secrets.

`manifests.yml` builds every kustomization that isn't a Component. It runs `helm lint --strict` on
the `argocd/apps` chart and renders it with `values.example.yaml`. It checks each output with
kubeconform against the Kubernetes schemas for the cluster's version and the CRDs catalog, both
pinned to a commit in the workflow. Every check runs, then the job fails if any did.

The workflow runs on every pull request with no paths filter, so the `manifests-gate` job reports
on each one and can be a required check. It also runs on a push to main that changes `k8s/`,
`argocd/` or `manifests.yml` itself.

kustomize, kubeconform and helm are release binaries pinned by version and SHA256. kustomize and
helm use the versions Argo CD bundles. Each component README gives the command to run the same
check on its own folder.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.
