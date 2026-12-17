terraform {
  required_version = ">= 1.11"

  # Partial: anything not touching state must init with -backend=false, or this prompts.
  backend "s3" {}

  required_providers {
    aws = {
      source = "hashicorp/aws"
      # Exact, from before HashiCorp's breach on 2026-12-05: factory's docs/delivery.md.
      version = "6.74.0"
    }
  }
}

provider "aws" {
  region = var.region

  default_tags {
    tags = local.tags
  }
}
