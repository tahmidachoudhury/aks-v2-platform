variable "account_id" {
  description = "The personal New Relic account's ID (O1). Set in terraform.tfvars, which is gitignored."
  type        = number
}

variable "alert_email" {
  description = "Where alerts go: Tahmid's personal address (O7). Set in terraform.tfvars, which is gitignored, so it stays out of Git."
  type        = string
  sensitive   = true

  validation {
    condition     = can(regex("^[^@[:space:]]+@[^@[:space:]]+\\.[^@[:space:]]+$", var.alert_email))
    error_message = "alert_email must be an email address."
  }
}
