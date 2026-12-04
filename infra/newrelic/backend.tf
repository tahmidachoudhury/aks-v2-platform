# Partial config. The shared settings come from infra/backend.hcl:
#   tofu init -backend-config=../backend.hcl
# The state holds the alert email, so it stays in the private state account
# with the others.
terraform {
  backend "azurerm" {
    key = "newrelic.tfstate"
  }
}
