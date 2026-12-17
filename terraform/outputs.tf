output "function_name" {
  description = "The scan function."
  value       = aws_lambda_function.scan.function_name
}

output "state_table" {
  description = "DynamoDB table holding what the scan remembers between runs."
  value       = aws_dynamodb_table.state.name
}

output "parameter_prefix" {
  description = "Parameter Store path the secrets are read from."
  value       = local.parameter_prefix
}
