terraform {
  required_version = ">= 1.8.0"

  required_providers {
    newrelic = {
      source  = "newrelic/newrelic"
      version = "~> 3.102"
    }
  }
}
