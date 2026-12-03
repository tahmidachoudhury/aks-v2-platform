# Drills

**TL;DR:** This page holds the evidence for the P9 drills, one section per card. Seven of the
twelve have passed, all on 2 December 2026. P9-10, the secrets audit, found no leaked secret in any
public ref and no long-lived credential beyond the accepted GitHub App key. Six live drills passed
on the cluster in session A:

- P9-01: all nine services Ready and all 23 Applications Synced and Healthy on the Go 1.27 images.
- P9-11: a payment-service change built, pushed and redeployed payment-service and nothing else.
- P9-04: a new api-gateway rolled out under k6 with 0 failed requests out of 113,410.
- P9-05: a crashing notification-service image was rolled back by a git revert, 580 s after the
  rollout was marked failed, with no failed health check.
- P9-08: the Postgres password rotated, and exactly the seven expected workloads restarted.
- P9-12: admin login checks a password from Key Vault, and the JWT key rotated.

P9-02, P9-03, P9-06, P9-07 and P9-09 are pending.

Each drill records its date, what was run, the result and how long it took, with links to the README
commands it used and to its evidence. All times are UTC. Screenshots go in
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

Status: Passed on 2 December 2026. Card
[#86](https://github.com/tahmidachoudhury/aks-v2-platform/issues/86).

The first drill of session A, on a fresh cluster from `make up`
([Daily routine](../infra/README.md#daily-routine)). It was also the first rollout of the Go 1.27
images, so it included the Service Bus smoke test (D3).

### What was run

`make up` applied platform, 40 to add, from 10:32:30 to 10:41:52 (9 min 22 s). It then applied
argocd, 3 to add, from 10:42:11 to 10:43:08, and Argo CD brought up the rest. The checks were
criterion 4 and the P6-05 Service Bus block in the apps README's
[Proving it](../k8s/apps/README.md#proving-it), and the Application list from P7-02 in the argocd
README's [Proving it](../argocd/README.md#proving-it).

### Result

- All nine workloads were Ready: 14 pods, 0 restarts. api-gateway, order-service,
  inventory-service, payment-service and shipping-service ran 2/2. notification-service,
  dashboard-api, the worker and the scheduler StatefulSet ran 1/1.
- Every running tag matched its dev overlay's `newTag` and the last commit to its folder.
  `1e73c216e2e2` for api-gateway, order-service, payment-service, shipping-service and the worker,
  `3b0014473119` for inventory-service, notification-service, dashboard-api and the scheduler.
- The root and all 22 children read Synced and Healthy at 10:58:56, 15 min 48 s after the argocd
  apply finished.
- `/api/orders/healthz`, `/api/payments/healthz` and `/api/shipping/healthz` on the public host each
  returned `"servicebus":"ok"`. A customer login and `POST /api/orders/` created order 1. The worker
  logged `Processing event: order.created`, then `Successfully processed` at 10:59:27. The
  `order-events` queue read 0 active and 0 dead-lettered. keda-operator logged no line matching
  `AADSTS|401|403|tls handshake|x509` in 20 minutes, and the worker's ScaledObject was Ready. The
  post-quantum TLS handshake worked, so the card's fallback wasn't needed.

### Deviations

No Argo CD screenshot was taken, though D1 asked for one. The UI needs the admin password over a
port-forward. The kubectl output above stands in for it.

## P9-02: Run the end-to-end flow through the dashboard

Status: Pending. Card [#87](https://github.com/tahmidachoudhury/aks-v2-platform/issues/87).

## P9-03: Prove persistence across pod restarts

Status: Pending. Card [#88](https://github.com/tahmidachoudhury/aks-v2-platform/issues/88).

## P9-04: Test a zero-downtime rollout under load

Status: Passed on 2 December 2026. Card
[#89](https://github.com/tahmidachoudhury/aks-v2-platform/issues/89).

A real new api-gateway version rolled out through the pipeline under k6 load (D9, D10). Every k6
request goes through the gateway. PR
[#242](https://github.com/tahmidachoudhury/aks-v2-platform/pull/242) added a startup log line. The
rollout follows [Rollouts](../k8s/apps/README.md#rollouts).

### What was run

`make loadtest DURATION=30m RATE=10` ([Run it](../k8s/loadtest/README.md#run-it)), then the key
check in
[Check each pod is its own client](../k8s/loadtest/README.md#check-each-pod-is-its-own-client). It
showed three `rate:*` keys, one per k6 pod. Then #242 merged.

| Time | Event |
| --- | --- |
| 14:48:38 | k6 started, 30 minutes |
| 14:50:24 | #242 merged. Run [46907314133](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46907314133) built and pushed api-gateway only |
| 14:53:17 | Bump PR [#243](https://github.com/tahmidachoudhury/aks-v2-platform/pull/243) to `fac6c9115d52` merged itself (`5939eef`) |
| 14:55:35 | Argo CD synced api-gateway. New ReplicaSet and its first pod created |
| 14:55:40 | First new pod Ready |
| 14:55:46 | Second new pod Ready, rollout complete |
| about 15:19 | k6 finished |

From merge to rollout complete took 5 min 22 s. The rollout itself took 11 s.

### Result

- `make loadtest` exited 0. The Job read Complete 3/3 and all three k6 pods exited 0.
  `http_req_failed` was 0 of 37,804, 0 of 37,804 and 0 of 37,802, so 0 of 113,410 in all. Checks
  passed 100% (login 200, order created, dashboard page 200), so there were no 429s. p95 latency was
  4.35 to 4.88 ms per pod, and the slowest request took 442 ms.
- The new ReplicaSet, with image `fac6c9115d52` and generation 6 to 7, was created at 14:55:35 and
  finished at 14:55:46, inside the k6 window. Both new pods logged
  `API Gateway starting, drain delay 5s` and had 0 restarts.

### Deviations

The optional `RATE=40` run wasn't done, so a surge pod for a service at three or more replicas is
still untested.

## P9-05: Drill: roll back a bad image

Status: Passed on 2 December 2026. Card
[#90](https://github.com/tahmidachoudhury/aks-v2-platform/issues/90).

A startup crash shipped through the normal pipeline and was rolled back by reverting its bump (D12,
D13). PR A, [#240](https://github.com/tahmidachoudhury/aks-v2-platform/pull/240), made
notification-service exit at startup unless `P9_05_DRILL` was set. Its checks passed. The rollback
followed [Standard: revert the tag bump](../argocd/README.md#standard-revert-the-tag-bump), with
Argo CD polling on its own schedule and no forced refresh. The drill also exercises the rollback
runbook for [#78](https://github.com/tahmidachoudhury/aks-v2-platform/issues/78) (P7-06).

Before it, notification-service ran one replica of `3b0014473119` at generation 2, with
`maxSurge: 1` and `maxUnavailable: 0` ([Rollouts](../k8s/apps/README.md#rollouts)).

### Timeline

| Step | Time | Event |
| --- | --- | --- |
| T0 | 15:22:25 | #240 merged (`6cc6886`). Run [46913781051](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46913781051) built and pushed notification-service only |
| T1 | 15:25:17 | Bump PR [#244](https://github.com/tahmidachoudhury/aks-v2-platform/pull/244) to `d1c0d0baea59` merged itself (`2a1f47c`) |
| T2 | 15:27:08 | Argo CD synced. By 15:27:15 the new pod was in CrashLoopBackOff, logging `P9-05 drill: notification-service refuses to start without P9_05_DRILL`. The old pod stayed Ready |
| T3 | 15:32:09 | `ProgressDeadlineExceeded`, and the Application turned Degraded |
| T4 | 15:38:26 | PR B, [#245](https://github.com/tahmidachoudhury/aks-v2-platform/pull/245), merged (`c45703e`): a revert of the #244 bump |
| T5 | 15:41:49 | Argo CD synced. notification-service back on `3b0014473119` at generation 4, Healthy |

Rollback time: T5 minus T3 is 580 s (9 min 40 s), and T5 minus T2 is 881 s (14 min 41 s). Of
that, 203 s was T4 to T5, the wait for Argo CD's poll and the rollout.

### Result

- The timeline above comes from the PR merge times, Argo CD's history and the Deployment's
  conditions.
- Snapshots at 15:23:11 and 15:41:59 show the same image, generation, ReplicaSet and pod UIDs for
  api-gateway, dashboard-api, inventory-service, order-service, payment-service, shipping-service
  and the scheduler. No Application but notification-service ran an operation. The worker is the
  exception under Deviations.
- A curl loop on `/api/notifications/healthz` every 2 s sent 535 requests from 15:23:24 to 15:42:00.
  Every one returned 200. The old pod served throughout, kept its UID and had 0 restarts.

### Clean-up

PR C, [#246](https://github.com/tahmidachoudhury/aks-v2-platform/pull/246), reverted #240's source
change and merged at 16:37:32 (`c6cf597`). Run
[46927324060](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46927324060) built
and pushed `48531e55906b` and opened bump PR
[#247](https://github.com/tahmidachoudhury/aks-v2-platform/pull/247) at 16:42:44. The bump App
merged it at 16:58:06 (`6435b54`), with no manual step. Argo CD synced at 17:01:18, and the rollout
finished at 17:01:23 with 0 restarts.

A second curl loop ran from 16:38:46. Of its 655 requests, 653 returned 200 and two returned 503,
at 17:01:29 and 17:01:31. That was just after the rollout, while the old pod shut down. The services
fail `/healthz` on purpose while they drain, so the 503s are most likely the old pod's own answer
over a connection the gateway still held. This wasn't looked into further. The card's curl criterion
covers T0 to T5, not the clean-up.

### Deviations

- The worker's generation went from 3 to 7 and its pods from 5 to 2 during the drill. KEDA did
  that, scaling on the Service Bus queue between 15:22 and 15:32, not Argo CD. The ReplicaSet and
  its revision stayed the same, the two pods left kept their UIDs, and the worker's Application ran
  no operation.
- A GitHub incident affecting Webhooks and Actions, from 16:26, held up #247's `pull_request`
  event. Its checks didn't start until about 16:57:50, about 15 minutes late.
- After the clean-up rollout, Argo CD showed notification-service Degraded from 17:01:34 to
  17:02:34. The HPA reported `FailedGetResourceMetric` because the new pod had no metrics yet. The
  pod was Ready throughout, and every Application then read Synced and Healthy. api-gateway did the
  same in P9-12.

## P9-06: Test dead-lettering after repeated failures

Status: Pending. Card [#91](https://github.com/tahmidachoudhury/aks-v2-platform/issues/91).

## P9-07: Test payment-service outage behaviour

Status: Pending. Card [#92](https://github.com/tahmidachoudhury/aks-v2-platform/issues/92).

## P9-08: Test secret rotation

Status: Passed on 2 December 2026. Card
[#93](https://github.com/tahmidachoudhury/aks-v2-platform/issues/93).

A hard cut of the Postgres password with the cluster up (D19, D20), by steps 1, 2 and 4 of
[Rotating a password](../k8s/data/README.md#rotating-a-password). Redis wasn't rotated (D21).

### What was run

Step 1: PR [#232](https://github.com/tahmidachoudhury/aks-v2-platform/pull/232) bumped
`postgres-password` in `generated_secrets`. Its infra run,
[46868917784](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46868917784), failed
at the head check on purpose: [#234](https://github.com/tahmidachoudhury/aks-v2-platform/pull/234)
had merged after it, so the run would have applied stale infra. #234's run,
[46869225062](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46869225062) on
`798fc19`, held both changes. It planned 1 to add (`admin-password`, for P9-12), 1 to change
(`postgres-password`) and 0 to destroy. Tahmid approved it, and it applied at 14:14:30. Nothing in
the cluster moved before step 2, since every copy syncs only on `force-sync`.

| Step | Start | End | Took |
| --- | --- | --- | --- |
| 2: force-sync `postgres-credentials`, wait for the mounted file, run `app-role.sql` | 14:16:10 | 14:17:02 | 52 s |
| 4: force-sync the seven services' copies and `db-migrate`, wait for the rollouts | 14:17:07 | 14:17:24 | 17 s |

In step 2 the ExternalSecret was Ready in 1 s, and the kubelet refreshed the mounted file in 51 s.
New database connections failed from the `app-role.sql` run to the last rollout, 14:17:02 to
14:17:24, so 22 s. The old pods' readiness returned 503 in that window, as the runbook warns. From
the apply to the last rollout took about 3 minutes.

### Result

- The Key Vault version of `postgres-password` changed, updated at 14:14:04. `postgres-credentials`
  and the eight ExternalSecrets in `apps`, the seven `-postgres` copies and `db-migrate`, refreshed
  on their force-sync after the apply.
- Exactly seven workloads rolled: dashboard-api (generation 1 to 2), inventory-service (2 to 3),
  notification-service (1 to 2), order-service (2 to 3), payment-service (3 to 4),
  shipping-service (2 to 3) and the scheduler StatefulSet (1 to 2). Every new pod had 0 restarts.
- api-gateway stayed at generation 2 and the worker at 1. Their pods, `postgres-0` and `redis-0`
  kept their UIDs.
- At 14:18:44 a register, login and `POST /api/orders/` returned 201 with order 2, and the worker
  processed its `order.created` the same second. All five `/api/*/healthz` returned ok. The calls
  went through a port-forward to `svc/api-gateway`, since the public host had the staging
  certificate until P9-02.
- The seven services' logs showed 0 authentication or SQLSTATE errors, and `postgres-0` logged 0
  `authentication failed` lines over 5 minutes.

### Deviations

- It ran in session A, not session C as the card planned.
- The apply came from #234's run, not #232's, as above. It also created `admin-password` for P9-12.
- The session notes don't record the data README's separate `app` login check. The services'
  logins with the new password and the clean `postgres-0` log stand in for it.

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

Status: Passed on 2 December 2026. Card
[#96](https://github.com/tahmidachoudhury/aks-v2-platform/issues/96).

The first pipeline event of session A. The same payment-service change also proves P8-02's merge
build and P8-05 criteria 1 and 2 (D28). PR
[#235](https://github.com/tahmidachoudhury/aks-v2-platform/pull/235) added a startup log line to
payment-service (D29). No load test ran alongside, so no HPA could move another Deployment. The
pipeline is described in [workflows](../.github/workflows/README.md) and
[Images](../k8s/apps/README.md#images).

### What was run

#235's own run built only `build (payment-service)` and skipped push and bump. Generations and
Argo CD operation times for all nine were recorded at 11:00:27, before the merge.

| Time | Event |
| --- | --- |
| 11:14:41 | #235 merged. Run [46869267751](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46869267751) started |
| 11:16:42 | The push job locked `payment-service:3264218466f6` |
| 11:17:41 | Bump PR [#237](https://github.com/tahmidachoudhury/aks-v2-platform/pull/237) merged itself |
| 11:21:25 | Argo CD synced payment-service, initiated by automated sync |
| 11:21:28 | The new pod logged `Payment service starting` |
| 11:21:40 | Rollout finished |

From merge to the new code running took 6 min 47 s. From the bump merge to the sync took 3 min 44 s,
Argo CD's poll.

### Result

- The main run had one build leg and one push leg, both payment-service, plus changes, bump and
  app-gate, all green. The push log reads
  `payment-service:3264218466f6 is locked with write-enabled false.`
- The bump App opened and merged #237. It changes one line in one file,
  `k8s/apps/payment-service/overlays/dev/kustomization.yaml`.
- After the merge, only payment-service got a new ReplicaSet, its generation going from 2 to 3, and
  only its Application ran an operation. The other eight kept their generations, and their last operations
  stayed at 10:56:06 to 10:56:12 from the morning sync.

### Deviations

No screenshots were taken, though the card listed five for the README walkthrough. The run, its push
log and the bump PR's diff are public on GitHub and linked above. kubectl output and Argo CD
operation times stand in for the Argo CD UI and the ReplicaSet list.

## P9-12: Admin login checks a password

Status: Passed on 2 December 2026. Card
[#217](https://github.com/tahmidachoudhury/aks-v2-platform/issues/217).

Admin login now checks a password from Key Vault. It landed in three PRs, in the order
[Admin login](../k8s/apps/README.md#admin-login) sets out, with its checks between steps. The last
step rotated the JWT key, which ended every token issued before it.

### What was run

| PR | Change | What happened |
| --- | --- | --- |
| A, [#234](https://github.com/tahmidachoudhury/aks-v2-platform/pull/234) | Adds `admin-password` | Applied at 14:14:30 by run [46869225062](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46869225062), the same apply as P9-08 |
| B, [#236](https://github.com/tahmidachoudhury/aks-v2-platform/pull/236) | The gateway checks the password; the dashboard asks for it | Merged 14:21:00. Run [46901559722](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46901559722) built and pushed api-gateway and dashboard-api only. Bump [#241](https://github.com/tahmidachoudhury/aks-v2-platform/pull/241), two files with one line each, merged 14:24:35. Argo CD synced api-gateway at 14:25:29 and dashboard-api at 14:27:17 |
| C, [#238](https://github.com/tahmidachoudhury/aks-v2-platform/pull/238) | Sets `ADMIN_EMAILS`, bumps `jwt-secret` | Merged 14:32:38. Argo CD synced the new ConfigMap at 14:34:57. Run [46903820819](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46903820819) applied at 14:42:15 |

Before C merged, the gate check read `want`, `pinned` and `running` all at `ecea8fb01a69` for both
services, with both rollouts done. The api-gateway Secret held `ADMIN_PASSWORD` and `JWT_SECRET`.
Before C's apply was approved, both gateway pods ran on the ConfigMap with
`ADMIN_EMAILS=admin@platform.local`. The refreshed plan was 0 to add, 1 to change (`jwt-secret`)
and 0 to destroy, and the `jwt-secret` version changed. At 14:44:18 a force-sync of the
api-gateway ExternalSecret made Reloader roll the gateway, generation 5 to 6, done at 14:44:31
(13 s).

### Result

- `admin@platform.local` with a wrong password got 401. The password from Key Vault got 200 with
  role `admin`, and that token got 200 from `GET /api/dashboard/summary`.
- A customer login got role `customer`, 403 from the dashboard summary and 200 from `/api/orders/`.
  No bearer, an empty one and a junk one each got 401.
- A token signed with the previous JWT key got 401 on the dashboard summary. One signed with the
  current key got 200.
- The dashboard asks for the password (#236). Git holds no password the cluster accepts, only
  Compose's local one (P9-10).
- Every pod had 0 restarts.

### Deviations

- The old-key check used tokens signed locally (HS256, role `admin`) with the previous and current
  Key Vault versions of `jwt-secret`. The pass meant to capture real tokens before the rotation
  failed because its port-forward wasn't up, so none were captured.
- The checks went to the gateway through a port-forward, as in P9-08, not through the public host
  the card names. The public host still had the staging certificate.
- #238 conflicted with #232 and #234 on adjacent `generated_secrets` lines and was rebased
  (`729364c`). Its PR plan then changed `jwt-secret` only.
- #236's infra run,
  [46901559731](https://github.com/tahmidachoudhury/aks-v2-platform/actions/runs/46901559731), came
  from a README-only change under `infra/`. It waited for approval and held the persistent
  apply lock, so Tahmid rejected it to let #238's run start. Keeping `*.md` out of `infra.yml`'s
  paths is a follow-up.
- Argo CD showed api-gateway Degraded for about a minute after C's ConfigMap rollout, because the
  HPA had no metrics for the new pods yet. It turned Healthy on its own.
