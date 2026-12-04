output "dashboard_url" {
  description = "The service dashboard in New Relic."
  value       = newrelic_one_dashboard.services.permalink
}

output "alert_policy_id" {
  description = "The alert policy's ID, for the workflow's filter and the New Relic UI."
  value       = newrelic_alert_policy.platform.id
}
