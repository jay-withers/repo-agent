resource "aws_iam_role" "function" {
  name                 = "${local.name}-function"
  assume_role_policy   = data.aws_iam_policy_document.function_trust.json
  permissions_boundary = local.permissions_boundary
}

resource "aws_iam_role_policy" "function" {
  name   = "runtime"
  role   = aws_iam_role.function.id
  policy = data.aws_iam_policy_document.function.json
}

resource "aws_iam_role" "schedule" {
  name                 = "${local.name}-schedule"
  assume_role_policy   = data.aws_iam_policy_document.schedule_trust.json
  permissions_boundary = local.permissions_boundary
}

resource "aws_iam_role_policy" "schedule" {
  name   = "invoke"
  role   = aws_iam_role.schedule.id
  policy = data.aws_iam_policy_document.schedule.json
}
