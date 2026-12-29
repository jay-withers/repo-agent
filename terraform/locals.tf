locals {
  default_tags = {
    environment = var.environment
    managed-by  = "terraform"
  }

  # var.tags takes precedence on conflicts.
  tags = merge(local.default_tags, var.tags)

  account_id = data.aws_caller_identity.current.account_id

  # The Makefile and aws-landingzone's deploy role both rely on this name.
  name = "${var.project_name}-${var.environment}"

  parameter_prefix = "/${local.name}"

  # aws-landingzone's boundary allows only the gpt-oss models.
  triage_model = "openai.gpt-oss-120b-1:0"

  # aws-landingzone lets the pipeline create a role only with this boundary on it.
  permissions_boundary = "arn:aws:iam::${local.account_id}:policy/${var.project_name}-boundary"
}
