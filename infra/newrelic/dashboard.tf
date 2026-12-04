# One dashboard, four pages, for the card's question: which service, when it
# started, what changed and who is affected, without kubectl exec (P11-02,
# #108). Every chart groups by service or workload, never by pod. No widget
# sets SINCE, so the time picker governs all of them, except the ingest
# billboard. Layout is a 12-column grid. Each widget is a line, table,
# billboard or markdown, and the dynamic blocks below turn the lists into
# widgets. README.md walks through it.

locals {
  pages = [
    {
      name = "Services"
      widgets = [
        {
          type = "markdown", title = "How to read this page", row = 1, column = 1, width = 4, height = 3
          text = <<-EOT
            ### Which service, since when, who is affected

            The **table** ranks the services by request rate, 5xx share and p95. The three **charts** below it show when a change started. **Routes** and **Error responses** say which callers and paths are hit. **Error traces** lists failed requests: paste a `trace.id` into Distributed tracing to see every service it crossed.

            The worker and scheduler serve no HTTP, so their failures show only in the trace and event widgets. **What changed** has deploys and restarts.
          EOT
        },
        {
          type  = "table", title = "RED by service", row = 1, column = 5, width = 8, height = 3
          query = "SELECT rate(count(http.server.request.duration), 1 minute) AS 'Requests a minute', percentage(count(http.server.request.duration), WHERE http.response.status_code >= 500) AS '5xx %', percentile(http.server.request.duration, 95) AS 'p95 (s)' ${local.http} FACET service.name LIMIT 20"
        },
        {
          type  = "line", title = "Requests a minute by service", row = 4, column = 1, width = 4, height = 3
          query = "SELECT rate(count(http.server.request.duration), 1 minute) ${local.http} FACET service.name TIMESERIES"
        },
        {
          type  = "line", title = "5xx % by service", row = 4, column = 5, width = 4, height = 3
          query = "SELECT percentage(count(http.server.request.duration), WHERE http.response.status_code >= 500) ${local.http} FACET service.name TIMESERIES"
        },
        {
          type  = "line", title = "p95 latency by service (s)", row = 4, column = 9, width = 4, height = 3
          query = "SELECT percentile(http.server.request.duration, 95) ${local.http} FACET service.name TIMESERIES"
        },
        {
          type  = "table", title = "Routes", row = 7, column = 1, width = 6, height = 3
          query = "SELECT count(http.server.request.duration) AS 'Requests', filter(count(http.server.request.duration), WHERE http.response.status_code >= 500) AS '5xx', percentile(http.server.request.duration, 95) AS 'p95 (s)' ${local.http} FACET service.name, http.request.method, http.route LIMIT 100"
        },
        {
          type  = "table", title = "Error responses (4xx and 5xx)", row = 7, column = 7, width = 6, height = 3
          query = "SELECT count(http.server.request.duration) ${local.http} AND http.response.status_code >= 400 FACET service.name, http.route, http.response.status_code LIMIT 100"
        },
        {
          type  = "table", title = "Error traces", row = 10, column = 1, width = 8, height = 4
          query = "SELECT trace.id, service.name, name, http.response.status_code, duration.ms ${local.error_spans} LIMIT 100"
        },
        {
          type  = "line", title = "Failed traces by operation", row = 10, column = 9, width = 4, height = 4
          query = "SELECT uniqueCount(trace.id) ${local.error_spans} FACET service.name, name TIMESERIES"
        },
        {
          type  = "line", title = "Events sent and processed a minute", row = 14, column = 1, width = 6, height = 3
          query = "SELECT rate(count(*), 1 minute) FROM Span WHERE service.namespace = 'order-fulfilment' AND name IN ('send order-events', 'process order-events') FACET service.name, name TIMESERIES"
        },
        {
          type  = "line", title = "Event errors %", row = 14, column = 7, width = 6, height = 3
          query = "SELECT percentage(count(*), WHERE otel.status_code = 'ERROR') FROM Span WHERE service.namespace = 'order-fulfilment' AND name IN ('send order-events', 'process order-events') FACET service.name, name TIMESERIES"
        },
      ]
    },
    {
      name = "What changed"
      widgets = [
        {
          type  = "table", title = "Image tag and restarts by workload", row = 1, column = 1, width = 8, height = 4
          query = "SELECT latest(container.image.tag) AS 'Image tag now', uniqueCount(container.image.tag) AS 'Tags in range', max(k8s.container.restarts) AS 'Restarts' FROM Metric WHERE metricName IN ('k8s.container.ready', 'k8s.container.restarts') AND k8s.namespace.name IN ('apps', 'data', 'platform') FACET k8s.namespace.name, ${local.workload} LIMIT 50"
        },
        {
          type = "markdown", title = "How to read this page", row = 1, column = 9, width = 4, height = 4
          text = <<-EOT
            ### Deploys, restarts and replicas

            Each service image is tagged with the commit that built it, so **Image tag now** names the code that runs. **Tags in range** above 1 means a rollout happened in the time picked, and **Image tags per workload** shows when: a bucket reads 2 while old and new pods overlapped.

            **Restarts** counts container restarts since the pod started. The cluster is new every morning, so they reset.
          EOT
        },
        {
          type  = "line", title = "Image tags per workload (2 = a rollout)", row = 5, column = 1, width = 6, height = 3
          query = "SELECT uniqueCount(container.image.tag) FROM Metric WHERE metricName = 'k8s.container.ready' AND k8s.namespace.name = 'apps' FACET k8s.deployment.name, k8s.statefulset.name TIMESERIES"
        },
        {
          type  = "line", title = "Container restarts by workload", row = 5, column = 7, width = 6, height = 3
          query = "SELECT max(k8s.container.restarts) FROM Metric WHERE k8s.namespace.name IN ('apps', 'data', 'platform') FACET ${local.workload} TIMESERIES"
        },
        {
          type  = "line", title = "Available replicas by Deployment", row = 8, column = 1, width = 4, height = 3
          query = "SELECT latest(k8s.deployment.available) FROM Metric WHERE k8s.namespace.name = 'apps' FACET k8s.deployment.name TIMESERIES"
        },
        {
          type  = "line", title = "Unavailable replicas by Deployment", row = 8, column = 5, width = 4, height = 3
          query = "SELECT latest(k8s.deployment.desired) - latest(k8s.deployment.available) FROM Metric WHERE k8s.namespace.name IN ('apps', 'platform') FACET k8s.deployment.name TIMESERIES"
        },
        {
          type  = "line", title = "Nodes reporting", row = 8, column = 9, width = 4, height = 3
          query = "SELECT uniqueCount(k8s.node.name) FROM Metric WHERE metricName = 'k8s.node.cpu.usage' AND k8s.cluster.name = 'aks-v2-platform' TIMESERIES"
        },
      ]
    },
    {
      name = "Saturation"
      widgets = [
        {
          type  = "line", title = "Postgres: orders connections and max_connections", row = 1, column = 1, width = 4, height = 3
          query = "SELECT latest(postgresql.backends) AS 'orders backends', latest(postgresql.connection.max) AS 'max_connections' FROM Metric TIMESERIES"
        },
        {
          type  = "line", title = "Postgres database size (MiB)", row = 1, column = 5, width = 4, height = 3
          query = "SELECT latest(postgresql.db_size) / 1048576 FROM Metric FACET postgresql.database.name TIMESERIES"
        },
        {
          type  = "line", title = "PVC used %", row = 1, column = 9, width = 4, height = 3
          query = "SELECT 100 * (1 - latest(k8s.volume.available) / latest(k8s.volume.capacity)) FROM Metric WHERE k8s.volume.type = 'persistentVolumeClaim' FACET k8s.persistentvolumeclaim.name TIMESERIES"
        },
        {
          type  = "line", title = "Redis memory % of maxmemory", row = 4, column = 1, width = 4, height = 3
          query = "SELECT 100 * latest(redis.memory.used) / latest(redis.maxmemory) FROM Metric TIMESERIES"
        },
        {
          type  = "line", title = "Redis clients", row = 4, column = 5, width = 4, height = 3
          query = "SELECT latest(redis.clients.connected) AS 'Connected', latest(redis.clients.blocked) AS 'Blocked' FROM Metric TIMESERIES"
        },
        {
          type  = "line", title = "Redis evictions a minute", row = 4, column = 9, width = 4, height = 3
          query = "SELECT rate(sum(redis.keys.evicted), 1 minute) FROM Metric TIMESERIES"
        },
        {
          type  = "line", title = "Service Bus messages by queue", row = 7, column = 1, width = 4, height = 3
          query = "SELECT latest(azure_activemessages_average) AS 'Active', latest(azure_deadletteredmessages_average) AS 'Dead-lettered' FROM Metric FACET metadata_EntityName TIMESERIES"
        },
        {
          type  = "line", title = "Service Bus messages in and out a minute", row = 7, column = 5, width = 4, height = 3
          query = "SELECT rate(sum(azure_incomingmessages_total), 1 minute) AS 'In', rate(sum(azure_outgoingmessages_total), 1 minute) AS 'Out' FROM Metric FACET metadata_EntityName TIMESERIES"
        },
        {
          type  = "line", title = "Service Bus server errors and throttling a minute", row = 7, column = 9, width = 4, height = 3
          query = "SELECT rate(sum(azure_servererrors_total), 1 minute) AS 'Server errors', rate(sum(azure_throttledrequests_total), 1 minute) AS 'Throttled' FROM Metric TIMESERIES"
        },
        {
          type  = "line", title = "Pod memory % of limit, busiest pod per workload", row = 10, column = 1, width = 6, height = 3
          query = "SELECT 100 * max(k8s.pod.memory_limit_utilization) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' FACET ${local.workload} TIMESERIES LIMIT 30"
        },
        {
          type  = "line", title = "Pod CPU % of request, busiest pod per workload", row = 10, column = 7, width = 6, height = 3
          query = "SELECT 100 * max(k8s.pod.cpu_request_utilization) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' FACET ${local.workload} TIMESERIES LIMIT 30"
        },
        {
          type  = "line", title = "Node CPU (cores)", row = 13, column = 1, width = 6, height = 3
          query = "SELECT average(k8s.node.cpu.usage) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' FACET k8s.node.name TIMESERIES"
        },
        {
          type  = "line", title = "Node memory % used", row = 13, column = 7, width = 6, height = 3
          query = "SELECT 100 * latest(k8s.node.memory.working_set) / (latest(k8s.node.memory.working_set) + latest(k8s.node.memory.available)) FROM Metric WHERE k8s.cluster.name = 'aks-v2-platform' FACET k8s.node.name TIMESERIES"
        },
      ]
    },
    {
      name = "Telemetry"
      widgets = [
        {
          type  = "line", title = "Telemetry sources reporting (5 when all are)", row = 1, column = 1, width = 6, height = 3
          query = "${local.sources} TIMESERIES"
        },
        {
          type  = "billboard", title = "GB ingested in the last day", row = 1, column = 7, width = 6, height = 3
          query = "SELECT sum(GigabytesIngested) FROM NrConsumption WHERE productLine = 'DataPlatform' FACET usageMetric SINCE 1 day ago"
          # The free tier is monthly, so a day is the useful window whatever
          # the picker says.
          ignore_time_range = true
        },
      ]
    },
  ]
}

