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

# The function's own failures go to the topic directly; this is a schedule that couldn't start it.
resource "aws_cloudwatch_metric_alarm" "schedule" {
  alarm_name          = "${local.name}-schedule"
  alarm_description   = "The weekly schedule could not start the scan. Run `make start` once it is fixed."
  namespace           = "AWS/Scheduler"
  metric_name         = "TargetErrorCount"
  dimensions          = { ScheduleGroup = "default" }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 0
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.failures.arn]
}
