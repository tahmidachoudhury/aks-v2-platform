# Drills

**TL;DR:** This page holds the evidence for the P9 drills, one section per card. P9-10, the secrets
audit, ran on 2 December 2026 and passed. gitleaks 8.30.1 exits 0 over every public ref with the
committed [`.gitleaks.toml`](../.gitleaks.toml). No project identity holds a client secret and no
app registration exists. Every federated credential trusts only this repo's workflows or the
cluster's own service accounts. Local auth is off on storage, ACR, AKS and Service Bus, and secret
scanning has no alerts. The other eleven cards are pending.

Each drill records its date, what was run, the result and how long it took, with links to the README
commands it used and to its evidence. Screenshots go in
[`screenshots/drills/`](screenshots/drills/). The rulings behind this page are on
[#86](https://github.com/tahmidachoudhury/aks-v2-platform/issues/86) (D1 to D29).

## Redaction checklist

This repo is public. Before you paste or screenshot anything into it, check that none of these
appear:

- the ACR login server or registry name
- the Service Bus namespace or the Key Vault name
- client, tenant, subscription, object or principal IDs, and any other GUID from Azure
- the state storage account name
- public or private IP addresses and ranges
- tokens, JWTs, passwords, connection strings, keys and certificates
- kubeconfig contents and `az account show` output

For a screenshot, crop to the part that proves the point. Then open the image at full size and read
every line before committing, including window titles, prompts, tab names and browser address bars.
If you blur or box over a value, check it can't be read through the cover. If a value can't be
hidden cleanly, retake the screenshot with it filtered out. For pasted text, swap each value for a
placeholder such as `<acr-login-server>`.

If something slips through, rotate it first if it is a credential, then remove it from history.

## P9-01: Confirm all nine services healthy on AKS

Status: Pending. Card [#86](https://github.com/tahmidachoudhury/aks-v2-platform/issues/86).

## P9-02: Run the end-to-end flow through the dashboard

Status: Pending. Card [#87](https://github.com/tahmidachoudhury/aks-v2-platform/issues/87).

## P9-03: Prove persistence across pod restarts

Status: Pending. Card [#88](https://github.com/tahmidachoudhury/aks-v2-platform/issues/88).

## P9-04: Test a zero-downtime rollout under load

Status: Pending. Card [#89](https://github.com/tahmidachoudhury/aks-v2-platform/issues/89).

## P9-05: Drill: roll back a bad image

Status: Pending. Card [#90](https://github.com/tahmidachoudhury/aks-v2-platform/issues/90).

## P9-06: Test dead-lettering after repeated failures

Status: Pending. Card [#91](https://github.com/tahmidachoudhury/aks-v2-platform/issues/91).

## P9-07: Test payment-service outage behaviour

Status: Pending. Card [#92](https://github.com/tahmidachoudhury/aks-v2-platform/issues/92).

## P9-08: Test secret rotation

Status: Pending. Card [#93](https://github.com/tahmidachoudhury/aks-v2-platform/issues/93).

## P9-09: Test zone failure and pod rescheduling

Status: Pending. Card [#94](https://github.com/tahmidachoudhury/aks-v2-platform/issues/94).

## P9-10: Audit for hardcoded secrets and long-lived credentials

Status: Passed on 2 December 2026. Card
[#95](https://github.com/tahmidachoudhury/aks-v2-platform/issues/95).

A one-off audit run from a laptop, with no cluster and no CI job (D25). It covers git history, the
project's Entra ID identities (D26), local auth on the Azure services and the pipelines. All Azure
and GitHub calls were read-only. The audit took about 20 minutes, most of it triage. The gitleaks
scan itself takes under a second.

### gitleaks

gitleaks 8.30.1 (released 21 March 2026) is a release binary pinned by version and SHA256, as Trivy
is (D24). Each archive was checked against the release's checksums file:

| Archive | SHA256 |
| --- | --- |
| `gitleaks_8.30.1_darwin_arm64.tar.gz` | `b40ab0ae55c505963e365f271a8d3846efbc170aa17f2607f13df610a9aeb6a5` |
| `gitleaks_8.30.1_darwin_x64.tar.gz` | `dfe101a4db2255fc85120ac7f3d25e4342c3c20cf749f2c20a18081af1952709` |
| `gitleaks_8.30.1_linux_x64.tar.gz` | `551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb` |

To repeat the scan, set `ARCH` to `darwin_arm64`, `darwin_x64` or `linux_x64` and `SHA` to the
matching checksum. Then run this from the repo root. On Linux use `sha256sum -c -`.

```sh
V=8.30.1
curl -sSfLO "https://github.com/gitleaks/gitleaks/releases/download/v$V/gitleaks_${V}_$ARCH.tar.gz"
echo "$SHA  gitleaks_${V}_$ARCH.tar.gz" | shasum -a 256 -c -
tar -xzf "gitleaks_${V}_$ARCH.tar.gz" gitleaks
git clone --mirror https://github.com/tahmidachoudhury/aks-v2-platform.git /tmp/aks-v2.git
./gitleaks git --config .gitleaks.toml --log-opts="--all" --redact /tmp/aks-v2.git
```

Scope, as of 2 December 2026: every branch and pull request head in a fresh mirror clone of the
public repo, so every ref anyone can fetch, including merged and deleted `tc/*` branches. gitleaks
scanned 309 commits, 1.9 MB.

Result: exit 0, no leaks, with the committed config. The default rules alone also find nothing.

The default rules look for known token formats and high-entropy strings, so they miss short,
readable passwords. The config adds three rules. The first catches a literal value given to any key
containing `password` or `secret` in any case, such as `client_secret`, `adminPassword` or
`MSSQL_SA_PASSWORD`. The others catch a Service Bus `SharedAccessKey` and the password in a
connection URL, with or without a user name. Without its allowlists they raise 53 findings. Two are
Go variables assigned from other variables, which one allowlist entry skips for `.go` files. The
other 51 are all known local or test values:

| Rule | File | Findings | Why it's allowed |
| --- | --- | --- | --- |
| `connection-url-password` | `app/docker-compose.yml` | 7 | Compose Postgres password in `DATABASE_URL` |
| `hardcoded-credential` | `app/docker-compose.yml` | 1 | Compose `POSTGRES_PASSWORD`, the same value |
| `hardcoded-credential` | `app/docker-compose.yml` | 2 | `MSSQL_SA_PASSWORD` for the emulator's SQL Edge |
| `hardcoded-credential` | `app/docker-compose.yml` | 1 | Compose `JWT_SECRET`, local tokens only |
| `hardcoded-credential` | `app/docker-compose.yml` | 1 | Compose `SHIPPING_WEBHOOK_SECRET` |
| `hardcoded-credential` | `app/docker-compose.yml` | 1 | Compose `ADMIN_PASSWORD` for the local admin (P9-12) |
| `hardcoded-credential` | `app/docker-compose.yml` | 4 | LocalStack AWS key, before the Service Bus swap |
| `hardcoded-credential` | `app/services/api-gateway/main.go` | 1 | Public `JWT_SECRET` default, removed by #125 |
| `hardcoded-credential` | `app/services/api-gateway/main_test.go` | 12 | Test login passwords and signing key |
| `hardcoded-credential` | `app/services/shipping-service/main_test.go` | 4 | Test webhook secret |
| `hardcoded-credential` | `app/services/dashboard-api/static/index.html` | 3 | UI login from before P9-12, when no password was checked |
| `hardcoded-credential` | `k8s/apps/README.md` | 1 | Wrong password in an example login that must fail |
| `hardcoded-credential` | `k8s/loadtest/script.js` | 1 | k6 customer login, any password accepted |
| `hardcoded-credential` | `k8s/data/postgres/*` | 3 | A psql variable name, not a value |
| `servicebus-shared-access-key` | `app/docker-compose.yml` | 4 | The emulator's placeholder `SAS_KEY_VALUE` |
| `servicebus-shared-access-key` | `app/services/*/main_test.go` | 5 | Unit test strings for 127.0.0.1:1 |

Each allowlist entry names one value, the rule it may match and the files it may appear in, so the
same value anywhere else is still reported. A control repo held seven samples in files outside those
scopes: three allowed values, a quoted value under a lowercase `client_secret` key, a bare
`password` key, a Redis URL with an empty user, and a test password in a non-test Go file. All
seven were reported. Tuning the rules removed false positives from comments, references such as
`secretKey:` and `secretName:`, function calls and placeholders such as `<password>`. No finding
looked like a real secret.

### Entra ID identities

Only the project's identities were inspected (D26): every user-assigned identity in the
`rg-aks-v2-*` resource groups, and app registrations searched by the project's names.

| Identity | Resource group | Used by | Federated credentials |
| --- | --- | --- | --- |
| `id-gh-infra` | `rg-aks-v2-identity` | infra apply | 1, GitHub `environment:infra` |
| `id-gh-infra-plan` | `rg-aks-v2-identity` | infra plan on pull requests | 1, GitHub `pull_request` |
| `id-gh-app` | `rg-aks-v2-identity` | image builds | 1, GitHub `ref:refs/heads/main` |
| `id-order-service` | `rg-aks-v2-persistent` | order-service | 1, `apps:order-service` |
| `id-payment-service` | `rg-aks-v2-persistent` | payment-service | 1, `apps:payment-service` |
| `id-shipping-service` | `rg-aks-v2-persistent` | shipping-service | 1, `apps:shipping-service` |
| `id-worker` | `rg-aks-v2-persistent` | worker | 1, `apps:worker` |
| `id-external-secrets` | `rg-aks-v2-persistent` | External Secrets Operator | 1, `platform:external-secrets` |
| `id-external-dns` | `rg-aks-v2-persistent` | ExternalDNS | 1, `platform:external-dns` |
| `id-keda` | `rg-aks-v2-persistent` | KEDA | 1, `platform:keda-operator` |
| `aks-v2-platform-agentpool` | AKS node resource group | kubelet, ACR pulls | 0, none needed |

The three GitHub credentials trust `token.actions.githubusercontent.com` with audience
`api://AzureADTokenExchange`. Their subjects name this repo by its immutable owner and repo IDs.

The seven workload credentials come from the platform root
(`azurerm_federated_identity_credential.workload` in `infra/platform/main.tf`). They were read
again once its apply had finished. Each trusts the cluster's own OIDC issuer, which matched the
issuer AKS reports, with audience `api://AzureADTokenExchange` and the subject
`system:serviceaccount:<namespace>:<service account>` shown in the table. The subjects match
`local.workload_identities` in the same file.

Every identity has 0 client secrets. Each also shows one certificate in Entra ID: an
`AsymmetricX509Cert` with usage `Verify`, valid for 90 days. Azure creates and rolls it for every
managed identity, and no one, administrators included, can read it. No identity has an application
object behind it.

App registration searches by display name prefix (`aks-v2`, `aks`, `v2`, `order`, `github`, `bump`,
`id-gh` and `platform`) found none created by the project. The two `aks` matches are Microsoft's own
service principals for AKS features, owned by another tenant.

### Local auth

| Service | Setting | Live value | Config |
| --- | --- | --- | --- |
| State storage account | `allowSharedKeyAccess` | false | `infra/bootstrap/main.tf` |
| State storage account | `defaultToOAuthAuthentication` | true | `infra/bootstrap/main.tf` |
| ACR | `adminUserEnabled` | false | `infra/modules/acr/main.tf` |
| AKS | `disableLocalAccounts` | true, Azure RBAC on | `infra/modules/aks/main.tf` |
| Service Bus | `disableLocalAuth` | true | `infra/modules/servicebus/main.tf` |

The state account is the only storage account in the project's resource groups. AKS and the
Service Bus namespace were read after the platform apply had finished, with both in state
`Succeeded`. The cluster also has its OIDC issuer and Workload Identity turned on.

### Pipelines

A grep of `.github/` for client secrets, storage keys and SAS tokens (`client_secret`,
`ARM_CLIENT_SECRET`, `AZURE_CREDENTIALS`, `creds:`, `SharedAccessKey`, `AccountKey`, `sig=`,
`--auth-mode key` and similar) finds nothing. Every Azure sign-in uses OIDC with a client ID.

The repo has 13 secrets and no variables. The `infra` environment has none, nor do Dependabot or
Codespaces.

| Kind | Secrets |
| --- | --- |
| IDs | `AZURE_CLIENT_ID_APP`, `AZURE_CLIENT_ID_INFRA`, `AZURE_CLIENT_ID_INFRA_PLAN`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID`, `OPERATOR_OBJECT_IDS`, `BUMP_APP_ID` |
| Names | `ACR_NAME`, `KEY_VAULT_NAME`, `SERVICEBUS_NAMESPACE_NAME`, `TFSTATE_STORAGE_ACCOUNT` |
| IP ranges | `KEY_VAULT_ALLOWED_IP_RANGES`, the operators' ranges for the vault firewall |
| Credential | `BUMP_APP_PRIVATE_KEY` |

They are secrets so the public logs mask them. Only the App key grants access.

GitHub secret scanning and push protection are on. There are 0 open and 0 resolved alerts.

### The GitHub App key

`BUMP_APP_PRIVATE_KEY` is the one long-lived credential, and it is accepted (D27). It belongs to the
GitHub App `aks-v2-bump-tahmidachoudhury`, which the `bump` job in `app.yml` uses to open the image
tag pull requests. Its scope:

- installed on this repo only
- contents and pull requests read and write, metadata read
- no Azure access: it can't sign in to Azure, and no identity trusts it
- the token it mints lasts an hour, and the job asks only for contents and pull requests

GitHub App keys don't expire, so you rotate it by hand. The steps are under [The bump
App](../.github/workflows/README.md#the-bump-app). Moving it to an environment only `main` can use
is a known follow-up, noted there.

## P9-11: Confirm the pipeline deploys only what changed

Status: Pending. Card [#96](https://github.com/tahmidachoudhury/aks-v2-platform/issues/96).

## P9-12: Admin login checks a password

Status: Pending. Card [#217](https://github.com/tahmidachoudhury/aks-v2-platform/issues/217).
