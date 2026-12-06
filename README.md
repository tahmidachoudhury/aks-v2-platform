<div align="center">

# AKS v2 Platform

**A nine-service order platform on Azure Kubernetes Service, run like production and rebuilt every working day.**

Go services, Postgres and Redis on one AKS cluster across three zones. OpenTofu builds Azure and the cluster,
Argo CD installs what runs in it from Git, and GitHub Actions ships only the service that changed.

[![app](https://img.shields.io/github/actions/workflow/status/tahmidachoudhury/aks-v2-platform/app.yml?branch=main&label=app)](https://github.com/tahmidachoudhury/aks-v2-platform/actions/workflows/app.yml)
[![infra](https://img.shields.io/github/actions/workflow/status/tahmidachoudhury/aks-v2-platform/infra.yml?branch=main&label=infra)](https://github.com/tahmidachoudhury/aks-v2-platform/actions/workflows/infra.yml)
[![manifests](https://img.shields.io/github/actions/workflow/status/tahmidachoudhury/aks-v2-platform/manifests.yml?branch=main&label=manifests)](https://github.com/tahmidachoudhury/aks-v2-platform/actions/workflows/manifests.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/tahmidachoudhury/aks-v2-platform?filename=app%2Fservices%2Fapi-gateway%2Fgo.mod)](app/services/api-gateway/go.mod)

[Quick start](#quick-start) · [Screenshots](#screenshots) · [Diagram](#architecture-diagram) · [Decisions](#architecture-decisions) · [Pipeline](#deployment-pipeline) · [Secrets](#secrets) · [Storage](#storage-and-restore) · [Scaling](#scaling) · [Migrations](#database-migrations) · [Observability](#observability) · [Things to consider](#things-to-consider) · [Drills](docs/drills.md)

</div>

---

**TL;DR:** A production-style platform for a nine-service order system on AKS. OpenTofu builds Azure in roots split by lifecycle, Argo CD installs everything in the cluster from this repo, and GitHub Actions builds, scans and deploys only the service that changed. The cluster is destroyed every evening and rebuilt every working day to stay within about £100 a month, so it must come back with no manual steps beyond approving the applies.

- **Rebuilt from Git every working day.** `make up` applies the platform root, then Argo CD. Argo CD brings up the rest in sync waves: node pools, secrets, ingress, data, migrations, then the nine services. `make down` removes it all each evening.
- **Ships only what changed.** `app.yml` tests, builds and Trivy-scans each changed service and pushes it to ACR, tagged with its last commit. A GitHub App opens the pull request that pins the new tag, and Argo CD syncs that service.
- **No long-lived Azure credentials.** GitHub Actions signs in with OIDC federated to Entra ID. Services that call Azure use Microsoft Entra Workload ID. Secrets come from Key Vault through External Secrets Operator.
- **Drilled live.** Eleven drills ran on the cluster, among them bad-image rollback, dead-lettering, a payment outage, secret rotation, a Postgres kill, zone failure and rollout under load. Times and results are in [docs/drills.md](docs/drills.md).
- **Costed where cost decides.** Each infrastructure choice is priced from the Azure Retail Prices API and vendor pages, and says where a production team would choose differently.

---

## Quick start

Locally, the nine services run in Docker Compose against Postgres, Redis and the Service Bus emulator:

```bash
cd app
docker compose up --build
```

The dashboard is at `http://localhost:8080/`. [Local Development](app/README.md#local-development) has the admin login and what start-up waits for.

On Azure, apply `bootstrap` and `persistent` once by hand ([Apply order](infra/README.md#apply-order)). `infra/backend.hcl` and each root's `terraform.tfvars` stay out of Git. After that, the daily routine is three targets:

```bash
make init   # once per checkout: tofu init for each remote root
make up     # morning: platform, a kubeconfig, then argocd. Argo CD installs the rest
make down   # evening: argocd, then platform. The cluster goes with everything in it
```

The service images must already be in ACR. `app.yml` pushes them from main, or `make images` builds them. Each `tofu apply` shows its plan and waits for `yes`. `make help` lists every target, including the drills `make restore-drill` and `make loadtest`. The Argo CD UI is behind a port-forward ([The UI](argocd/README.md#the-ui)).

## Screenshots

| Admin dashboard | Argo CD |
| :---: | :---: |
| ![Admin dashboard](docs/screenshots/readme/dashboard.png) | ![Argo CD](docs/screenshots/readme/argocd.png) |

| New Relic service dashboard |
| :---: |
| ![New Relic service dashboard](docs/screenshots/readme/newrelic.png) |

---

## Architecture diagram

_Written under P10-09 (#105)._

## Architecture decisions

Nine Go services run in one AKS cluster, on a system pool and Node Auto Provisioning pools across three zones. Postgres and Redis are StatefulSets on zone-redundant Premium SSD. Service Bus carries the events. Traefik behind an Azure Standard Load Balancer takes all inbound traffic. Anything that must survive the evening destroy (DNS zone, Key Vault, ACR, identities) lives in the `persistent` root, which is never destroyed. Full records, with options, prices and sources, are in [docs/architecture-decisions.md](docs/architecture-decisions.md).

| Decision | Choice | What it costs us |
| --- | --- | --- |
| [Event bus](docs/architecture-decisions.md#event-bus) | Service Bus Standard, one queue with a dead-letter queue | No private endpoint. Only Premium has one, at about $677 a month against $10, so an IP firewall admits only the cluster's egress IP |
| [Manifest tooling](docs/architecture-decisions.md#manifest-tooling) | Kustomize for our services, Helm for third-party software | Two tools to learn and two source types in Argo CD |
| [Postgres](docs/architecture-decisions.md#postgres) | One-replica StatefulSet on a 20Gi zone-redundant disk | No HA and no point-in-time restore. A pod move is downtime, and backups are ours to build and test |
| [Autoscaling](docs/architecture-decisions.md#autoscaling) | HPA on CPU for the seven HTTP services, KEDA on queue depth for the worker. scheduler, Postgres and Redis stay at one | Postgres connections, not CPU, cap the replica counts |
| [Observability](docs/architecture-decisions.md#observability) | New Relic | Free for one engineer under 100 GB a month, but the dearest per user for a team. NRQL dashboards and alerts don't move to another vendor |
| [Secrets delivery](docs/architecture-decisions.md#secrets-delivery) | External Secrets Operator copies Key Vault into Kubernetes Secrets, Reloader restarts the pods | Secrets sit in etcd. Rotating the database password restarts seven services |
| [Infrastructure as code](docs/architecture-decisions.md#infrastructure-as-code) | OpenTofu, not Terraform | Departs from the brief, which names Terraform. Where the two tools' docs disagree, OpenTofu's win |
| [Egress](docs/architecture-decisions.md#egress) | Load balancer outbound rules, no NAT Gateway | No FQDN filtering. SNAT ports are split per node up front, so a busy node can run out |
| [Container registry](docs/architecture-decisions.md#container-registry) | ACR Basic, Entra ID access only | No private endpoint and no IP firewall. Premium has both, at about $51 a month against $5 |
| [Disk encryption](docs/architecture-decisions.md#disk-encryption) | Platform-managed keys | We can't revoke the key, and the disk cache on the VM host isn't covered |
| [Private endpoints](docs/architecture-decisions.md#private-endpoints) | Key Vault and state storage, created with the platform root | State stays reachable from any address with an Entra ID token and a role. CI's persistent apply has to open the vault firewall to its own runner |
| [TLS certificates](docs/architecture-decisions.md#tls-certificates) | cert-manager, Let's Encrypt HTTP-01 through Traefik | No wildcards. Production allows five certificates a week for the same names, so day to day uses staging |
| [Volume snapshots](docs/architecture-decisions.md#volume-snapshots) | Hourly CronJob, newest six kept | Nothing survives the evening destroy. A restore goes back at most to that morning |
| [Database migrations](docs/architecture-decisions.md#database-migrations) | golang-migrate Job as an Argo CD hook, expand/contract, forward only | After bootstrap, merging a migration before the release that needs it is a rule, not a gate |

**Postgres: a StatefulSet, not Flexible Server.** The brief asks for Postgres on a StatefulSet, and running stateful workloads on Kubernetes is the point of the build. The data is disposable, since Postgres starts empty every morning, and the disk costs about $9.58 a month. Flexible Server's Burstable B1ms tier, about $18 a month, doesn't fit: it allows 35 connections, and the services' pools can open 115 at one replica each. The tier a production team should use, General Purpose D2ds_v5 with zone-redundant HA, costs about $309 a month. We give up its failover, point-in-time restore and managed backups. One pod means a reschedule is downtime: new orders failed for about 26 s in [P9-03](docs/drills.md#p9-03-prove-persistence-across-pod-restarts). The restore is ours, and `make restore-drill` tests it ([Restore drill](k8s/backup/README.md#restore-drill-p5-06)).

**Kustomize for our manifests, Helm for other people's.** Each of the nine services is plain YAML, a Kustomize base and a dev overlay with no template logic, so what is in Git is what runs. Third-party software comes from its vendor's Helm chart, pinned by version in [`argocd/apps`](argocd/apps): Traefik, cert-manager, External Secrets Operator, ExternalDNS, Reloader, KEDA and the OpenTelemetry Collector. Helm suits software you install. Kustomize suits manifests you own and vary per environment. To avoid nine near-identical bases, the shared pod shape lives in Kustomize components under [`k8s/apps/components`](k8s/apps/components): `service` for every workload, and `host-spread` for the five multi-replica services. Each base keeps what differs: its port, config, Secret, identity, NetworkPolicy, disruption budget and HPA range. One Helm chart for all nine was the alternative. It means less duplication, but template logic in our manifests and every service change going through the shared chart.

## Deployment pipeline

_Written under P10-02 (#98)._

## Secrets

_Written under P10-03 (#99)._

## Storage and restore

_Written under P10-04 (#100)._

## Scaling

_Written under P10-05 (#101)._

## Database migrations

_Written under P10-06 (#102)._

## Observability

_Written under P10-07 (#103)._

## Things to consider

The brief's production scenarios, each answered at more length in [docs/things-to-consider.md](docs/things-to-consider.md):

| Scenario | Short answer | Evidence |
| --- | --- | --- |
| [Postgres moves zone](docs/things-to-consider.md#a-postgres-pod-moves-to-another-zone) | An LRS disk would pin the pod to its zone. Our ZRS disk follows it | P9-09: back in another zone with its data in 43 s |
| [Messages fail three times](docs/things-to-consider.md#messages-that-fail-three-times) | `max_delivery_count` is 3, so the third failure dead-letters the message for inspection or replay | P9-06: three deliveries in 0.2 s, then dead-lettered |
| [payment-service down for two minutes](docs/things-to-consider.md#payment-service-goes-down-for-two-minutes) | No order lost today, since nothing on the order path calls it yet. Once the worker does, it must back off, or every event dead-letters | P9-07: orders returned 201 throughout and order 748 reached delivered |
| [Add a column dashboard-api reads](docs/things-to-consider.md#adding-a-column-that-dashboard-api-reads) | Expand and contract over three releases, migration first | Designed. Only the baseline migration exists so far |
| [Bad notification-service image](docs/things-to-consider.md#a-bad-notification-service-image) | Revert the bump in Git. The other eight are separate Applications. Argo CD's selfHeal undoes a `kubectl` rollback, and its poll adds about three minutes | P9-05: rolled back 580 s after the rollout failed, with no failed health check |
| [Spot node pools](docs/things-to-consider.md#spot-node-pools) | Only the worker tolerates eviction. Postgres, Redis, the scheduler and the order path can't | P6: an eviction gave the worker about 1 s of grace |
| [Logging cost](docs/things-to-consider.md#the-cost-of-logging) | Two control plane categories in Log Analytics, £0 to £4 a month, capped. Service logs would fit New Relic's free tier | Estimate, with prices checked on 6 December 2026 |
| [Database password rotation](docs/things-to-consider.md#rotating-the-database-password) | Seven restart, not nine. A second role would avoid the failed connections | P9-08: exactly seven restarted, 22 s of failed connections |
| [Single-zone disk, zone down](docs/things-to-consider.md#a-single-zone-disk-when-its-zone-goes-down) | We don't use one. ZRS by default, nodes in three zones | P9-09 |

---

## Layout

Keep work in the folder it belongs to, since pipelines trigger on these paths.

| Folder | Holds |
|---|---|
| [`app/`](app/) | The nine Go services under `app/services/`, plus the local docker-compose setup |
| [`infra/`](infra/) | OpenTofu for Azure: network, AKS, container registry (ACR), Key Vault, Service Bus, state |
| [`k8s/`](k8s/) | Kubernetes manifests, one folder per service plus shared platform pieces |
| [`argocd/`](argocd/) | Argo CD Applications that sync `k8s/` into the cluster |
| [`.github/workflows/`](.github/workflows/) | GitHub Actions: image builds, OpenTofu, manifest checks |
| [`docs/`](docs/) | Brief, service catalogue, diagrams, [drill evidence](docs/drills.md) |

## Naming

The folder names under `app/services/` are the service names everywhere else. The folder in `k8s/`, the ACR repository and the Argo CD Application use the same name, so workflows can filter on paths:

- `app/services/<service>/**` builds and pushes that service's image only.
- `infra/**` runs `tofu plan`, and `tofu apply` after merge.
- `k8s/**` and `argocd/**` need no deploy pipeline. Argo CD syncs them.
