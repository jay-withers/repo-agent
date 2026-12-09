locals {
  # Built by hand: the container's `id` is the data-plane URL, which a role assignment rejects.
  state_container_scope = "${azurerm_storage_account.state.id}/blobServices/default/containers/${azurerm_storage_container.state.name}"

  # A placeholder that exits 0: run `make deploy` after any apply that creates or replaces
  # the job, or runs "succeed" doing nothing. `latest` is safe: it is used only at create.
  image = "ghcr.io/jay-withers/dev-containers/placeholder:latest"

  container_cpu    = 0.25
  container_memory = "0.5Gi"

  # Secrets come from Key Vault at runtime: an env var shows in `az containerapp job show` and state.
  common_env = {
    AZURE_CLIENT_ID = azurerm_user_assigned_identity.this.client_id
    KEY_VAULT_URI   = azurerm_key_vault.this.vault_uri
    ENVIRONMENT     = var.environment
    # IMAGE_TAG is set by `make deploy`: the placeholder has no release tag.
    STATE_CONTAINER_URL = "${azurerm_storage_account.state.primary_blob_endpoint}${azurerm_storage_container.state.name}"
  }
}
