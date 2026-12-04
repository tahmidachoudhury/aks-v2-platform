# newrelic

**TL;DR:** The New Relic side of P11: one dashboard for P11-02 ([#108](https://github.com/tahmidachoudhury/aks-v2-platform/issues/108)) and an alert policy for P11-03 ([#109](https://github.com/tahmidachoudhury/aks-v2-platform/issues/109)) that emails Tahmid. It lives in the personal account in the EU region (O1, O7). Tahmid plans and applies it by hand with their own API key. CI only checks it. It isn't part of `make up` or `make down`, because New Relic objects outlive the cluster. The account ID and the email address are in a gitignored `terraform.tfvars`, never in Git.

The rulings O1 to O9 are on [#107](https://github.com/tahmidachoudhury/aks-v2-platform/issues/107). The data comes from the collector ([otel-collector](../../k8s/otel-collector/README.md)) and the services' own telemetry ([Tracing and metrics](../../docs/service-catalogue.md#tracing-and-metrics)).

## What it creates

| Resource | What it is |
| --- | --- |
| `newrelic_one_dashboard.services` | "aks-v2-platform services", four pages: Services, What changed, Saturation, Telemetry |
| `newrelic_alert_policy.platform` | "aks-v2-platform", one issue per condition and facet |
| `newrelic_nrql_alert_condition.platform`, five | Error rate, p95 latency, dead-lettered messages, PVC fill and a missing telemetry source |
| `newrelic_notification_destination.email` | The email address from `alert_email` |
| `newrelic_notification_channel.email` | Email, with the issue title as the subject |
| `newrelic_workflow.email` | Sends every issue from the policy to the channel, when it opens and when it closes |

Every query is in the `.tf` files. `main.tf` holds the shared clauses, `dashboard.tf` the widgets and `alerts.tf` the conditions.

## Before the first apply

The dashboard and two alerts read metrics that P11-02 added to the collector: Service Bus from `azure_monitor`, PVC fill, and pod memory and CPU against limit and request. Apply persistent, platform and argocd with that change first. Check it with the P11-02 queries in the collector's [Proving it](../../k8s/otel-collector/README.md#proving-it). You can create the objects earlier: the widgets stay empty and the conditions open nothing.

You need:

- A New Relic **User** API key (`NRAK-...`) for the personal account, kept in `~/.config/newrelic/aks-v2-nrak`. The collector's ingest licence key can't manage dashboards or alerts.
- `terraform.tfvars`, copied from [`terraform.tfvars.example`](terraform.tfvars.example), with `account_id` and `alert_email`. `.gitignore` covers every `*.tfvars`.
- `infra/backend.hcl`, as for the other roots. State goes to `newrelic.tfstate` in the private state account. It holds the email address.

## Plan and apply

Run from the repo root. The provider reads the key from `NEW_RELIC_API_KEY`. Set it per command, so it never sits in your shell or history:

```bash
tofu -chdir=infra/newrelic init -backend-config=../backend.hcl
NEW_RELIC_API_KEY=$(cat ~/.config/newrelic/aks-v2-nrak) tofu -chdir=infra/newrelic plan
NEW_RELIC_API_KEY=$(cat ~/.config/newrelic/aks-v2-nrak) tofu -chdir=infra/newrelic apply
```

`make newrelic` also runs the apply, once `NEW_RELIC_API_KEY` is set. The first plan adds 10 resources: the dashboard, the policy, five conditions, the destination, the channel and the workflow. The email shows as `(sensitive value)`. Never print the key with `echo` or `env`.

`tofu -chdir=infra/newrelic output dashboard_url` gives the dashboard link.

## The dashboard

The test is to answer which service, when it started, what changed and who is affected within 10 minutes, without `kubectl exec`. Every chart groups by service or workload, never by pod.

| Page | Answers | Widgets |
| --- | --- | --- |
| Services | Which service, when, who is affected | RED table by service. Requests, 5xx % and p95 over time by service. Routes, error responses by status code, error traces with their `trace.id`, failed traces by operation. Events sent and processed, and their error rate |
| What changed | What changed | Each workload's image tag, the number of tags in the time range, and restarts. Image tags over time, where a 2 marks a rollout. Restarts, available and unavailable replicas, and nodes reporting |
| Saturation | Is something full | Postgres connections against `max_connections`, database size, PVC used %. Redis memory against `maxmemory`, clients, evictions. Service Bus active and dead-lettered messages by queue, in and out, server errors and throttling. The busiest pod's memory against its limit and CPU against its request, by workload. Node CPU and memory |
| Telemetry | Is the pipeline whole | The five sources reporting, and GB ingested in the last day |

What changed reads `container.image.tag` from the `k8s_cluster` receiver. Each service image is tagged with the 12-character commit that built it, so the tag names the code. The value is already sent, so it costs no extra ingest. The collector's `k8s_attributes` could also stamp the tag on every span, but that adds an attribute to each span for an answer this page already gives.

## Alerts

| Condition | Query, in short | Fires when | Facet |
| --- | --- | --- | --- |
| [Service error rate](#service-error-rate) | 5xx share of `http.server.request.duration` | Above 5% in every minute for 5 minutes | `service.name` |
| [Service p95 latency](#service-p95-latency) | p95 of `http.server.request.duration` | Above 1 s in every minute for 10 minutes | `service.name` |
| [Dead-lettered messages](#dead-lettered-messages) | `azure_deadletteredmessages_average` | Above 0 in any minute of 5 | `metadata_EntityName`, the queue |
| [PVC fill](#pvc-fill) | `100 * (1 - available / capacity)` for PVCs | Above 80% in every minute for 15 minutes | `k8s.persistentvolumeclaim.name` |
| [Telemetry source missing](#telemetry-source-missing) | How many of five collector sources report | Below 5 in every 5-minute window for 30 minutes | None |

All five use the same signal settings:

- Event flow, one-minute windows (five for the telemetry condition) and a 120 s delay.
- No gap filling, so a minute with no requests isn't a minute of errors.
- Loss of signal after 15 minutes closes open issues and never opens one. The cluster is gone from about 5pm to 9am and the services can sit idle, so silence is normal. Opening issues on it would email every evening.
- Issues close themselves after 24 hours at most.

The thresholds suit a small cluster with bursty test traffic. Requiring every minute for 5 to 15 minutes means one bad request in a quiet minute pages no one. The dead-letter alert is the exception, since one message there is worth a look.

### Service error rate

A service returned 5xx for more than 5% of its requests for 5 minutes. On the Services page, find the service in the 5xx chart to see when it started. Check Routes and Error responses for routes and callers, and Error traces for a trace to follow. What changed shows whether a rollout or restart lines up.

### Service p95 latency

A service's p95 stayed above 1 second for 10 minutes. The services normally answer in milliseconds. Check Routes for the slow route. Then check Saturation: Postgres connections, Redis memory, and the busiest pod's CPU against its request.

### Dead-lettered messages

A queue holds dead-lettered messages. Follow the [dead-letter runbook](../modules/servicebus/README.md#dead-letter-runbook). The count comes from Azure Monitor and runs a minute or two behind. The issue closes when the count is 0 again, or at the evening teardown, when the namespace goes.

### PVC fill

The Postgres or Redis disk has been more than 80% full for 15 minutes. Both are new each morning, so a day's writes filled it. The sizes are in `volumeClaimTemplates` in [data](../../k8s/data/README.md).

### Telemetry source missing

The collector sends from five sources: `kubelet_stats` on the agents, then `k8s_cluster`, `postgresql`, `redis` and `azure_monitor` on `otel-cluster`. The condition fires when fewer than five have reported for 30 minutes. Check the collector's logs, as in its [Proving it](../../k8s/otel-collector/README.md#proving-it). The window is 30 minutes because the evening teardown removes Service Bus some minutes before the cluster.

It can't tell a silent collector from a cluster that is down. The morning checks after `make up` cover that.

## Proving it

P11-03's test is a test alert reaching the channel. Prove it twice: with New Relic's own test, then with a real issue.

**1. The destination and workflow.** In New Relic, open Alerts, then Destinations, and send a test notification from "aks-v2-platform email". Then open Workflows, "aks-v2-platform to email", and use "Test workflow". Expect two emails. If New Relic says the destination needs verifying, confirm the email it sends, then test again.

**2. A real issue.** Dead-letter one message, as in P9-06. Take steps 1 and 2 of the [dead-letter runbook](../modules/servicebus/README.md#dead-letter-runbook), then send a body that isn't JSON from the portal's Service Bus Explorer. The worker abandons it three times and Service Bus dead-letters it. Then run:

```sql
SELECT latest(azure_deadletteredmessages_average) FROM Metric FACET metadata_EntityName SINCE 30 minutes ago TIMESERIES
SELECT timestamp, event, conditionName, title FROM NrAiIncident WHERE policyName = 'aks-v2-platform' SINCE 1 hour ago
```

Expect the count at 1 within about 5 minutes, an issue for "Service Bus dead-letter queue not empty", and an email titled with it. Purge the dead-letter queue (runbook step 4) and remove your access (step 5). Expect a second email when the issue closes, about 5 minutes after the count reads 0. Record the times in [drills](../../docs/drills.md).

**3. The rest.** Run each condition's query from `alerts.tf` in the query builder with `SINCE 1 hour ago` added. Check each returns a value per facet, and expect five from the telemetry query. Check every dashboard widget shows data once traffic has run.

## Checks

Run offline from the repo root. Validate never calls New Relic, so a stand-in key is enough:

```bash
tofu fmt -check -recursive infra/newrelic
tofu -chdir=infra/newrelic init -backend=false
NEW_RELIC_API_KEY=validate-only tofu -chdir=infra/newrelic validate
```

CI runs the same, with tflint. It never plans or applies this root.
