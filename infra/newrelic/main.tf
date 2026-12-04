# The dashboard and alerts for the platform (P11-02 #108, P11-03 #109), in the
# personal New Relic account (O7). Applied by hand after reading the plan,
# never by CI, and not part of make up or make down: they outlive the
# cluster. See README.md.

locals {
  # The services' request duration histogram (P11-05). Every service sets
  # service.namespace, so this picks exactly the nine.
  http = "FROM Metric WHERE service.namespace = 'order-fulfilment'"

  # A span that failed: a 5xx server span, or any span with an error status,
  # such as the worker's process order-events.
  error_spans = "FROM Span WHERE service.namespace = 'order-fulfilment' AND (otel.status_code = 'ERROR' OR http.response.status_code >= 500)"

  # One metric from each source the collector sends, so the count is 5 while
  # all of them report: kubelet_stats (agent), k8s_cluster, postgresql, redis
  # and azure_monitor (otel-cluster). The services' own metrics are left out,
  # since an idle service sends none.
  sources = "SELECT uniqueCount(metricName) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' AND metricName IN ('k8s.node.cpu.usage', 'k8s.pod.phase', 'postgresql.backends', 'redis.clients.connected', 'azure_activemessages_average')"

  # Facets for a workload, whatever its kind. A pod carries exactly one.
  workload = "k8s.deployment.name, k8s.statefulset.name, k8s.daemonset.name"
}
