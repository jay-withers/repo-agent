# terraform

<!-- BEGIN_TF_DOCS -->
## Requirements

| Name | Version |
| ---- | ------- |
| <a name="requirement_terraform"></a> [terraform](#requirement\_terraform) | >= 1.11 |
| <a name="requirement_aws"></a> [aws](#requirement\_aws) | 6.74.0 |

## Providers

| Name | Version |
| ---- | ------- |
| <a name="provider_aws"></a> [aws](#provider\_aws) | 6.74.0 |

## Modules

No modules.

## Resources

| Name | Type |
| ---- | ---- |
| [aws_cloudwatch_log_group.scan](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/cloudwatch_log_group) | resource |
| [aws_cloudwatch_metric_alarm.schedule](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/cloudwatch_metric_alarm) | resource |
| [aws_dynamodb_table.state](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/dynamodb_table) | resource |
| [aws_iam_role.function](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/iam_role) | resource |
| [aws_iam_role.schedule](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/iam_role) | resource |
| [aws_iam_role_policy.function](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/iam_role_policy) | resource |
| [aws_iam_role_policy.schedule](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/iam_role_policy) | resource |
| [aws_lambda_function.scan](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/lambda_function) | resource |
| [aws_lambda_function_event_invoke_config.scan](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/lambda_function_event_invoke_config) | resource |
| [aws_scheduler_schedule.scan](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/scheduler_schedule) | resource |
| [aws_sns_topic.failures](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/sns_topic) | resource |
| [aws_sns_topic_subscription.email](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/resources/sns_topic_subscription) | resource |
| [aws_caller_identity.current](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/data-sources/caller_identity) | data source |
| [aws_iam_policy_document.function](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/data-sources/iam_policy_document) | data source |
| [aws_iam_policy_document.function_trust](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/data-sources/iam_policy_document) | data source |
| [aws_iam_policy_document.schedule](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/data-sources/iam_policy_document) | data source |
| [aws_iam_policy_document.schedule_trust](https://registry.terraform.io/providers/hashicorp/aws/6.74.0/docs/data-sources/iam_policy_document) | data source |

## Inputs

| Name | Description | Type | Default | Required |
| ---- | ----------- | ---- | ------- | :------: |
| <a name="input_alert_email_address"></a> [alert\_email\_address](#input\_alert\_email\_address) | Where a failed run is emailed. From TF\_VAR\_alert\_email\_address (a GitHub environment variable in CI), never a committed tfvars: this repository is public. | `string` | n/a | yes |
| <a name="input_environment"></a> [environment](#input\_environment) | Deployment environment. Drives resource naming. | `string` | n/a | yes |
| <a name="input_project_name"></a> [project\_name](#input\_project\_name) | Project name included in every resource name. aws-landingzone's deploy role is scoped to it. | `string` | `"repoagent"` | no |
| <a name="input_region"></a> [region](#input\_region) | AWS region. | `string` | `"eu-west-2"` | no |
| <a name="input_scan_schedule"></a> [scan\_schedule](#input\_scan\_schedule) | When the scan runs, as an EventBridge Scheduler expression in UTC. Sunday evening, so the digest is waiting on Monday morning but is measured after a full week of Renovate runs. `BacklogMinAgeDays` and `BlockedPRDays` are coupled to it. | `string` | `"cron(0 18 ? * SUN *)"` | no |
| <a name="input_tags"></a> [tags](#input\_tags) | Tags applied to all resources, merged with (and taking precedence over) the default tags (`environment`, `managed-by`). | `map(string)` | `{}` | no |

## Outputs

| Name | Description |
| ---- | ----------- |
| <a name="output_function_name"></a> [function\_name](#output\_function\_name) | The scan function. |
| <a name="output_parameter_prefix"></a> [parameter\_prefix](#output\_parameter\_prefix) | Parameter Store path the secrets are read from. |
| <a name="output_state_table"></a> [state\_table](#output\_state\_table) | DynamoDB table holding what the scan remembers between runs. |
<!-- END_TF_DOCS -->
