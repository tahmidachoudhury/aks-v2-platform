# Scaling strategy

**TL;DR:** The seven HTTP services scale with an HPA on CPU, at 70% of their 40m request. The worker scales with KEDA on the Service Bus queue, 5 messages per replica, from 1 to 5. The scheduler, Postgres and Redis stay at one replica. The scheduler's jobs run in-process with no lock, so a second copy would run every job twice, and a second Postgres or Redis would be a separate, empty store. Postgres connections break first, not CPU: at their HPA maximums the services' pools can open 315 of the 347 connections `app` may use, and several rollouts at once would pass that. Under load in P6-09, api-gateway's HPA went from 2 to 3 and KEDA took the worker from 1 to 5. At the steady load of the P9-04 test, 0 of 113,410 requests failed.

## What scales, and on what

| Service | Scaler | Metric | Replicas | Why |
| --- | --- | --- | --- | --- |
| api-gateway | HPA | CPU, 70% of request | 2 to 4 | Stateless. Rate-limit counters live in Redis, so replicas share them. The public entry point |
| order-service, inventory-service, payment-service | HPA | CPU, 70% of request | 2 to 3 | On the order path. Each pod opens up to 25 Postgres connections |
| shipping-service | HPA | CPU, 70% of request | 2 to 3 | Takes carrier webhooks. 15 connections a pod |
| notification-service, dashboard-api | HPA | CPU, 70% of request | 1 to 2 | Off the path a customer waits on. 10 connections a pod |
| worker | KEDA | Active messages on the queue, 5 per replica | 1 to 5 | No database. It handles one message at a time, so replicas add throughput. Queue depth shows a backlog, CPU doesn't |

Every service pod requests 40m CPU, so an HPA scales out at about 28m. KEDA creates and owns the worker's HPA, `keda-hpa-worker`, and reads the queue as its own workload identity, `id-keda` ([keda](../k8s/keda/README.md)). The eight Deployments leave `replicas` out of Git, so the autoscaler owns the count ([Autoscaling](../k8s/apps/README.md#autoscaling)). Nodes scale with Node Auto Provisioning: the `general` pool for on-demand nodes, capped at 4 vCPUs, and `spot`, which only the worker tolerates ([node-pools](../k8s/node-pools/README.md)).

## What stays fixed

| Workload | Replicas | Why |
| --- | --- | --- |
| scheduler | 1, a StatefulSet | Its jobs run in-process with no lock, so a second copy would run every job twice. A StatefulSet starts the new pod only once the old one has gone ([Scheduler](../k8s/apps/README.md#scheduler-one-statefulset-not-cronjobs)) |
| Postgres | 1 | One primary, no replication. A second replica would be a second, empty database |
| Redis | 1 | Rate-limit counters must live in one place |

## What the load tests showed

`make loadtest` runs three k6 pods that send page loads, logins and an order through the public host ([loadtest](../k8s/loadtest/README.md)).

| Test | Load | Result |
| --- | --- | --- |
| P6-09, 24 November ([#70](https://github.com/tahmidachoudhury/aks-v2-platform/issues/70)) | Load test, then a queue backlog | api-gateway's HPA scaled from 2 to 3 at 80% CPU. KEDA scaled the worker from 1 to 5 on a backlog of 390 messages |
| P6 rollout drill, 25 November ([Proving it](../k8s/apps/README.md#proving-it)) | `RATE=10` for 15 minutes, with rollouts | 0 of 56,709 requests failed. No HPA scaled out: every service stayed at its minimum |
| [P9-04](drills.md#p9-04-test-a-zero-downtime-rollout-under-load), 2 December | `RATE=10` for 30 minutes, with an api-gateway rollout | 0 of 113,410 requests failed, and every check passed, so no 429s. p95 latency 4.35 to 4.88 ms per pod, slowest request 442 ms |
| [P9-03](drills.md#p9-03-prove-persistence-across-pod-restarts), 3 December | `RATE=10`, with Postgres and Redis deleted | 30 of 18,755 requests failed, all order creates, the only step that needs Postgres. New orders failed for about 26 s |

At `RATE=10` the minimums carry the load. The CPU scale-out needed the heavier P6-09 run. P9-04's optional `RATE=40` run wasn't done, so no test has pushed the services to their maximums.

## What breaks first

1. **Postgres connections.** Each service caps its pool in code with `SetMaxOpenConns`: 25 for order, inventory and payment, 15 for shipping, 10 for notification and dashboard-api, 5 for the scheduler. At the HPA maximums that is 315 connections. Postgres runs with `max_connections=350`, which leaves 347 for `app`. One rollout's surge pod and the migration Job bring the worst case to 342. Several rollouts at once, which Argo CD does when several services change together, can reach 407. Past the limit, new connections get `too many clients` and those pods turn unready until connections free up ([Postgres connections](../k8s/data/README.md#postgres-connections)). This is an accepted limit, so roll one service at a time when replicas are high.
2. **The `apps` quota.** At the maximums, with one surge pod, the migration Job and a certificate solver, `apps` requests 1,100m of its 1,250m CPU quota. That leaves room for at most four surge pods, so at most four services can roll at once ([Quotas](../k8s/apps/README.md#quotas)).
3. **Node capacity.** The `general` pool's 4 vCPU cap and the subscription's vCPU quota leave no room for a third on-demand node. In the P6 drain drill, one pod of each hard-spread service sat `Pending` for about 3.5 minutes while NAP replaced the drained node ([#179](https://github.com/tahmidachoudhury/aks-v2-platform/issues/179)).
4. **Postgres itself.** One replica means any restart is an outage for writes, as P9-03 measured. Adding replicas needs replication, which the StatefulSet doesn't have.

The options, from the ADR: raise `max_connections` and size Postgres's memory to match, add PgBouncer in front of Postgres, or make the pool sizes configurable in code ([Autoscaling](architecture-decisions.md#autoscaling)).
