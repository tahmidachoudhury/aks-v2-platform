# The alerts (P11-03, #109): one policy, five NRQL conditions, and an email
# workflow for every issue the policy opens. Thresholds, windows and why the
# cluster's nightly teardown never fires one: README.md.

# One issue per condition and facet, so an error spike in two services is two
# issues, each closing on its own.
resource "newrelic_alert_policy" "platform" {
  name                = "aks-v2-platform"
  incident_preference = "PER_CONDITION_AND_TARGET"
}

locals {
  runbook = "https://github.com/tahmidachoudhury/aks-v2-platform/blob/main/infra/newrelic/README.md"

  # Every condition evaluates one-minute windows as data arrives, and closes
  # its open issues once its signal has been gone for 15 minutes. None opens
  # an issue on a lost signal, since the cluster is gone every night and the
  # services can sit idle. The telemetry condition covers a source that
  # stops while the rest still report.
  conditions = {
    error_rate = {
      name        = "Service error rate above 5%"
      description = "More than 5% of a service's requests returned 5xx for 5 minutes. Open the dashboard's Services page, then the error traces."
      anchor      = "service-error-rate"
      query       = "SELECT percentage(count(http.server.request.duration), WHERE http.response.status_code >= 500) ${local.http} FACET service.name"
      operator    = "above"
      threshold   = 5
      duration    = 300
      occurrences = "all"
      window      = 60
    }
    latency_p95 = {
      name        = "Service p95 latency above 1 s"
      description = "A service's 95th percentile response time stayed above 1 second for 10 minutes. Open the dashboard's Services page, Routes table."
      anchor      = "service-p95-latency"
      query       = "SELECT percentile(http.server.request.duration, 95) ${local.http} FACET service.name"
      operator    = "above"
      threshold   = 1
      duration    = 600
      occurrences = "all"
      window      = 60
    }
    dead_letters = {
      name        = "Service Bus dead-letter queue not empty"
      description = "A queue has dead-lettered messages. Follow the dead-letter runbook in infra/modules/servicebus/README.md."
      anchor      = "dead-lettered-messages"
      query       = "SELECT max(azure_deadletteredmessages_average) FROM Metric WHERE metadata_EntityName != '-NamespaceOnlyMetric-' FACET metadata_EntityName"
      operator    = "above"
      threshold   = 0
      duration    = 300
      occurrences = "at_least_once"
      window      = 60
    }
    pvc_fill = {
      name        = "PVC above 80% full"
      description = "The Postgres or Redis disk has been more than 80% full for 15 minutes. See PVC fill in infra/newrelic/README.md."
      anchor      = "pvc-fill"
      query       = "SELECT 100 * (1 - min(k8s.volume.available) / max(k8s.volume.capacity)) FROM Metric WHERE k8s.volume.type = 'persistentVolumeClaim' FACET k8s.persistentvolumeclaim.name"
      operator    = "above"
      threshold   = 80
      duration    = 900
      occurrences = "all"
      window      = 60
    }
    # Five-minute windows, so a source that reports late or skips a minute,
    # such as Azure Monitor, doesn't count as missing.
    telemetry_sources = {
      name        = "A telemetry source stopped reporting"
      description = "Fewer than the five metric sources the collector sends have reported for 30 minutes, while the others still do. Check the collector's logs."
      anchor      = "telemetry-source-missing"
      query       = local.sources
      operator    = "below"
      threshold   = 5
      duration    = 1800
      occurrences = "all"
      window      = 300
    }
  }
}

resource "newrelic_nrql_alert_condition" "platform" {
  for_each = local.conditions

  policy_id   = newrelic_alert_policy.platform.id
  type        = "static"
  name        = each.value.name
  description = each.value.description
  runbook_url = "${local.runbook}#${each.value.anchor}"
  enabled     = true

  nrql {
    query = each.value.query
  }

  critical {
    operator              = each.value.operator
    threshold             = each.value.threshold
    threshold_duration    = each.value.duration
    threshold_occurrences = each.value.occurrences
  }

  aggregation_method = "event_flow"
  aggregation_window = each.value.window
  aggregation_delay  = 120
  fill_option        = "none"

  expiration_duration            = 900
  open_violation_on_expiration   = false
  close_violations_on_expiration = true

  violation_time_limit_seconds = 86400
}

# Email, the channel the card names. The address is only in terraform.tfvars
# and in state.
resource "newrelic_notification_destination" "email" {
  name = "aks-v2-platform email"
  type = "EMAIL"

  property {
    key   = "email"
    value = var.alert_email
  }
}

resource "newrelic_notification_channel" "email" {
  name           = "aks-v2-platform email"
  type           = "EMAIL"
  product        = "IINT"
  destination_id = newrelic_notification_destination.email.id

  property {
    key   = "subject"
    value = "{{ issueTitle }}"
  }
}

# Every issue from the policy goes to the email channel, when it opens and
# when it closes.
resource "newrelic_workflow" "email" {
  name                  = "aks-v2-platform to email"
  muting_rules_handling = "NOTIFY_ALL_ISSUES"

  issues_filter {
    name = "aks-v2-platform policy"
    type = "FILTER"

    predicate {
      attribute = "labels.policyIds"
      operator  = "EXACTLY_MATCHES"
      values    = [newrelic_alert_policy.platform.id]
    }
  }

  destination {
    channel_id            = newrelic_notification_channel.email.id
    notification_triggers = ["ACTIVATED", "CLOSED"]
  }
}
