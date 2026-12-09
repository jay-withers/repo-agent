# The resource group is github-repos'; dropped from this state without touching Azure.
removed {
  from = azurerm_resource_group.this

  lifecycle {
    destroy = false
  }
}
