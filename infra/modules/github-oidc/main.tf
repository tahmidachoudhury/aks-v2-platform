# Three user-assigned identities that GitHub Actions signs in as with OIDC.
# No client secret exists for any of them. See README.md.

data "azurerm_client_config" "current" {}

locals {
  subscription_scope = "/subscriptions/${data.azurerm_client_config.current.subscription_id}"

  # GitHub's token issuer and the audience Entra ID expects for it.
  issuer   = "https://token.actions.githubusercontent.com"
  audience = ["api://AzureADTokenExchange"]
  subject  = "repo:${var.github_repository}"
}

# The identities sit in their own group, outside every scope CI can write
# to, so CI can't add a federated credential to them. A recreated identity
# gets a new client ID and breaks the GitHub variables, hence prevent_destroy.

resource "azurerm_user_assigned_identity" "infra" {
  name                = "id-gh-infra"
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags

  lifecycle {
    prevent_destroy = true
  }
}

resource "azurerm_user_assigned_identity" "infra_plan" {
  name                = "id-gh-infra-plan"
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags

  lifecycle {
    prevent_destroy = true
  }
}

resource "azurerm_user_assigned_identity" "app" {
  name                = "id-gh-app"
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags

  lifecycle {
    prevent_destroy = true
  }
}

# Federated credentials.

# Environment subjects only, so every job that signs in as the infra
# identity waits for the environment's reviewers. Azure rejects concurrent
# credential writes on one identity: see README.md before adding a second
# environment.
resource "azurerm_federated_identity_credential" "infra_environment" {
  for_each = toset(var.infra_environments)

  name                      = "github-env-${each.value}"
  user_assigned_identity_id = azurerm_user_assigned_identity.infra.id
  issuer                    = local.issuer
  audience                  = local.audience
  subject                   = "${local.subject}:environment:${each.value}"
}

resource "azurerm_federated_identity_credential" "infra_plan_pull_request" {
  name                      = "github-pull-request"
  user_assigned_identity_id = azurerm_user_assigned_identity.infra_plan.id
  issuer                    = local.issuer
  audience                  = local.audience
  subject                   = "${local.subject}:pull_request"
}

resource "azurerm_federated_identity_credential" "app_main" {
  name                      = "github-main"
  user_assigned_identity_id = azurerm_user_assigned_identity.app.id
  issuer                    = local.issuer
  audience                  = local.audience
  subject                   = "${local.subject}:ref:refs/heads/main"
}

# Infra identity: builds and changes resources in the listed resource groups.

resource "azurerm_role_assignment" "infra_contributor" {
  for_each = var.infra_resource_group_ids

  scope                = each.value
  role_definition_name = "Contributor"
  principal_id         = azurerm_user_assigned_identity.infra.principal_id
  principal_type       = "ServicePrincipal"
}

# The role GUIDs the ABAC condition below allows. Looked up by name so the
# list reads as role names.
data "azurerm_role_definition" "assignable" {
  for_each = toset(var.infra_assignable_roles)

  name  = each.value
  scope = local.subscription_scope
}

locals {
  # GuidEquals wants the bare GUID. Looked up by name, azurerm 5.x returns
  # role_definition_id as that GUID (4.x gave the full resource ID).
  # basename takes either, so this holds if a lookup returns the full ID.
  assignable_role_guids = join(", ", sort([
    for r in data.azurerm_role_definition.assignable : basename(r.role_definition_id)
  ]))

  operator_guids = join(", ", sort(var.operator_object_ids))

  # Who an assignment may name: any service principal (managed identities,
  # the cluster and kubelet identities), or one of the operators by object
  # ID. No other user or group. Request is the assignment being written,
  # Resource the one being deleted.
  principal_rule = {
    for side in ["Request", "Resource"] : side => trimspace(<<-EOT
      (
       @${side}[Microsoft.Authorization/roleAssignments:PrincipalType] ForAnyOfAnyValues:StringEqualsIgnoreCase {'ServicePrincipal'}
       OR
       @${side}[Microsoft.Authorization/roleAssignments:PrincipalId] ForAnyOfAnyValues:GuidEquals {${local.operator_guids}}
      )
    EOT
    )
  }
}

# Role Based Access Control Administrator, limited by an ABAC condition.
# It may only write or delete assignments of the listed roles, to service
# principals or the operators. Without the condition it could grant Owner
# to anyone, itself included.
resource "azurerm_role_assignment" "infra_rbac_admin" {
  for_each = var.infra_resource_group_ids

  scope                = each.value
  role_definition_name = "Role Based Access Control Administrator"
  principal_id         = azurerm_user_assigned_identity.infra.principal_id
  principal_type       = "ServicePrincipal"

  condition_version = "2.0"
  condition         = <<-EOT
    (
     (
      !(ActionMatches{'Microsoft.Authorization/roleAssignments/write'})
     )
     OR
     (
      @Request[Microsoft.Authorization/roleAssignments:RoleDefinitionId] ForAnyOfAnyValues:GuidEquals {${local.assignable_role_guids}}
      AND
      ${local.principal_rule["Request"]}
     )
    )
    AND
    (
     (
      !(ActionMatches{'Microsoft.Authorization/roleAssignments/delete'})
     )
     OR
     (
      @Resource[Microsoft.Authorization/roleAssignments:RoleDefinitionId] ForAnyOfAnyValues:GuidEquals {${local.assignable_role_guids}}
      AND
      ${local.principal_rule["Resource"]}
     )
    )
  EOT
}

# Owner on the subscription doesn't grant blob data access. The backend
# reads, writes and leases state blobs as the caller.
resource "azurerm_role_assignment" "infra_state" {
  scope                = var.state_storage_account_id
  role_definition_name = "Storage Blob Data Contributor"
  principal_id         = azurerm_user_assigned_identity.infra.principal_id
  principal_type       = "ServicePrincipal"
}

# Plans read resources outside the listed groups, such as the public IPs in
# the node resource group AKS creates each morning.
resource "azurerm_role_assignment" "infra_reader" {
  scope                = local.subscription_scope
  role_definition_name = "Reader"
  principal_id         = azurerm_user_assigned_identity.infra.principal_id
  principal_type       = "ServicePrincipal"
}

# Plan identity: reads resource settings and state, nothing else. No Key
# Vault data role, so a pull request can't read app secrets. Its plans run
# with -lock=false and -refresh=false: see README.md.

resource "azurerm_role_assignment" "infra_plan_reader" {
  scope                = local.subscription_scope
  role_definition_name = "Reader"
  principal_id         = azurerm_user_assigned_identity.infra_plan.principal_id
  principal_type       = "ServicePrincipal"
}

resource "azurerm_role_assignment" "infra_plan_state" {
  scope                = var.state_storage_account_id
  role_definition_name = "Storage Blob Data Reader"
  principal_id         = azurerm_user_assigned_identity.infra_plan.principal_id
  principal_type       = "ServicePrincipal"
}

# App identity: pushes images and nothing else.
resource "azurerm_role_assignment" "app_acr_push" {
  scope                = var.acr_id
  role_definition_name = "AcrPush"
  principal_id         = azurerm_user_assigned_identity.app.principal_id
  principal_type       = "ServicePrincipal"
}
