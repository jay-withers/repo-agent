locals {
  # Written out to match the archived Azure/naming module's names byte for byte.
  name_suffix = "${var.project_name}-${var.environment}"

  names = {
    key_vault              = substr("kv-${local.name_suffix}", 0, 24)
    resource_group         = substr("rg-${local.name_suffix}", 0, 90)
    storage_account        = substr("st${var.project_name}${var.environment}", 0, 24)
    user_assigned_identity = substr("uai-${local.name_suffix}", 0, 128)

    # The job-failure alert expects caj-<project>-<env>-<workload>. Names over 32 are cut silently.
    container_app_job_scan = substr("caj-${local.name_suffix}-scan", 0, 32)
  }
}
