# .github/workflows

GitHub Actions workflows: checks, image builds and scans for each Go service (`app.yml`),
OpenTofu plan and apply, and checks on manifests. Workflows authenticate to Azure with OIDC
federated to Entra ID, never stored secrets.

`app.yml` works out which `app/services` folders a pull request or a push to main changed. Each
one gets gofmt, go vet and go test, a docker build tagged with the last commit that touched the
folder, and a Trivy scan. The full report goes to code scanning under `trivy-<service>`, and a
fixable HIGH or CRITICAL finding fails the build. A change to `app.yml`, or a manual run, builds
every service. It runs on every pull request, with no paths filter, so its `app-gate` job reports
on each one and can be a required check. Trivy is a release binary pinned by version and SHA256 in
the workflow.

GitHub only runs `.yml` and `.yaml` files here, so Actions ignores this README.

<!-- Throwaway line for the P8-02 docs-only CI check. Do not merge. -->
