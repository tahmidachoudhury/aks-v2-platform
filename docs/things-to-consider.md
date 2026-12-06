# Things to consider

**TL;DR:** Short answers to each scenario under [Things to Consider](README.md#things-to-consider) in the brief. ZRS answers zone moves and single-zone disks (P9-09). Dead-lettering after three deliveries is proven (P9-06). A two-minute payment outage loses no orders today, but would dead-letter every event once the worker calls payment-service. A bad notification-service image rolled back by Git revert without touching the other eight (P9-05). Only the worker runs on spot. A database password rotation restarts seven services, not nine. Logging costs little because only two control plane log categories are collected.

## A Postgres pod moves to another zone

An LRS disk lives in one zone, so its PV pins the pod to a node there. If that zone is down, the pod stays `Pending`. A ZRS disk is copied across three zones and attaches to a node in any of them, so the pod moves and the disk follows. Postgres and Redis use the `premium-zrs` class for that reason ([Zones: ZRS against LRS](../k8s/data/README.md#zones-zrs-against-lrs)).

Evidence: in [P9-09](drills.md#p9-09-test-zone-failure-and-pod-rescheduling) the only user node in uksouth-2 was cordoned and both data pods deleted. They came back on a uksouth-1 node with their data: the order checksum and a Redis sentinel key matched. Postgres took 43 s from delete to Ready. ZRS protects the disk, not the service: one replica still means downtime while it moves.

## Messages that fail three times

The queue sets `max_delivery_count` to 3. The worker receives in PeekLock mode and abandons a message it can't handle, so Service Bus redelivers it at once. After the third delivery the message goes to the dead-letter queue with `MaxDeliveryCountExceeded`. It stays there until someone inspects, replays or discards it ([Dead-letter runbook](../infra/modules/servicebus/README.md#dead-letter-runbook)).

Evidence: in [P9-06](drills.md#p9-06-test-dead-lettering-after-repeated-failures) a message that isn't JSON was delivered three times in 0.2 s, then dead-lettered. A replay dead-lettered again after three more deliveries, as expected for a message that can never parse. A replay that succeeds is still untested.

## payment-service goes down for two minutes

Today, no order is lost. Nothing on the order path calls payment-service yet, since the worker's handlers only log. Orders are created, and the worker takes their events from the queue and logs them. Callers of payment-service itself fail. In P9-07 they hung: the gateway's proxy had no dial timeout of its own, so it waited out Go's default 30 s, and Traefik answered 502 after 31 s. [#254](https://github.com/tahmidachoudhury/aks-v2-platform/issues/254) gives the proxy a 3 s dial timeout, so once it merges the gateway answers its own 502 within about 3 s.

Evidence: in [P9-07](drills.md#p9-07-test-payment-service-outage-behaviour), with payment-service at zero for 138 s, `POST /api/orders/` returned 201 in every round and order 748 reached `delivered`. Ledger and charge calls timed out at the client's 5 s limit. They worked again 8 s after the scale-up, and every completed payment had its two ledger rows.

Once the worker calls `/charge`, this changes. A failed call abandons the message and Service Bus redelivers it at once. Three deliveries take well under a second, so a two-minute outage would dead-letter every event that arrived in it. The events could be replayed from the dead-letter queue afterwards, but the worker should back off before abandoning. That belongs to the worker orchestration card. Run P9-07 again when it lands.

## Adding a column that dashboard-api reads

Use expand and contract, over three releases:

1. **Expand.** Add the column nullable in a migration that merges and syncs first. Then release order-service writing it and dashboard-api reading it with `COALESCE`.
2. **Backfill**, if old rows need a value.
3. **Contract.** Tighten the column only once no running release, and no release you might roll back to, writes `NULL`.

The services name their columns in every query, so a new column breaks no running code. The migrations Job runs in the wave before the services ([Database migrations](architecture-decisions.md#database-migrations)). Only the baseline migration exists so far, so this flow is designed but not yet shipped.

## A bad notification-service image

Each service is its own Argo CD Application, so a rollback touches none of the other eight. The rollout keeps the old pod until a new one is Ready, so a crashing image never takes traffic. Revert the tag bump in Git. Then revert or fix the source change so the next build doesn't ship it again ([Rollback](../argocd/README.md#rollback)).

Evidence: in [P9-05](drills.md#p9-05-drill-roll-back-a-bad-image) a crashing notification-service shipped through the normal pipeline. Its rollback by Git revert finished 580 s after the rollout was marked failed. The old pod served throughout: 535 health checks every 2 s all returned 200. The other seven kept the same image, generation, ReplicaSet and pods. The worker changed only through KEDA scaling.

Argo CD helps because the rollback is a reviewed commit, each service is isolated, and the old version returns with no `kubectl`. It hurts in two ways. selfHeal puts Git's tag straight back after a `kubectl rollout undo`. Polling adds about three minutes: 203 s of P9-05's 580 s was the wait for Argo CD's poll and the rollout. `argocd app rollback` is faster, but needs auto-sync off at the root first.

## Spot node pools

Only the worker runs on spot. It holds no state and receives in PeekLock mode, so a message it hadn't completed returns when its lock expires. Orders never wait on it. It prefers spot but doesn't require it, so it still runs when the subscription's 3 spot vCPUs are used ([Spot](../k8s/apps/README.md#spot)).

Nothing else may run there. Postgres and Redis are single replicas tied to their disks, and their affinity requires on-demand nodes. The scheduler runs as exactly one copy, so an eviction stops its jobs until the pod is recreated. api-gateway and the order, payment and shipping services sit on the path a customer waits on. A spot eviction gives almost no warning: in the P6 live run the worker got about 1 second of its 45-second grace period. Only a workload that can lose its pod at any moment can take that.

## The cost of logging

We collect only two AKS control plane categories, `kube-audit-admin` and `guard`, into Log Analytics with 30-day retention and a 0.5 GB daily cap. Container Insights is off, and the OpenTelemetry Collector sends no container logs. The estimate is 4 to 9 GB a month, £0 to £4, and at most about £13 if the cap is hit every day ([loganalytics](../infra/modules/loganalytics/README.md#cost)).

Logs from the nine services would cost, per GB, as of 6 December 2026:

| Where | Price | Source |
| --- | --- | --- |
| Log Analytics, Analytics logs | First 5 GB a month free, then $2.88 a GB | [Retail Prices API: Log Analytics](https://prices.azure.com/api/retail/prices?$filter=serviceName%20eq%20%27Log%20Analytics%27%20and%20armRegionName%20eq%20%27uksouth%27) |
| Log Analytics, Basic logs | $0.625 a GB, with limited queries | [Retail Prices API: Basic Logs](https://prices.azure.com/api/retail/prices?$filter=serviceName%20eq%20%27Azure%20Monitor%27%20and%20armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27Basic%20Logs%27) |
| New Relic | Free inside the 100 GB a month we already use 21 GB of, then $0.40 a GB | [New Relic pricing](https://newrelic.com/pricing) |
| Loki, self-hosted | Blob storage at $0.0192 a GB a month, plus the compute to run it | [Retail Prices API: blob storage](https://prices.azure.com/api/retail/prices?$filter=armRegionName%20eq%20%27uksouth%27%20and%20skuName%20eq%20%27Hot%20LRS%27%20and%20productName%20eq%20%27Blob%20Storage%27) |

Ways to keep it cheap:

1. Send service logs to New Relic, which has about 79 GB of free headroom.
2. Drop health-check and debug lines in the collector before they leave the cluster.
3. Keep the control plane on the two categories we need, with the daily cap.

Basic logs saves at most a few pounds a month at our control plane volume, and limits queries.

## Rotating the database password

Not all nine services restart. Reloader restarts only the workloads whose Secret changed, so a Postgres rotation restarts the seven services that use the database. api-gateway and the worker keep running. The services read `PGPASSWORD` once at startup, so those seven must restart. New connections fail between the server taking the new password and the last restart.

Evidence: in [P9-08](drills.md#p9-08-test-secret-rotation) exactly seven workloads rolled, and new connections failed for 22 s.

To avoid failed connections, use two passwords at once:

1. Create a second Postgres role.
2. Point the Secret at it.
3. Let Reloader roll the pods.
4. Drop the old role.

The pods still restart, but no connection fails. This rotation is untested and tracked in [#219](https://github.com/tahmidachoudhury/aks-v2-platform/issues/219). Avoiding the restarts too needs the services to re-read a mounted password file, which is a code change ([Secrets delivery](architecture-decisions.md#secrets-delivery)).

## A single-zone disk when its zone goes down

Its data is out of reach until the zone returns, and a pod tied to it stays `Pending`. We avoid single-zone disks: `premium-zrs` is the default StorageClass, the system pool spans zones 1 to 3, and the NAP pools may use all three ([Zones](../k8s/node-pools/README.md#zones)). P9-09 above is the evidence.

The remaining limit is capacity. The `general` pool's vCPU cap and the subscription's quota allow two on-demand nodes, so the surviving zone's node must have room for Postgres and Redis. In P9-09 it did, and nothing was preempted.
