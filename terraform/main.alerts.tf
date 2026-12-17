resource "aws_sns_topic" "failures" {
  # checkov:skip=CKV_AWS_26: a customer-managed key costs $1 a month, and the message is only a failed run's error.
  name = "${local.name}-failures"
}

# AWS emails a link that must be clicked before anything is delivered.
resource "aws_sns_topic_subscription" "email" {
  topic_arn = aws_sns_topic.failures.arn
  protocol  = "email"
  endpoint  = var.alert_email_address
}
