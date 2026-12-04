# The personal New Relic account in the EU region (O1). The provider reads
# the User API key from NEW_RELIC_API_KEY, so it is never in a file here or
# in state. See README.md for how to set it.
provider "newrelic" {
  account_id = var.account_id
  region     = "EU"
}
