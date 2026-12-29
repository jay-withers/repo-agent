resource "aws_cloudwatch_log_group" "scan" {
  # checkov:skip=CKV_AWS_158: a customer-managed key costs $1 a month, and the logs hold no secrets.
  # checkov:skip=CKV_AWS_338: a month covers the last four scans.
  name              = "/aws/lambda/${local.name}"
  retention_in_days = 30
}

resource "aws_lambda_function" "scan" {
  # checkov:skip=CKV_AWS_50: no tracing for one weekly run.
  # checkov:skip=CKV_AWS_115: a new account's concurrency quota is too low to reserve any.
  # checkov:skip=CKV_AWS_116: failures go to the on-failure destination below.
  # checkov:skip=CKV_AWS_117: it only calls public APIs, and a VPC would need a paid NAT gateway.
  # checkov:skip=CKV_AWS_173: no secrets in the environment.
  # checkov:skip=CKV_AWS_272: the zip is this repo's own release asset.
  function_name = local.name
  description   = "Scans every jay-withers repository and emails the weekly digest"
  role          = aws_iam_role.function.arn

  runtime       = "provided.al2023"
  handler       = "bootstrap"
  architectures = ["arm64"]
  memory_size   = 512
  timeout       = 900

  # Exits 1 until the first `make deploy`.
  filename = "${path.module}/placeholder.zip"

  environment {
    variables = {
      ENVIRONMENT          = var.environment
      SSM_PARAMETER_PREFIX = local.parameter_prefix
      STATE_TABLE          = aws_dynamodb_table.state.name
      TRIAGE_MODEL         = local.triage_model
    }
  }

  lifecycle {
    # `make deploy` owns the code.
    ignore_changes = [filename, source_code_hash]
  }

  depends_on = [aws_cloudwatch_log_group.scan, aws_iam_role_policy.function]
}

resource "aws_lambda_function_event_invoke_config" "scan" {
  function_name = aws_lambda_function.scan.function_name
  # A retry after the email was sent would send it twice.
  maximum_retry_attempts = 0

  destination_config {
    on_failure {
      destination = aws_sns_topic.failures.arn
    }
  }
}

resource "aws_scheduler_schedule" "scan" {
  # checkov:skip=CKV_AWS_297: a customer-managed key costs $1 a month, and the payload is not secret.
  name                         = local.name
  description                  = "Weekly scan"
  schedule_expression          = var.scan_schedule
  schedule_expression_timezone = "UTC"

  flexible_time_window {
    mode = "OFF"
  }

  target {
    arn      = aws_lambda_function.scan.arn
    role_arn = aws_iam_role.schedule.arn
    input    = jsonencode({ command = "scan" })

    # As above: an invoke that timed out may still have run.
    retry_policy {
      maximum_retry_attempts = 0
    }
  }
}
