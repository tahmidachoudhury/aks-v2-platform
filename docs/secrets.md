# Secrets management

**TL;DR:** Every secret lives in Azure Key Vault and none is in Git. OpenTofu generates all of them but the New Relic licence key, which is set by hand, and never writes a value to state. External Secrets Operator (ESO) copies each one into a Kubernetes Secret, and pods read it as environment variables at start-up. Reloader restarts only the workloads that read a rotated secret. The JWT key, admin password and webhook secret refresh within the hour. The copies of the Postgres and Redis passwords in `apps` and `data` move only when an operator force-syncs them, server first. In P9-08 a Postgres rotation restarted exactly the seven services that use the database, and new connections failed for 22 s.

## From Key Vault to a pod

1. **Key Vault.** The `persistent` root generates every secret except the New Relic licence key, which is set by hand. Each is 48 random letters and digits from an ephemeral `random_password`, written with the write-only `value_wo`, so no value reaches state or a plan file ([keyvault](../infra/modules/keyvault/README.md#secrets)). The vault survives the evening destroy. Its firewall admits only the operators' IPs, and the cluster reaches it through a private endpoint ([Private endpoints](architecture-decisions.md#private-endpoints)).
2. **ESO signs in.** The ESO controller in `platform` signs in as `id-external-secrets` through workload identity, with no client secret. That identity holds Key Vault Secrets User only, so it can read values but not change them ([external-secrets](../k8s/external-secrets/README.md#how-it-signs-in)).
3. **One ClusterSecretStore.** `azure-key-vault` serves ExternalSecrets in `apps`, `data` and `platform` only, and refuses any other namespace.
4. **ExternalSecrets.** Each service has an ExternalSecret per rotation class. It reads only the Key Vault secrets that service uses and writes a Kubernetes Secret in `apps`. No Secret manifest is in Git ([Secrets](../k8s/apps/README.md#secrets)).
5. **The pod.** Each container reads its Secrets with `envFrom` at start-up. `DATABASE_URL` holds no password, since `lib/pq` takes `PGPASSWORD` from the environment. api-gateway's `REDIS_URL` is built by an ExternalSecret template, with the password escaped.
6. **Reloader.** Each workload lists the Secrets it reads in `secret.reloader.stakater.com/reload`, so a changed Secret restarts only its readers ([reloader](../k8s/reloader/README.md)).

| Key Vault secret | Kubernetes Secret, in `apps` | Refresh | Restarts |
| --- | --- | --- | --- |
| `postgres-password` | `<service>-postgres`, one for each of the seven Postgres users, plus `db-migrate` for the migration Job | On `force-sync` only | order, inventory, payment, notification, shipping, dashboard-api and the scheduler |
| `redis-password` | `api-gateway-redis`, inside `REDIS_URL` | On `force-sync` only | api-gateway |
| `jwt-secret`, `admin-password` | `api-gateway` | Hourly | api-gateway |
| `shipping-webhook-secret` | `shipping-service` | Hourly | shipping-service |

The worker has no Secret, so no rotation restarts it. Postgres and Redis read their own copies in `data`, and the OpenTelemetry Collector reads its copies in `platform`.

## What happens on rotation

Every rotation starts the same way: bump the secret's number in `generated_secrets` in `infra/persistent/main.tf` and merge. `infra.yml` applies `persistent` after two approvals, and Key Vault gets a new version with a fresh value ([Rotate a secret](../infra/modules/keyvault/README.md#rotate-a-secret)).

**The JWT key, admin password and webhook secret.** ESO copies the new value within the hour, or at once on a `force-sync`. Reloader then rolls the one service that reads it. In [P9-12](drills.md#p9-12-admin-login-checks-a-password) a `force-sync` of api-gateway's ExternalSecret at 14:44:18 rolled the gateway in 13 s. A token signed with the old JWT key then got 401, so a JWT rotation signs every user out.

**The Postgres and Redis passwords.** Their copies in `apps` and `data` sync only on `force-sync`, because the server must take the new password before the services do. The OpenTelemetry Collector's copy of `redis-password`, in `platform`, refreshes hourly like the others. The runbook is [Rotating a password](../k8s/data/README.md#rotating-a-password):

1. Apply the new value to Key Vault. Nothing in the cluster moves yet.
2. Postgres: force-sync `postgres-credentials` in `data`, wait for the kubelet to refresh the mounted file, then run `app-role.sql`, which sets the new password with no restart. From here, new connections from the services fail. Open pooled connections carry on.
3. Redis: force-sync `redis-credentials` and delete `redis-0`, since `requirepass` is read only at startup.
4. Force-sync the copies in `apps`. Reloader rolls the seven Postgres users after a Postgres rotation, or api-gateway after a Redis one.

[P9-08](drills.md#p9-08-test-secret-rotation) ran steps 1, 2 and 4 for Postgres on 2 December 2026:

| Measure | Result |
| --- | --- |
| Persistent apply | 14:14:30. Nothing in the cluster moved before step 2 |
| Step 2 | 52 s. The ExternalSecret was Ready in 1 s, and the kubelet refreshed the mounted file in 51 s |
| Step 4 | 17 s, from the force-sync to the last rollout |
| Failed new connections | 22 s, from 14:17:02 to 14:17:24. The old pods' readiness returned 503 in that window |
| Workloads restarted | Exactly seven: dashboard-api, inventory-service, notification-service, order-service, payment-service, shipping-service and the scheduler. api-gateway, the worker, `postgres-0` and `redis-0` kept their pods |
| Afterwards | A register, login and order returned 201, the worker processed the order event, and Postgres logged no failed login over 5 minutes |

The next morning needs nothing. The new cluster starts from empty disks and reads the current values.

## Trade-offs

- The Secrets sit in etcd. The CSI driver without sync would keep them out, but the services read environment variables, which needs a Kubernetes Secret either way ([Secrets delivery](architecture-decisions.md#secrets-delivery)).
- Pods don't depend on Key Vault at start-up, only ESO does at sync time. A Key Vault outage leaves the existing Secrets in place.
- A database rotation is a hard cut. The services read `PGPASSWORD` once, so all seven restart, and new connections fail until they have. Avoiding the window needs a second Postgres role to switch to, which is untested and tracked in [#219](https://github.com/tahmidachoudhury/aks-v2-platform/issues/219).
- An admin token issued before an `admin-password` rotation keeps working for up to 24 hours. After a leak, rotate `jwt-secret` as well.