resource "newrelic_one_dashboard" "services" {
  name        = "aks-v2-platform services"
  description = "RED by service, what changed, and saturation for Postgres, Redis, Service Bus, workloads and nodes. Built by infra/newrelic."
  permissions = "public_read_only"

  dynamic "page" {
    for_each = local.pages

    content {
      name = page.value.name

      dynamic "widget_markdown" {
        for_each = [for w in page.value.widgets : w if w.type == "markdown"]
        content {
          title  = widget_markdown.value.title
          row    = widget_markdown.value.row
          column = widget_markdown.value.column
          width  = widget_markdown.value.width
          height = widget_markdown.value.height
          text   = widget_markdown.value.text
        }
      }

      dynamic "widget_table" {
        for_each = [for w in page.value.widgets : w if w.type == "table"]
        content {
          title  = widget_table.value.title
          row    = widget_table.value.row
          column = widget_table.value.column
          width  = widget_table.value.width
          height = widget_table.value.height
          nrql_query {
            query = widget_table.value.query
          }
        }
      }

      dynamic "widget_line" {
        for_each = [for w in page.value.widgets : w if w.type == "line"]
        content {
          title  = widget_line.value.title
          row    = widget_line.value.row
          column = widget_line.value.column
          width  = widget_line.value.width
          height = widget_line.value.height
          nrql_query {
            query = widget_line.value.query
          }
        }
      }

      dynamic "widget_billboard" {
        for_each = [for w in page.value.widgets : w if w.type == "billboard"]
        content {
          title             = widget_billboard.value.title
          row               = widget_billboard.value.row
          column            = widget_billboard.value.column
          width             = widget_billboard.value.width
          height            = widget_billboard.value.height
          ignore_time_range = widget_billboard.value.ignore_time_range
          nrql_query {
            query = widget_billboard.value.query
          }
        }
      }
    }
  }
}
