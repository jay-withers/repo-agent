resource "azurerm_container_app_job" "scan" {
  name                         = local.names.container_app_job_scan
  container_app_environment_id = data.azurerm_container_app_environment.platform.id
  resource_group_name          = data.azurerm_resource_group.this.name

  # Stated so a plan doesn't propose clearing the "Consumption" profile Azure reports back.
  workload_profile_name = "Consumption"
  # Jobs require a location explicitly; it must match the environment's region.
  location = data.azurerm_resource_group.this.location

  # Loose rather than considered: it only stops a hung connection billing until someone notices.
  replica_timeout_in_seconds = 900
  # The scan is idempotent, so one retry is safe; a second failure is worth hearing about.
  replica_retry_limit = 1

  identity {
    type         = "UserAssigned"
    identity_ids = [azurerm_user_assigned_identity.this.id]
  }

  # Sunday evening, UTC: Renovate's Monday-morning burst would count a healthy queue as a backlog,
  # and DeepSeek bills weekends off-peak.
  schedule_trigger_config {
    cron_expression          = var.scan_cron_expression
    parallelism              = 1
    replica_completion_count = 1
  }

  template {
    container {
      name   = "scan"
      image  = local.image
      cpu    = local.container_cpu
      memory = local.container_memory

      # No `command`: the image's ENTRYPOINT is the single source of truth, and a stale ignored
      # `command` once took market-agent down. `args` is not ignored: a bad subcommand fails loudly.
      args = ["scan"]

      dynamic "env" {
        for_each = local.common_env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }

  tags = local.tags

  # `make deploy` owns the image and env. The whole env map is ignored, since indexing a dynamic
  # block by position would shift silently; a common_env change needs a `make deploy` to land.
  lifecycle {
    ignore_changes = [
      template[0].container[0].image,
      template[0].container[0].env,
    ]
  }
}
