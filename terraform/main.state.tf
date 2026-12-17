# First-seen dates and suppressions, which nothing reconstructs.
resource "aws_dynamodb_table" "state" {
  # checkov:skip=CKV_AWS_28: one item, rewritten weekly; `make state` prints a copy.
  # checkov:skip=CKV_AWS_119: a customer-managed key costs $1 a month.
  # checkov:skip=CKV2_AWS_16: on-demand needs no autoscaling.
  name                        = "${local.name}-state"
  billing_mode                = "PAY_PER_REQUEST"
  hash_key                    = "id"
  deletion_protection_enabled = true

  attribute {
    name = "id"
    type = "S"
  }

  lifecycle {
    prevent_destroy = true
  }
}
