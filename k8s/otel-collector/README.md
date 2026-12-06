# otel-collector

**TL;DR:** The OpenTelemetry Collector, contrib 0.166.0, is the cluster's only telemetry pipeline (P11-01 #107, P11-04 #110). It runs in `platform` as two releases of chart `opentelemetry-collector` 0.184.1, both installed by Argo CD's `otel-collector` Application at wave 9, with the services. `otel-agent` is a DaemonSet that reads each node's kubelet. `otel-cluster` is one pod that reads the Kubernetes API, Postgres, Redis and Service Bus's Azure Monitor metrics, and takes OTLP traces and metrics on 4317 and 4318. Both send OTLP over HTTPS to New Relic's EU endpoint, with the licence key from Key Vault. There are no logs and no New Relic agent. Every pod meets `restricted`. Collection runs every 60 s and drops IDs that change with every pod, to keep ingest small.

The rulings O1 to O9 are on [#107](https://github.com/tahmidachoudhury/aks-v2-platform/issues/107). The stack choice is in [Observability](../../docs/architecture-decisions.md#observability).

## What runs

| Release | Kind | Pods | Receivers | Sends |
| --- | --- | --- | --- | --- |
| `otel-agent` | DaemonSet `otel-agent-agent` | One a node, six at most | `kubelet_stats`: node and pod CPU, memory, network and filesystem, and PVC fill, from the node's own kubelet | Metrics |
| `otel-cluster` | Deployment `otel-cluster`, Service `otel-cluster` | One | `k8s_cluster`: pod phase, restarts, Deployment and node state. `postgresql` and `redis`. `azure_monitor`: Service Bus queue metrics. `otlp` on 4317 (gRPC) and 4318 (HTTP) | Metrics and traces |

| File | What it is |
| --- | --- |
| `values-agent.yaml`, `values-cluster.yaml` | Each release's values. Argo CD reads them through the `$values` ref |
| `external-secret.yaml` | `newrelic-license-key` for both releases, and `otel-collector-data` with the Postgres monitor and Redis passwords for `otel-cluster` |
| `kustomization.yaml` | Renders the ExternalSecrets. The values files aren't listed, so kustomize ignores them |

The chart adds `-agent` to a DaemonSet's name, so the agent's DaemonSet and ConfigMap are `otel-agent-agent`. Its ServiceAccount and ClusterRole are `otel-agent`.

## Why two releases

Each receiver has to run in one place:

- `kubelet_stats` reads one kubelet. Each pod reads only its own, through `${env:K8S_NODE_IP}:10250`, so a busy node costs only its own agent.
- `k8s_cluster`, `postgresql`, `redis` and `azure_monitor` would send every series once per pod in a DaemonSet. One replica sends each once, with no leader election.
- The OTLP receiver needs a stable Service. Behind `otel-cluster` it is one address, and its `k8s_attributes` sees every pod, so it can name the sender of any span.

The chart's presets add the receivers, processors and read-only ClusterRole rules: `kubeletMetrics` and `kubernetesAttributes` on the agent, `clusterMetrics` and `kubernetesAttributes` on the cluster release. Both releases sit in one Application, as cert-manager's chart and issuers do, so they install and roll back together. `$otelVersion` in `argocd/apps/templates/platform.yaml` pins the chart for both.

## Which nodes the agent covers

The agent tolerates two taints, so it runs on every node with pods:

| Nodes | Taint | Why the agent goes there |
| --- | --- | --- |
| The three `aks-system` nodes | `CriticalAddonsOnly=true:NoSchedule` | Argo CD, CoreDNS, Cilium's operator and the AKS add-ons run there. Their CPU and memory matter most when the cluster struggles |
| `general` (NAP, on-demand) | None | Every service, Postgres, Redis and `platform` |
| `spot` (NAP) | `kubernetes.azure.com/scalesetpriority=spot:NoSchedule` | The worker prefers it |

The DaemonSet controller adds its own tolerations for not-ready, unreachable and pressure taints. A blanket `operator: Exists` would also tolerate Cilium's startup taint, `node.cilium.io/agent-not-ready`. That taint keeps pods off a new node until Cilium can give them an address, so the agent must wait for it.

`otel-cluster` has neither toleration. It runs on `general`, like the rest of `platform`.

## The pipelines

| | Agent | Cluster |
| --- | --- | --- |
| Receivers | `kubelet_stats` | `otlp`, `k8s_cluster`, `postgresql`, `redis`, `azure_monitor` (metrics). `otlp` (traces) |
| Processors | `memory_limiter`, `filter/volumes`, `k8s_attributes`, `resource`, `batch` | `memory_limiter`, `k8s_attributes`, `resource`, `batch` |
| Extensions | `health_check` | `health_check`, `azure_auth` |
| Exporter | `otlp_http/newrelic` | The same |

- `memory_limiter` checks every 5 s and refuses data above 80% of the container's memory limit. The chart also sets `GOMEMLIMIT` to 80% of the limit.
- `filter/volumes`, on the agent only, drops every volume metric whose `k8s.volume.type` isn't `persistentVolumeClaim` ([Disk fill](#disk-fill)).
- `k8s_attributes` adds the workload's name, such as `k8s.deployment.name`, which the kubelet doesn't report. The agent's watches only pods on its own node. The metadata list is the preset's, less the IDs and timestamps.
- `resource` sets `k8s.cluster.name` to `aks-v2-platform`, which New Relic's Kubernetes views group by. It deletes every `k8s.*.uid`, `container.id` and `k8s.pod.start_time`.
- `batch` sends at most 1,000 data points or spans a request, since New Relic refuses a payload over 1 MB.
- `otlp_http/newrelic` sends to `https://otlp.eu01.nr-data.net` (port 443) with `api-key` from `NEW_RELIC_LICENSE_KEY` and `zstd` compression. New Relic recommends OTLP over HTTP with protobuf, and `zstd` over `gzip` ([OTLP best practices](https://docs.newrelic.com/docs/opentelemetry/best-practices/opentelemetry-otlp/)). It converts cumulative sums to deltas itself, so there is no `cumulativetodelta` processor.

There is no `resourcedetection`. The cluster name is static, so `resource` sets it, and the `aks` detector would read Azure's instance metadata from every pod.

Removed from the chart's defaults: the Jaeger, Zipkin and Prometheus receivers, the debug exporter and the logs pipeline (O5). The collector's own metrics stay in the pod on 8888 and aren't exported.

## Keeping ingest small (O9)

- Every receiver collects every 60 s.
- `kubelet_stats` collects node, pod and volume metrics. Each pod runs one container, so container metrics would repeat the pod's. Volume metrics cover every mounted volume, so `filter/volumes` keeps only the two PVCs, and the three inode metrics are off. That leaves four series: available and capacity for `data-postgres-0` and `data-redis-0`.
- Two pod metrics that are off by default are on: `k8s.pod.memory_limit_utilization` and `k8s.pod.cpu_request_utilization`, one series each per pod with a limit or request. No pod here sets a CPU limit, so CPU is measured against its request.
- `azure_monitor` asks for six Service Bus metrics, each with one aggregation, split by queue. With one queue that is six series, plus a namespace-level row for some metrics.
- `redis.maxmemory` is on, one series.
- `k8s_cluster` drops `k8s.replicaset.desired` and `k8s.replicaset.available`. Each Deployment keeps three old ReplicaSets, and `k8s.deployment.*` already reports desired and available pods.
- No UIDs, container IDs or start times. Pod names stay, since they name the pod in New Relic.

This is an estimate, not a measurement: about 1,800 data points a minute for six nodes and about 70 pods. At roughly 0.5 KB each, that is about 50 MB an hour, or about 11 GB a month at 10 hours a day on 22 days. That is well inside the 100 GB free tier. Check it on New Relic's usage page after the live window.

P11-02 adds about 155 data points a minute: about 140 for the two utilisation metrics, four for the PVCs, about ten from Service Bus and one for Redis. That is about 5 MB an hour, or about 1 GB a month, on the same assumptions. Measured on 4 December 2026, before this change, the whole account took about 97 MB an hour, so expect about 102.

The services add their own traces and metrics (P11-05, [Tracing and metrics](../../docs/service-catalogue.md#tracing-and-metrics)). Health checks make none. A request through the gateway makes three spans, and each event two more. The dashboard UI refreshes every 15 s while its page is visible, and loads only the stats and the open tab: 6 spans a refresh on most tabs, 9 on Payments or Shipping, and 3 on Services, whose health probes make none. One open tab is about 1,400 spans an hour on the Orders tab, and 700 to 2,200 depending on the tab. Each service reports only request duration histograms, one series per route, method and status, every 60 s. At about 1 KB a span or histogram point, that is about 5 MB an hour with the dashboard open, or about 1 GB a month on the same hours. This is an estimate too.

## Secrets

| Secret in `platform` | Key Vault secret | Read by | Refresh |
| --- | --- | --- | --- |
| `newrelic-license-key`, key `license-key` | `newrelic-license-key`, set by hand | Both releases, as `NEW_RELIC_LICENSE_KEY` | Hourly |
| `otel-collector-data`, keys `postgres-monitor-password` and `redis-password` | `postgres-monitor-password`, generated. `redis-password`, generated | `otel-cluster`, as `POSTGRES_MONITOR_PASSWORD` and `REDIS_PASSWORD` | Hourly |

Tahmid sets the licence key once, from the clipboard. The command is in [keyvault](../../infra/modules/keyvault/README.md#the-new-relic-licence-key).

Reloader restarts the releases that read a Secret when it changes (`secret.reloader.stakater.com/reload` on each workload). The services' Postgres and Redis copies wait for `force-sync`, so that the server moves first. The collector's don't need to: an early rotation only costs it a gap in the graphs, never a failed request. A Redis rotation is in step once `redis-0` restarts. After a monitor password rotation, run `app-role.sql` again, as for `postgres-password` ([Rotating a password](../data/README.md#rotating-a-password)).

## Postgres and Redis

Postgres: the `monitor` role, created by [`app-role.sql`](../data/postgres/app-role.sql). It holds `pg_monitor` and nothing else, so it reads the statistics views and can't read or write a table. Its own Key Vault secret, `postgres-monitor-password`, means the collector never holds the `app` or superuser password. The receiver keeps three connections open, one to `orders` and two to `postgres`, and opens a fourth during a scrape. `CONNECTION LIMIT 5` caps the role well inside `max_connections` ([data](../data/README.md#postgres-connections)). The server has no TLS, so the receiver sets `tls.insecure`, as the services use `sslmode=disable`.

Redis: the existing `requirepass`, as the default user. Redis has no ACL user here, so the collector could run any command. It runs `INFO` only. A read-only ACL user is the fix if that ever matters.

## Service Bus

The `azure_monitor` receiver reads the namespace's metrics from the Azure Monitor API: `ActiveMessages` and `DeadletteredMessages` (average), and `IncomingMessages`, `OutgoingMessages`, `ServerErrors` and `ThrottledRequests` (total), every 60 s. Azure splits each by queue, so each data point carries `metadata_EntityName`. The receiver names each metric `azure_<metric>_<aggregation>` in lower case, such as `azure_deadletteredmessages_average`, and adds `name` (the namespace), `resource_group`, `type`, `location` and `timegrain`. Azure publishes a minute's value a minute or two late, so these lag the rest.

It signs in as `id-otel-cluster`, a workload identity like the services' ([workload-identity](../../infra/modules/workload-identity/README.md)). That identity holds Monitoring Reader on the Service Bus namespace and nothing else, so it can read metrics and settings but no message. The receiver lists the resources of type `Microsoft.ServiceBus/namespaces` in `rg-aks-v2-platform`, and the namespace is the only one it can see.

| Value | Where it comes from |
| --- | --- |
| Client ID | `azure.clientIds.otel-cluster`, which `infra/argocd` reads from persistent. Argo CD puts it on the `otel-cluster` ServiceAccount as `azure.workload.identity/client-id` |
| Tenant ID and token file | The workload identity webhook, because the pod carries `azure.workload.identity/use: "true"`. It mounts the token and sets `AZURE_TENANT_ID` and `AZURE_FEDERATED_TOKEN_FILE` |
| Subscription | `azure.subscriptionId`, set as `subscription_ids` in the Application's `valuesObject` |
| Resource group | `rg-aks-v2-platform`, in `values-cluster.yaml`. It is the platform root's fixed name, like `rg-aks-v2-ingress` in Traefik's values |

The `azure_auth` extension holds the credential. The receiver's own `credentials: workload_identity` still works but is deprecated since 0.129.0. The federated credential lives in platform with the others, so it is new each morning. If the receiver logs `AADSTS70021` or `no matching federated identity record`, platform hasn't been applied since persistent added the identity.

The namespace firewall doesn't apply: the receiver calls `management.azure.com` and `login.microsoftonline.com`, never the namespace's own endpoint.

## Disk fill

Postgres and Redis each keep their data on a PVC, `data-postgres-0` (20 Gi) and `data-redis-0` (10 Gi). `kubelet_stats` reports `k8s.volume.available` and `k8s.volume.capacity` for every volume a pod mounts. Only the pod spec says which are PVCs, so `extra_metadata_labels: [k8s.volume.type]` has the receiver read the kubelet's `/pods` too. That sets `k8s.volume.type` and, for a PVC, `k8s.persistentvolumeclaim.name`. `filter/volumes` drops the rest.

Reading `/pods` needs `get` on `nodes/pods`, added through `clusterRole.rules`. On Kubernetes 1.37 the kubelet authorises `/pods` as `nodes/pods` (fine-grained kubelet authorisation). `nodes/proxy` would also work, but it covers every kubelet endpoint, exec included. The two utilisation metrics read the pods' limits and requests from the same call. If the kubelet refuses it, the scrape fails as a whole and the agent logs `call to /pods endpoint failed`. Then every node and pod metric stops, not only these, which [Proving it](#proving-it) checks.

## NetworkPolicies

| Policy | Namespace | Allows |
| --- | --- | --- |
| `allow-otel-collector` | `apps` | The nine services (`app.kubernetes.io/part-of: order-fulfilment`) out to `otel-cluster` on 4317 and 4318 |
| `postgres` | `data` | `otel-cluster` in to Postgres on 5432, beside the services and the migration Job |
| `redis` | `data` | `otel-cluster` in to Redis on 6379, beside api-gateway |
| `otel-cluster` | `platform` | The nine services in on 4317 and 4318, and the collector out to Postgres on 5432 and Redis on 6379 |
| `otel-agent` | `platform` | Each agent out on 10250 to any address, for its own node's kubelet |
| `allow-https-egress` | `platform` | Every pod out on 443: the API server, New Relic, Azure Resource Manager and Entra ID |

`allow-otel-collector` is one policy in [namespaces](../namespaces/README.md#networkpolicies), beside `allow-dns`. The `part-of` label picks exactly the nine services: the migration Job and the HTTP-01 solver don't carry it. The peers pick the collector by `app.kubernetes.io/name: opentelemetry-collector` and `app.kubernetes.io/instance: otel-cluster`, so the agents get no access.

`platform` starts from default deny, and its policies live in [namespaces](../namespaces/README.md#platform) with the rest of the namespace's. The agent's kubelet rule is a port with no peer, since Cilium can't match a node's address. So it opens 10250 to any address, every node's kubelet included, not just the agent's own. The kubelet still authorises each call, and the agent may read only `nodes/stats` and `nodes/pods`.

## Pod Security

The chart's defaults break `restricted`. It sets no security context, and in a DaemonSet it puts every port on the host as a `hostPort`. Both values files set:

- `runAsNonRoot: true`, user and group 10001 (the image's user), `seccompProfile: RuntimeDefault`.
- `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, `readOnlyRootFilesystem: true`.

The agent opens no port, so it has no `hostPort`. It reads the kubelet with its ServiceAccount token and gets the node's IP from the downward API (`status.hostIP`). It needs no `hostNetwork` and no `hostPath`. Its only volume is its ConfigMap.

The cluster CA signs the kubelet's serving certificate. AKS turns on kubelet serving certificate rotation for node pools on Kubernetes 1.27 or later ([certificate rotation](https://learn.microsoft.com/en-us/azure/aks/certificate-rotation)). So `kubelet_stats` verifies it with the ServiceAccount's CA, with no `insecure_skip_verify`. If a node's agent logs `x509` errors, its pool doesn't have rotation on. Then add `insecure_skip_verify: true` under `kubelet_stats` in `values-agent.yaml` and record why here.

## Quota

| Pods | Each | Count | CPU requests | Memory requests | Memory limits |
| --- | --- | --- | --- | --- | --- |
| `otel-agent` | 10m, 64Mi, 192Mi limit | 6 (3 system, 2 general, 1 spot) | 60m | 384Mi | 1,152Mi |
| `otel-cluster` | 25m, 128Mi, 384Mi limit | 1 | 25m | 128Mi | 384Mi |
| **Collector** | | **7** | **85m** | **512Mi** | **1,536Mi** |
| Rest of `platform` ([apps](../apps/README.md#platform-quota)) | | 13 | 230m | 672Mi | 2,560Mi |
| **Steady state** | | **20** | **315m** | **1,184Mi** | **4,096Mi** |
| At once: cert-manager's check Job, a seventh agent while NAP replaces a node, an `otel-cluster` rollout | | +3 | +85m | +256Mi | +832Mi |
| **Peak** | | **23 of 25** | **400m of 500m** | **1,440Mi of 2Gi** | **4,928Mi of 5Gi** |

The steady state filled the old quota exactly on pods and memory limits, so one more pod would have been refused. [`quota-platform.yaml`](../namespaces/quota-platform.yaml) now allows 25 pods and 5Gi of limits. CPU and memory requests stay at 500m and 2Gi.

The sizes come from the image: idle, with OTLP in and debug out, the contrib binary used 38 MiB natively on arm64. The `postgresql` and `redis` receivers at 10 s intervals held 42 MiB. The informers in `k8s_attributes` and `k8s_cluster` add to that, so the cluster release has more room. The `general` pool carries two agents and `otel-cluster`, 45m and 256Mi. The other four agents sit on the system and spot nodes. Check real use in the live window with `kubectl top`.

## Before it merges

The collector sits in the last wave, so if its own ExternalSecrets can't find their Key Vault secrets, only `otel-collector` goes Degraded. But `postgres-credentials` in `data` now also reads `postgres-monitor-password`, and without it Postgres doesn't start and the root never reaches the services. So, in this order:

1. Merge and apply the persistent change that generates `postgres-monitor-password` (two approvals in the `infra` environment).
2. Set `newrelic-license-key` ([keyvault](../../infra/modules/keyvault/README.md#the-new-relic-licence-key)).
3. Then merge this.

Both secrets live in the persistent vault, so this is a one-off.

Merge while the cluster is down if you can. The change to `app-role.sql` gives the `postgres-init` ConfigMap a new hash, so on a live cluster `postgres-0` restarts and the services lose Postgres until it is Ready. The image skips init scripts on a disk that holds data, so `monitor` doesn't exist until you run `app-role.sql` by hand ([data](../data/README.md#connecting)). The next morning's empty disk gets it anyway.

## Install each morning

Argo CD's `otel-collector` Application installs both releases and the ExternalSecrets at wave 9, with the services ([argocd](../../argocd/README.md#how-the-cluster-comes-up)). The root never waits on the last wave. So a missing licence key or a failed image pull leaves only this Application Degraded, and the platform still comes up. By then the ClusterSecretStore (wave 3), `data` (6) and the migrations (8) are Healthy, so the `postgresql` and `redis` receivers connect first time. The services start in the same wave, so their first OTLP exports may retry for a minute until `otel-cluster` is Ready.

To upgrade, read the chart's [UPGRADING.md](https://github.com/open-telemetry/opentelemetry-helm-charts/blob/main/charts/opentelemetry-collector/UPGRADING.md) and the collector's release notes. Change `$otelVersion` in `argocd/apps/templates/platform.yaml`, and the image tag and digest in both values files. Then run the checks in [Validate](#validate).

## Proving it

These need a live cluster after `make up`, with both Key Vault secrets set. Run them from the repo root.

```bash
K() { kubectl --context aks-v2-platform "$@"; }
K -n argocd get application otel-collector
K -n platform get externalsecret newrelic-license-key otel-collector-data
# One agent per node, every node.
K get nodes --no-headers | wc -l
K -n platform get daemonset otel-agent-agent -o jsonpath='{.status.numberReady}{"\n"}'
K -n platform get pods -l app.kubernetes.io/name=opentelemetry-collector -o wide
K -n platform top pods -l app.kubernetes.io/name=opentelemetry-collector
# Errors from the last 10 minutes: x509 (kubelet TLS), 401 or 403 (licence
# key), connection refused (Postgres, Redis or a NetworkPolicy).
K -n platform logs daemonset/otel-agent-agent --since=10m | grep -iE 'error|x509|40[13]' | head
K -n platform logs deployment/otel-cluster --since=10m | grep -iE 'error|40[13]|refused' | head
```

Expect `Synced Healthy`, both ExternalSecrets `SecretSynced`, the node count equal to `numberReady`, every pod Running with one on each node, and no error lines.

Exports to New Relic, from the collector's own counters. The metrics port listens on the pod IP only, so use the API server's pod proxy:

```bash
for pod in $(K -n platform get pods -l app.kubernetes.io/name=opentelemetry-collector -o name | cut -d/ -f2); do
  echo "== $pod"
  K get --raw "/api/v1/namespaces/platform/pods/$pod:8888/proxy/metrics" \
    | grep -E '^otelcol_exporter_(sent|send_failed)_(metric_points|spans)'
done
```

Expect `sent_metric_points` above 0 and `send_failed_metric_points` at 0 or absent, for every pod.

P11-04 (#110): spans reach New Relic, and the services' NetworkPolicy lets them through. Send test spans from a pod in `apps` with the services' `part-of` label. The services' own traces and metrics (P11-05) are proved in [apps](../apps/README.md#proving-it):

```bash
IMG=ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:v0.166.0
smoke() {  # $1: extra labels
  K -n apps run "otel-smoke-$RANDOM" --rm -i --restart=Never --image=$IMG --labels="app.kubernetes.io/name=otel-smoke$1" \
    --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":10001,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"smoke","image":"'$IMG'","args":["traces","--otlp-endpoint=otel-cluster.platform.svc.cluster.local:4317","--otlp-insecure","--traces=5","--service=otel-smoke-test"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}'
}
smoke ",app.kubernetes.io/part-of=order-fulfilment"
smoke ""
```

Expect the first run to end with `traces generated` and no export error. Expect the second, without the label, to fail to export with a timeout, since default deny blocks it. Then in New Relic's query builder:

```sql
SELECT count(*) FROM Span WHERE service.name = 'otel-smoke-test' SINCE 15 minutes ago
```

Expect 10: five traces of two spans each.

P11-01 (#107): metrics from all nine services and the data layer. In New Relic:

```sql
SELECT uniqueCount(k8s.node.name) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' SINCE 15 minutes ago
SELECT latest(k8s.pod.memory.working_set) FROM Metric WHERE k8s.namespace.name = 'apps' FACET k8s.deployment.name, k8s.statefulset.name SINCE 15 minutes ago
SELECT latest(postgresql.backends) FROM Metric FACET postgresql.database.name SINCE 15 minutes ago
SELECT latest(redis.clients.connected) FROM Metric SINCE 15 minutes ago
```

Expect the node count from above, nine services, `orders`, and a Redis client count. In the cluster, check the monitor role's connections:

```bash
K -n data exec postgres-0 -- psql -U postgres -d orders -tAc \
  "SELECT usename, datname, count(*) FROM pg_stat_activity WHERE usename = 'monitor' GROUP BY 1, 2"
```

Expect `monitor|orders|1` and `monitor|postgres|2`.

P11-02 (#108): Service Bus, disk fill and the utilisation metrics. First, the agent can still read `/pods`, and the receiver can sign in:

```bash
K -n platform logs daemonset/otel-agent-agent --since=10m | grep -E '/pods|volume metadata' | head
K -n platform logs deployment/otel-cluster --since=10m | grep -iE 'azure|AADSTS|authoriz' | head
K -n platform get pod -l app.kubernetes.io/instance=otel-cluster \
  -o jsonpath='{range .items[*].spec.containers[0].env[*]}{.name}{"\n"}{end}' | grep AZURE_
```

Expect no lines from the first two, and `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_FEDERATED_TOKEN_FILE` and `AZURE_AUTHORITY_HOST` from the third. Then in New Relic, after five minutes:

```sql
SELECT latest(azure_activemessages_average), latest(azure_deadletteredmessages_average) FROM Metric FACET metadata_EntityName SINCE 30 minutes ago
SELECT keyset() FROM Metric WHERE metricName = 'azure_activemessages_average' SINCE 30 minutes ago
SELECT latest(k8s.volume.capacity) / 1073741824, latest(k8s.volume.available) / 1073741824 FROM Metric FACET k8s.persistentvolumeclaim.name, k8s.volume.type SINCE 15 minutes ago
SELECT uniqueCount(k8s.volume.name) FROM Metric WHERE metricName = 'k8s.volume.capacity' SINCE 15 minutes ago
SELECT max(k8s.pod.memory_limit_utilization), max(k8s.pod.cpu_request_utilization) FROM Metric WHERE k8s.namespace.name = 'apps' FACET k8s.deployment.name, k8s.statefulset.name SINCE 15 minutes ago
SELECT latest(redis.memory.used) / latest(redis.maxmemory) FROM Metric SINCE 15 minutes ago
```

Expect `order-events` with a count, and perhaps a `-NamespaceOnlyMetric-` row. Expect `metadata_EntityName` in the keyset, two PVCs of 20 and 10 GiB with type `persistentVolumeClaim`, a volume count of 2, nine services with ratios between 0 and about 1, and a Redis ratio below 1. If the keyset spells the queue dimension another way, such as `metadata_entityname`, change the queries in [`infra/newrelic`](../../infra/newrelic/README.md) to match. Then run the O9 check below.

O9: after the window, open New Relic's usage page, or run:

```sql
SELECT sum(GigabytesIngested) FROM NrConsumption WHERE productLine = 'DataPlatform' FACET usageMetric SINCE 1 day ago
```

Compare the result with the estimate in [Keeping ingest small](#keeping-ingest-small-o9).

## Validate

Offline, from the repo root. On every pull request, `.github/workflows/manifests.yml` builds this folder, renders the Argo CD Application, renders both releases with their values files and checks them with kubeconform. It doesn't run the collector's own config check, so run the rest by hand after any change here:

```bash
helm repo add open-telemetry https://open-telemetry.github.io/opentelemetry-helm-charts
# What Argo CD adds to otel-cluster, with stand-in IDs.
cat > /tmp/otel-argo.yaml <<'EOF'
serviceAccount:
  annotations:
    azure.workload.identity/client-id: "00000000-0000-0000-0000-000000000008"
config:
  receivers:
    azure_monitor:
      subscription_ids: ["00000000-0000-0000-0000-000000000000"]
EOF
for r in agent cluster; do
  extra=(); [ $r = cluster ] && extra=(-f /tmp/otel-argo.yaml)
  helm template otel-$r open-telemetry/opentelemetry-collector --version 0.184.1 -n platform \
    -f k8s/otel-collector/values-$r.yaml "${extra[@]}" --kube-version 1.37.0 > /tmp/otel-$r.yaml
  kubeconform -strict -summary -kubernetes-version 1.37.0 \
    -schema-location 'https://raw.githubusercontent.com/yannh/kubernetes-json-schema/e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json' \
    /tmp/otel-$r.yaml
  yq 'select(.kind == "ConfigMap") | .data.relay' /tmp/otel-$r.yaml > /tmp/otel-$r-relay.yaml
done
# The collector checks its own config. kubelet_stats reads the ServiceAccount's
# CA at start, so the agent needs a stand-in. Docker Desktop shares only
# your home folder, so keep it there.
SA=$HOME/.cache/otel-sa; mkdir -p "$SA"
openssl req -x509 -newkey rsa:2048 -nodes -keyout /dev/null -out "$SA/ca.crt" -subj /CN=test -days 1 2>/dev/null
echo test > "$SA/token"
IMG=docker.io/otel/opentelemetry-collector-contrib:0.166.0@sha256:3e18fe04181de50bdd72e23ad4a4d6214b54351e63d496f1c58127cc4541ad7f
for r in agent cluster; do
  docker run --rm -v "$SA":/var/run/secrets/kubernetes.io/serviceaccount:ro -e RELAY="$(cat /tmp/otel-$r-relay.yaml)" \
    -e MY_POD_IP=127.0.0.1 -e K8S_NODE_IP=127.0.0.1 -e K8S_NODE_NAME=test \
    -e NEW_RELIC_LICENSE_KEY=test -e POSTGRES_MONITOR_PASSWORD=test -e REDIS_PASSWORD=test \
    -e AZURE_CLIENT_ID=test -e AZURE_TENANT_ID=test -e AZURE_FEDERATED_TOKEN_FILE=/test \
    "$IMG" validate --config=env:RELAY && echo "$r: valid"
done
rm -r "$SA"
```

Expect `Valid: 5` for the agent and `Valid: 6` for the cluster release, then `agent: valid` and `cluster: valid`. The config goes in through an environment variable because the image has no shell, and Docker Desktop doesn't share `/tmp`. The receivers refuse an empty password, and `azure_auth` an empty client ID, so the check needs stand-ins for the Secrets and for the webhook's variables too. Run it in bash, for the array.

Before installing, render each release and dry-run it against `platform`, as [namespaces](../namespaces/README.md#pod-security) describes. Expect no `violates PodSecurity` warning.
