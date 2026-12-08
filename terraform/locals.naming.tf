locals {
  # Resource names, written out rather than taken from the archived
  # Azure/naming/azurerm registry module. Each is that module's formula
  # (0.4.4, no prefix): `<abbreviation>-<project>-<environment>`, or
  # `st<project><environment>` for the storage account, which allows no
  # dashes, cut to the resource's length limit, so every name is
  # byte-identical to the one the module gave. Both parts are validated
  # non-empty and lowercase, so nothing needs the module's `compact` or
  # `lower`. Nothing used the module's random `name_unique`.
  name_suffix = "${var.project_name}-${var.environment}"

  names = {
    key_vault              = substr("kv-${local.name_suffix}", 0, 24)
    resource_group         = substr("rg-${local.name_suffix}", 0, 90)
    storage_account        = substr("st${var.project_name}${var.environment}", 0, 24)
    user_assigned_identity = substr("uai-${local.name_suffix}", 0, 128)

    # The job's name carries its workload, caj-<project>-<env>-scan, matching
    # the convention the platform's job-failure alert expects. Container app
    # job names allow 32 characters and are cut silently, not refused.
    container_app_job_scan = substr("caj-${local.name_suffix}-scan", 0, 32)
  }
}
