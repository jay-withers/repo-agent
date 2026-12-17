variable "project_name" {
  description = "Project name included in every resource name. aws-landingzone's deploy role is scoped to it."
  type        = string
  default     = "repoagent"

  validation {
    condition     = can(regex("^[a-z][a-z0-9]{1,14}$", var.project_name))
    error_message = "project_name must be 2-15 lowercase alphanumeric characters, starting with a letter."
  }
}

variable "region" {
  description = "AWS region."
  type        = string
  default     = "eu-west-2"
}

variable "tags" {
  description = "Tags applied to all resources, merged with (and taking precedence over) the default tags (`environment`, `managed-by`)."
  type        = map(string)
  default     = {}
}

variable "scan_schedule" {
  description = "When the scan runs, as an EventBridge Scheduler expression in UTC. Sunday evening, so the digest is waiting on Monday morning but is measured after a full week of Renovate runs. `BacklogMinAgeDays` and `BlockedPRDays` are coupled to it."
  type        = string
  default     = "cron(0 18 ? * SUN *)"
}
