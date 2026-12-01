# tflint config for every root, used by .github/workflows/infra.yml. From the
# repo root:
#   tflint --chdir=infra/<root> --config="$PWD/infra/.tflint.hcl"
# The workflow installs the ruleset itself. Bump its version here and
# TFLINT_AZURERM_VERSION in the workflow together.

config {
  # Lint the local modules each root calls, through the root.
  call_module_type = "local"
}

plugin "terraform" {
  enabled = true
  preset  = "recommended"
}

plugin "azurerm" {
  enabled = true
  version = "0.33.0"
  source  = "github.com/terraform-linters/tflint-ruleset-azurerm"
}

# The ruleset's list of VM sizes lags Azure, and rejects Standard_D2nls_v6,
# which the system pool runs on. Check a new size with az vm list-skus.
rule "azurerm_kubernetes_cluster_default_node_pool_invalid_vm_size" {
  enabled = false
}
