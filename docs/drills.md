# Drills

**TL;DR:** This page holds the evidence for the P9 drills, one section per card. All twelve
have passed, on 2 and 3 December 2026. P9-10, the secrets
audit, found no leaked secret in any public ref and no long-lived credential beyond the accepted
GitHub App key. Six live drills passed on the cluster in session A, on 2 December:

- P9-01: all nine services Ready and all 23 Applications Synced and Healthy on the Go 1.27 images.
- P9-11: a payment-service change built, pushed and redeployed payment-service and nothing else.
- P9-04: a new api-gateway rolled out under k6 with 0 failed requests out of 113,410.
- P9-05: a crashing notification-service image was rolled back by a git revert, 580 s after the
  rollout was marked failed, with no failed health check.
- P9-08: the Postgres password rotated, and exactly the seven expected workloads restarted.
- P9-12: admin login checks a password from Key Vault, and the JWT key rotated.

Four more passed in session B, on 3 December:

- P9-02: an order went from pending to delivered through the dashboard on the public host, under a
  production certificate.
- P9-03: Postgres and Redis kept their data through a pod delete under k6. New orders failed for
  about 26 s.
- P9-07: with payment-service at zero for two minutes, orders were still created and the order
  reached delivered. Payment calls hung instead of failing fast.
