# One JSON document read and written whole each week: no query to serve, no concurrent writer.
# tflint-ignore: azurerm_resources_missing_prevent_destroy
resource "azurerm_storage_account" "state" {
  # No `prevent_destroy`: a lost state document costs one week's deltas, not correctness.
  # checkov:skip=CKV_AZURE_206: LRS on purpose. Geo-redundancy for a file that any
  #   subsequent run reconstructs is paying a monthly premium to protect one
  #   week of "is this finding new".
  # checkov:skip=CKV_AZURE_59: public network access stays enabled, for the same
  #   reason as the Key Vault — a scale-to-zero job on a Consumption-only shared
  #   environment has neither a VNet to peer nor a static egress IP to allow.
  # checkov:skip=CKV_AZURE_33: no queues are used, so queue logging has nothing
  #   to log.
  # checkov:skip=CKV2_AZURE_1: platform-managed keys. A CMK needs a second Key
  #   Vault key, rotation, and a managed identity grant on it, to protect one
  #   file of finding ids that are themselves hashes of public repository names.
  # checkov:skip=CKV2_AZURE_33: no private endpoint, as above.
  # checkov:skip=CKV2_AZURE_47: public access as above.
  name                = local.names.storage_account
  resource_group_name = data.azurerm_resource_group.this.name
  location            = data.azurerm_resource_group.this.location

  account_tier             = "Standard"
  account_kind             = "StorageV2"
  account_replication_type = "LRS"

  min_tls_version                 = "TLS1_2"
  https_traffic_only_enabled      = true
  allow_nested_items_to_be_public = false
  public_network_access           = "Enabled"

  # Entra ID only: no key or SAS to leak. `az storage blob` needs `--auth-mode login`.
  shared_access_key_enabled = false

  blob_properties {
    # So a state document corrupted by a bad deploy can be read back rather than reconstructed.
    versioning_enabled = true

    delete_retention_policy {
      days = 30
    }
    container_delete_retention_policy {
      days = 30
    }
  }

  tags = local.tags
}

# tflint-ignore: azurerm_resources_missing_prevent_destroy
resource "azurerm_storage_container" "state" {
  # checkov:skip=CKV2_AZURE_21: no blob read logging. It would land in the shared
  #   Log Analytics workspace, whose `daily_quota_gb = 0.15` is split across every
  #   project on the platform — spent on recording that a weekly job read one file
  #   it already logs reading.
  name                  = "state"
  storage_account_id    = azurerm_storage_account.state.id
  container_access_type = "private"
}

# Built by hand: the container's `id` is the data-plane URL, which a role assignment rejects.
resource "azurerm_role_assignment" "identity_state_contributor" {
  scope                = local.state_container_scope
  role_definition_name = "Storage Blob Data Contributor"
  principal_id         = azurerm_user_assigned_identity.this.principal_id
  # Without it the provider looks the principal up, which fails on an identity created moments ago.
  principal_type = "ServicePrincipal"
}

# For `repoagent suppress`, run locally. Not "whoever applies": that would move the grant to the
# pipeline identity on every run.
resource "azurerm_role_assignment" "deployer_state_contributor" {
  for_each = toset(var.key_vault_administrator_object_ids)

  scope                = local.state_container_scope
  role_definition_name = "Storage Blob Data Contributor"
  principal_id         = each.value
}
