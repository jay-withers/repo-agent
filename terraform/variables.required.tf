variable "environment" {
  description = "Deployment environment. Drives resource naming."
  type        = string

  validation {
    condition     = contains(["dev", "stg", "prd"], var.environment)
    error_message = "environment must be one of: dev, stg, prd."
  }
}

variable "alert_email_address" {
  description = "Where a failed run is emailed. From TF_VAR_alert_email_address (a GitHub environment variable in CI), never a committed tfvars: this repository is public."
  type        = string
  sensitive   = true
}