- P9-06: a message that isn't JSON dead-lettered after three deliveries. The
  [dead-letter runbook](../infra/modules/servicebus/README.md#dead-letter-runbook) now covers
  inspecting, replaying and discarding.

The last one passed in session C, also on 3 December:

- P9-09: with the uksouth-2 user node cordoned, Postgres and Redis came back in uksouth-1 with their
  data, 43 s from delete to Ready.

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

Status: Passed on 3 December 2026. Card
[#87](https://github.com/tahmidachoudhury/aks-v2-platform/issues/87).

The first drill of session B. One order went from pending to delivered in the dashboard on the
public host. Between the steps, admin API calls through the gateway reserved the stock, charged the
order and created the shipment (D5). For this session only, PR
[#239](https://github.com/tahmidachoudhury/aks-v2-platform/pull/239) moved the Ingress to the
`letsencrypt-production` issuer before `make up`, and
[#252](https://github.com/tahmidachoudhury/aks-v2-platform/pull/252) moved it back afterwards (D6).

### What was run

`make up` ([Daily routine](../infra/README.md#daily-routine)) applied platform, 40 to add, from
09:05:16 to 09:14:11. It then applied argocd, 3 to add, from 09:14:37 to 09:15:48. All 23
Applications read Synced and Healthy at 09:30:57, 15 min 9 s after the argocd apply, on `41cfdff`.
The 14 app pods ran with 0 restarts.

The admin logged in to the dashboard with the password from Key Vault
([Admin login](../k8s/apps/README.md#admin-login)). At 09:38 it added product `p902-mug`, stock 20
at £12.50, and then placed order 1 for two of them, £25.00. Each status step was a click on the
Orders tab. The reserve, charge and shipment calls went to `/api/inventory/reserve`,
`/api/payments/charge` and `/api/shipping/shipments` on the public host with the admin token.

| Time | Event |
| --- | --- |
| 09:39:33 | Order 1 created, `pending` |
| 09:39:42 | `confirmed` |
| 09:41:00 | Reserve, 201. The reservation expires at 09:56:00 |
| 09:41:14 | `processing` |
| 09:41:21 | Charge, 201, `completed`, GBP 25 by card |
| 09:41:26 | `shipped` |
| 09:41:33 | Shipment, 201: shipment 1, `royal-mail`, due 8 December |
| 09:42:21 | `delivered` |

The status times come from the order's `order_events` rows. From order to delivered took 2 min 48 s.

### Screenshots

| Step | Screenshot |
| --- | --- |
| Product added | [p9-02-1-product-added.jpg](screenshots/drills/p9-02-1-product-added.jpg) |
| Order 1 placed, `pending` | [p9-02-2-order-pending.jpg](screenshots/drills/p9-02-2-order-pending.jpg) |
| `confirmed` | [p9-02-3-order-confirmed.jpg](screenshots/drills/p9-02-3-order-confirmed.jpg) |
| `processing` | [p9-02-4-order-processing.png](screenshots/drills/p9-02-4-order-processing.png) |
| `shipped` | [p9-02-5-order-shipped.jpg](screenshots/drills/p9-02-5-order-shipped.jpg) |
| `delivered` | [p9-02-6-order-delivered.jpg](screenshots/drills/p9-02-6-order-delivered.jpg) |
| Inventory tab: 2 reserved, 18 available | [p9-02-7-inventory.jpg](screenshots/drills/p9-02-7-inventory.jpg) |
| Payments tab: the charge and revenue rows | [p9-02-8-payments.jpg](screenshots/drills/p9-02-8-payments.jpg) |
| Shipping tab: shipment 1 | [p9-02-9-shipping.jpg](screenshots/drills/p9-02-9-shipping.jpg) |

### Result

- `curl` to the public host with no `-k` returned 200, with `ssl_verify_result` 0. The issuer read
  `C=US, O=Let's Encrypt, CN=YR1`, with no `(STAGING)`. The certificate is valid to 3 March 2027.
  The Ingress named `letsencrypt-production`, and its Certificate `api-gateway-tls` was Ready.
- The order's `order_events` rows read `pending`, `confirmed`, `processing`, `shipped` and
  `delivered`, in that order. The worker processed all 7 of the order's events: `order.created`,
  four `order.status_changed`, `payment.completed` and `shipment.created`. It logged no abandon or
  error line.
- The database held one reservation (active, quantity 2), one completed payment with two ledger rows
  (a charge debit of 25 and a revenue credit of 25) and one shipment.

### Deviations

- The gateway's rate limit got in the way. It allows 100 requests a minute per client IP
  ([api-gateway](service-catalogue.md#api-gateway)). One logged-in dashboard tab sends 12 requests
  every 10 s, 6 data loads and 6 health probes, so about 72 a minute. With two tabs open, the
  counter rose by 26 in 12 s. Several clicks and page loads got 429 `rate limit exceeded`. The
  dashboard draws a 429 as empty data, such as 0 orders, "No orders yet" or "No shipments", not as
  an error. The first Place Order click and the first `delivered` click got 429 and were retried.
- The browser was driven by Claude in Chrome. Tahmid typed the admin password himself.
- The shipment stays `label_created` after the order is delivered. Nothing links the order's status
  to the shipment's.
- As the card expected,
  [#134](https://github.com/tahmidachoudhury/aks-v2-platform/issues/134) showed. The reservation
  expired at 09:56:00, after the order was delivered at 09:42:21. The scheduler's
  `expire_reservations` job marked it expired, and `p902-mug` went from 2 reserved to 0 with stock
  still 20. So the delivered mugs count as available again. Noted, not fixed.

## P9-03: Prove persistence across pod restarts

Status: Passed on 3 December 2026. Card
[#88](https://github.com/tahmidachoudhury/aks-v2-platform/issues/88).

Postgres and Redis were deleted together under k6 load, with order 1 from P9-02 in the database (D7,
D8). The checks follow P5-01 and P5-02 in the data README's
[Acceptance test](../k8s/data/README.md#acceptance-test). The same evidence covers
[#115](https://github.com/tahmidachoudhury/aks-v2-platform/issues/115) (P11-09, kill Postgres
live), as D8 ruled.

### What was run

At 09:43:50 the orders table read count 1 and max id 1, and an md5 over each `id:status` was
recorded. At 09:43:52 a sentinel key, `p9-03-sentinel`, was set in Redis to `set-094352`, and
`appendonly` read `yes`. The 15 app pods had 0 restarts.

`make loadtest DURATION=5m RATE=10` ([Run it](../k8s/loadtest/README.md#run-it)) started at
09:44:27. Alongside it, a probe loop sent a customer `POST /api/orders/` every 5 s with a 5 s
timeout.

| After the delete | Time | Event |
| --- | --- | --- |
| 0 s | 09:45:42 | `kubectl -n data delete pod postgres-0 redis-0` |
| +1 s | | Probe timed out at 5 s with no response |
| +13 s | 09:45:56 | `postgres-0` Ready |
| +13 s | | Probe timed out at 5 s with no response |
| +26 s | 09:46:11 | First 201 on `POST /api/orders/` |
| +30 s | 09:46:12 | `redis-0` Ready |

New orders failed for about 26 s, from the delete to the first 201.

### Result

- Over the rows with id up to 1, the checksum matched: count 1, max id 1 and the same md5. The rows
  after them are k6's.
- The sentinel key returned `set-094352`, and `appendonly` read `yes`. Redis's `/data` held only
  `appendonlydir` (`base.rdb`, `incr.aof` and the manifest) and `lost+found`.
- Order 1 still read `delivered`, checked through the gateway (see Deviations).
- `postgres-0` and `redis-0` came back as new pods. All 15 app pods kept their names and UIDs, had
  0 restarts and turned Ready on their own.
- The k6 Job failed (`BackoffLimitExceeded`) and all three pods exited 99, as expected.
  `http_req_failed` was 10 of 6,252, 10 of 6,252 and 10 of 6,251, so 30 of 18,755. All 30 were on
  the "order created" check, the only k6 step that needs Postgres. Page loads and logins all passed.

### Deviations

- The dashboard lists only the newest 100 orders, since order-service's list query has `LIMIT 100`.
  After k6's 722 orders, order 1 couldn't show there. So at 09:54:39 an admin `GET /api/orders/1`
  through the gateway on the public host checked it instead: 200, status `delivered`.
- The outage was shorter than the card expected, and looked different. The card planned for about
  a minute of 502s. New orders failed for about 26 s, and the probes hung until their timeout
  instead of getting a 502.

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

Status: Passed on 3 December 2026. Card
[#91](https://github.com/tahmidachoudhury/aks-v2-platform/issues/91).

A message whose body isn't JSON was sent to `order-events` from the portal's Service Bus Explorer.
The worker abandons a message it can't parse, and `max_delivery_count` is 3
([Queue](../infra/modules/servicebus/README.md#queue)), so the third delivery dead-letters it.
Access was temporary, as D15 ruled. The steps are now written up as the
[Dead-letter runbook](../infra/modules/servicebus/README.md#dead-letter-runbook).

### What was run

Before the drill, the queue's roles were five service principals: three Data Senders, one Data
Receiver and `id-keda` as Data Owner. The firewall was Deny with one IP rule. The queue read 0
dead-lettered after P9-07.

| Time | Event |
| --- | --- |
| 10:04:49 | Temporary access: Azure Service Bus Data Owner on the queue for Tahmid's account, and his IP as a second namespace IP rule |
| about 10:19:18 | Tahmid sent `p9-06 poison: not json` as `text/plain` |
| 10:19:18.997 to 10:19:19.213 | Three worker pods in turn logged `Failed to parse event: invalid character 'p' looking for beginning of value`, then `Abandoned message`, for deliveries 1, 2 and 3 |
| 10:19:32 | Queue: 0 active, 1 dead-lettered |
| about 10:32 | "Re-send selected messages" from the dead-letter queue |
| 10:32:13.890 to 10:32:13.952 | One worker pod logged the same parse error and `Abandoned message` for deliveries 1, 2 and 3 |
| 10:32:38 | Queue: 0 active, 2 dead-lettered |
| about 10:35 | Tahmid ran "Purge messages" on the dead-letter queue |
| 10:36 | Tahmid's role assignment and IP rule removed |
| 10:36:08 | Queue: 0 active, 0 dead-lettered |

The Explorer needed "Switch to Microsoft Entra authentication", since local auth is off. In the
default access-key mode, Send was greyed out.

### Result

- The dead-letter count went from 0 to 1 after exactly three logged deliveries of the same message
  ID, 0.2 s apart.
- A peek of the dead-letter queue in the Explorer showed the message with `deadLetterReason`
  `MaxDeliveryCountExceeded`, description "Message could not be consumed after 3 delivery
  attempts.", `deliveryCount` 3, body `p9-06 poison: not json` (`text/plain`, 22 B), enqueued at
  10:19:15.797 UTC, with the queue's one-hour time-to-live.
- The re-sent copy kept the message ID and dead-lettered again after three more deliveries. The
  original stayed in the dead-letter queue, so the count read 2. The purge left 0.
- Afterwards the queue's role assignments were three Azure Service Bus Data Senders, one Data
  Receiver and one Data Owner (`id-keda`), all service principals. The firewall was Deny with one IP
  rule, the cluster's egress IP.

### Deviations

- KEDA had just scaled the worker from 1 to 4 and then 5 pods for a burst from the scheduler. At
  10:19:18 its `abandoned_carts` job logged `Cancelled 625 abandoned orders`, the pending orders k6
  left in P9-03. So the three deliveries went to three different pods. By the re-send KEDA was back
  to 1 pod, and that pod took all three.
- The optional replay of an expired message (D16) was skipped for time. A replay that succeeds is
  still untested.
- `kubectl logs -l` prints only the last 10 lines of each pod by default. Add `--tail=-1` to see
  every delivery.

## P9-07: Test payment-service outage behaviour

Status: Passed on 3 December 2026. Card
[#92](https://github.com/tahmidachoudhury/aks-v2-platform/issues/92).

payment-service was scaled to zero for about two minutes while an order moved forward (D17, D18).
Nothing on the order path calls payment-service yet, since the worker only logs, so this records
what callers see.

### What was run

A loop on the laptop sent three calls every 3 s, each with a 5 s timeout: a customer
`POST /api/orders/`, a customer `GET /api/payments/ledger` and an admin
`POST /api/payments/charge`. It stepped order 748, confirmed beforehand. This was the second run.
The first is under Deviations.

| Time | Event |
| --- | --- |
| 09:59:23 | T0: `kubectl -n apps scale deploy/payment-service --replicas=0` |
| 09:59:24 to 09:59:33 | The ledger and charge calls still succeeded while the old pods shut down |
| 09:59:47 | The ledger and charge calls timed out at 5 s with no response. They did in every round until the scale-up |
| 10:00:00 | Order 748 stepped to `processing`, 200 |
| 10:00:13 | Stepped to `shipped`, 200 |
| 10:00:27 | 0 payment-service pods. The HPA read `ScalingActive=False` (`ScalingDisabled`), desired 0. Argo CD read payment-service Synced and Healthy, since Git sets no replicas |
| 10:01:41 | Scaled back to 2, T0 + 138 s |
| 10:01:49 | Ledger 200 and charge 201 again |
| 10:01:50 | 2/2 Ready, 9 s after the scale-up |
| 10:02:28 | Stepped to `delivered`, 200 |

### Result

- `POST /api/orders/` returned 201 in every round, before, during and after the outage. Order 748
  reached `delivered`.
- Payment calls failed while payment-service was at zero, but they hung instead of getting a 502
  (see Deviations). They succeeded again from 10:01:49.
- After the drill, each of the 29 completed payments had exactly two ledger rows. 3 more had failed
  with no ledger rows, from payment-service's random 1-in-10 decline (402). The `order-events`
  queue read 0 active and 0 dead-lettered.
- The HPA stopped while the Deployment was at zero and resumed after. Just after the scale-up it
  read `FailedGetResourceMetric` until the new pods had metrics. Argo CD showed payment-service
  Synced and Degraded for that window, as in
  [#249](https://github.com/tahmidachoudhury/aks-v2-platform/issues/249).

### Finding for P10-08

This stands as planned (D17). Once the worker calls `/charge`, a failed call abandons the message,
Service Bus redelivers it at once, and `max_delivery_count` is 3. A two-minute payment outage would
then dead-letter every event within seconds. P9-06 saw three deliveries in 0.2 s. Re-run this card
when the worker orchestration card lands.

### Deviations

- Run 1, from 09:55:32 to 09:58:13, had a script bug. The shell brace-expanded the status-step JSON
  into two half bodies, so every step got 400 and none reached the API. Its payment-side results
  matched run 2. Order 724, used in run 1, was left at `processing` after being stepped by hand
  while debugging.
- The loop probed every 3 s, not every 2 s as the card said. That kept the laptop under the
  gateway's 100 requests a minute per IP.
- The loop's timing skipped the `delivered` step during the outage, so it was sent at 10:02:28,
  after the outage.
- The card expected payment calls to get 502 `service unavailable` from the gateway. They hung until
  the 5 s client timeout instead. In a separate timing from 10:02:38 to 10:03:29, with
  payment-service at zero again and its pods gone, one admin charge with a 90 s client timeout got a
  502 after 31 s. The body was `Bad Gateway`, Traefik's page, not the gateway's JSON. The gateway's
  reverse proxy sets no dial timeout of its own, so Go's default of 30 s applies, and the gateway's
  `WriteTimeout` is also 30 s. The connection drops and Traefik answers. A short dial timeout in the
  gateway's proxy transport is a follow-up.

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

Status: Passed on 3 December 2026. Card
[#94](https://github.com/tahmidachoudhury/aks-v2-platform/issues/94).

The zone holding Postgres and Redis lost its only user node to a cordon, and both pods came back in
another zone with their data (D22, D23). The steps follow
[Zones](../k8s/data/README.md#zones-zrs-against-lrs) in the data README. The cluster came up for
this card alone in session C, from the Makefile's roots.

### What was run

The two `general` NAP nodes, both on-demand, were in uksouth-2 and uksouth-1. Both data pods ran on
the uksouth-2 node. The three system nodes, one per zone, carry `CriticalAddonsOnly:NoSchedule`.
Postgres needs on-demand capacity and has no toleration, so only the two `general` nodes could take
it.

Both PVCs use the `premium-zrs` StorageClass. `az disk show` read `Premium_ZRS` with no zones, and
each PV's node affinity allows uksouth-1 to 4 and the empty zone, so no single-zone term.

At 12:30:32 a drill customer placed five orders through a port-forward to api-gateway, since the
public host is back on the staging certificate. The orders table then read count 5 and max id 5,
and the drill recorded an md5 over each `id:status:total`. Redis got a sentinel key,
`p9-09-sentinel`, set to `set-122953`.

| After the delete | Time | Event |
| --- | --- | --- |
| -1 s | 12:31:10 | `kubectl cordon` the uksouth-2 `general` node, the zone's only user node |
| 0 s | 12:31:11 | `kubectl -n data delete pod postgres-0`, then `redis-0`. Postgres's budget refuses eviction, so delete, not drain |
| +23 s | 12:31:34 | `AttachVolume.Attach succeeded` for both volumes |
| +35 s | 12:31:47 | `redis-0` Ready on the uksouth-1 `general` node |
| +43 s | 12:31:54 | `postgres-0` Ready on the same node |
| +47 s | 12:31:58 | `kubectl uncordon` |
| +76 s | 12:32:27 | All 23 Applications Synced and Healthy again |

### Result

- Both pods came back in uksouth-1, from uksouth-2. The events show `SuccessfulAttachVolume`, and
  both VolumeAttachments name the uksouth-1 node, attached.
- The checksum matched: count 5, max id 5 and the same md5. The sentinel key returned
  `set-122953`, and `appendonly` read `yes`.
- Delete to Ready took 43 s for Postgres and 35 s for Redis. P5-03's move on 20 November took 170 s.
- No pod went Pending, and the scheduler preempted nothing. The uksouth-1 node had room for both
  data pods, so `data-critical` didn't need to preempt.
- All 15 app pods stayed Ready with 0 restarts. A new order through the gateway returned 201 after
  the move.

### Deviations

- Eight Applications showed Progressing for about 15 s after the move, while the services'
  readiness checks caught up with Postgres. All 23 were Healthy by 12:32:27.
- The zone wasn't fully drained, only cordoned. A drain of the uksouth-2 node would leave the five
  hard-spread services' pods from it Pending. The pool's 4 vCPU limit and the subscription's
  standard vCPU quota leave no room for a third `general` node
  ([Disruption and spread](../k8s/apps/README.md#disruption-and-spread),
  [#179](https://github.com/tahmidachoudhury/aks-v2-platform/issues/179)). That case wasn't run
  again live.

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

## P11-03: A test alert reaches email

Status: Passed on 4 December 2026. Card
[#109](https://github.com/tahmidachoudhury/aks-v2-platform/issues/109), with the alerts from
[`infra/newrelic`](../infra/newrelic/README.md) ([#265](https://github.com/tahmidachoudhury/aks-v2-platform/pull/265)).

### What was run

New Relic's own test went through the email channel at 16:10:52 UTC and returned `SUCCESS`. Tahmid
got the email.

Then a real issue, following the [dead-letter runbook](../infra/modules/servicebus/README.md#dead-letter-runbook).
At 16:20:49 Tahmid got Azure Service Bus Data Owner on `order-events` and his IP on the namespace
firewall. He sent one message with the body `not json` from the portal's Service Bus Explorer.

| Time (UTC) | What happened |
| --- | --- |
| 16:24:34 | The worker logged `Failed to parse event` and abandoned message `22f49c495447456aa0f08e36e0a7195d` for the third time. Service Bus dead-lettered it |
| 16:31:10 | The issue "Service Bus dead-letter queue not empty" opened. Tahmid got the email |
| About 16:37 | Tahmid purged the dead-letter queue. The count read 0 |
| 16:38:09 | His role and IP rule were removed. The namespace kept one IP rule |
| 16:49:24 | The issue closed on its own |

### Result

- The issue opened 6 min 36 s after the message was dead-lettered: the 5-minute threshold plus
  ingest delay.
- It closed 10 to 11 minutes after the count read 0.
- The discarded body hashed to SHA-256 `7ccfa1fbf3940e6f0c0375d87c0f9235a50514e14cb427bdfaf5077987b26ccf`.

### Deviations

- The test notification went through New Relic's API (`aiNotificationsTestChannelById`), not the
  Destinations page.

## #177: Default deny in platform blocks what it should and nothing else

Status: Passed on 6 December 2026, except the HTTP-01 path (Deviations). Card
[#177](https://github.com/tahmidachoudhury/aks-v2-platform/issues/177), with the policies in
[namespaces](../k8s/namespaces/README.md#platform).

### What was run

The branch's `networkpolicy-platform.yaml` was applied by hand with `kubectl apply -f` and removed
the same way, so Argo CD applies it from Git on merge. Argo CD leaves untracked resources alone, so
nothing reverted it in between. A busybox pod in `apps`, with a temporary allow-all egress policy so
only `platform`'s side decided, probed 13 targets before and after.

| Time (UTC) | What happened |
| --- | --- |
| 09:48 | Prechecks: 24 Applications Synced and Healthy, 15 ExternalSecrets Ready, `healthz` 200, KEDA's metric served |
| 09:54:14 | Policies applied |
| 09:55 to 10:10 | Probe, certificate, ExternalSecrets, webhook dry runs, KEDA under `make loadtest DURATION=3m RATE=30`, logs, then a soak |
| 10:10:12 | Policies removed, collector counters read |

### Result

- Probe: all 13 targets open before. After, only Traefik's Service on 443 and 80. Both webhooks,
  KEDA's operator and metrics server, ExternalDNS, Reloader, cert-manager's metrics, Traefik's
  metrics and dashboard ports, and the collector's OTLP ports were closed.
- Deleting `api-gateway-tls` got a Ready Certificate and a new Secret from Let's Encrypt staging in
  9 s.
- All 15 ExternalSecrets force-synced and stayed Ready.
- The External Secrets webhook (a CREATE dry run) and the cert-manager webhook (an UPDATE dry run)
  both answered.
- KEDA's metric rose from 0 to 3 under the load test and back, and the HPA read 3/5 at peak. k6
  ran three pods with 0 failed of 10,984 requests each.
- Collector counters from before the apply to after the removal: every refused and scraper-errored
  series stayed 0, no send-failed series appeared, and spans accepted rose from 804 to 68,360. Both
  collector pods kept 0 restarts.
- No network errors in any `platform` component's log, and 24 of 24 Applications stayed Healthy.

### Deviations

- Let's Encrypt staging reused the host's existing authorization, so the Order went valid with no
  Challenge. The HTTP-01 path, Traefik to the solver and cert-manager's self-check, wasn't
  exercised.
- The worker stayed at one replica: the queue never passed 5 messages a replica, so KEDA's
  scale-out wasn't seen, only the metric it scales on.
- The collectors serve their own metrics on the pod IP, not localhost, so port-forward couldn't
  read them. The probe read them before the apply and after the removal instead.

## #179: A drifted general node moves to the new spec by hand

Status: Passed on 6 December 2026. Card
[#179](https://github.com/tahmidachoudhury/aks-v2-platform/issues/179), the manual path in
[apps](../k8s/apps/README.md#disruption-and-spread). No quota raise.

### What was run

The drift came from one annotation on the `general` NodePool's template, which Karpenter hashes, so
both `general` NodeClaims turned Drifted. A second disruption budget, `nodes: "0"` for `Drifted`,
kept NAP's own drift attempts out of the way, and `argocd.argoproj.io/skip-reconcile` on the
`node-pools` Application kept Argo CD from undoing either. The node holding only the five's second
replicas was cordoned and its NodeClaim deleted. Then the annotation came off and the replacement
went through the same steps, so the drill ended with no drifted node. An earlier run drifted the
nodes without the budget, to watch NAP's own attempt.

| Time (UTC) | What happened |
| --- | --- |
| 10:12 to 10:21 | First run, no budget: NAP's own drift launched a third `general` node again and again, and each launch failed with `insufficient capacity, regional on-demand vCPU quota`. Aborted before any node moved |
| 11:13:29 | `skip-reconcile` on `node-pools` |
| 11:13:31 | The budget, then the annotation. Both `general` NodeClaims read Drifted within 75 s, with no third claim, and both patches held for 3 minutes |
| 11:17:02 | Round 1: `general-hjrl9` cordoned and its NodeClaim deleted. The five's pods on it went `Pending` |
| 11:17:25 | A first replacement, `general-twdfl`, failed on the regional vCPU quota while the old VM was still going |
| 11:17:30 | The quota read 8 of 10: the old VM was gone |
| 11:18:09 | `general-7zxw5` launched, in uksouth-1, on the drill's NodePool hash and not Drifted |
| 11:19:36 | `general-7zxw5` Ready |
| 11:21:43 | All five back at two Ready pods |
| 11:24:05 | Undo: the annotations removed. The NodePool's hash was back to its value before the drill, and only `general-7zxw5` read Drifted |
| 11:25:14 | Round 2: `general-7zxw5` cordoned and its NodeClaim deleted. A first replacement, `general-gwm92`, failed on quota the same way |
| 11:26:06 | `general-fdrzp` launched, in uksouth-1, on the hash from before the drill |
| 11:27:36 | `general-fdrzp` Ready |
| 11:28:36 | All five back at two Ready pods |
| 11:29:53 | Restore: the budget back to `nodes: "1"` alone, `skip-reconcile` removed, a hard refresh. `kustomize build k8s/node-pools` against the cluster with `kubectl diff` printed nothing, and `node-pools` and the other 23 Applications were Synced and Healthy |

### Result

- The NodeClaim delete got a Ready replacement node in about 2 min 34 s in round 1 and 2 min 22 s in
  round 2, read every 22 s. The five were back at two Ready pods 4 min 41 s and 3 min 22 s after
  each delete.
- The lowest Ready count any of the five reached was 1, in 132 reads every 5 s from 11:13:21 to
  11:30:24. No service ever had no Ready pod.
- The public host answered 200 to 199 of 200 checks every 5 s. One at 11:27:22, in round 2, timed
  out at 4 s between two 200s, while every service kept a Ready pod.
- NAP's own drift failed on quota, as the source predicted: with 10 of 10 regional standard vCPUs
  in use, it can't replace a `general` node by itself. Each round's first manual replacement failed
  the same way, because NAP launched before Azure had released the old VM's vCPUs. The next launch
  seconds later succeeded.
- Round 1's node came up on the drill's NodePool hash and round 2's on the original one. The drill
  ended with no Drifted NodeClaim and the NodePool matching Git.

### Deviations

- The first run was aborted at 10:21. Its watch log shows api-gateway at 0 Ready at 10:13:24, but
  that was this Mac losing the network: the health check, the AKS API and Azure Resource Manager all
  failed from 10:13:27 to 10:16:20. The cluster was fine. Its event watch kept only three of NAP's
  attempts, `general-45qrp`, `general-vfphc` and `general-bldnv`, all with the same quota error.
- Both replacements landed in uksouth-1, while the drilled node had been in uksouth-3. The zone
  spread is a preference, so the five stayed on two nodes in two zones.
