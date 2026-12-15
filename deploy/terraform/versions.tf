terraform {
  required_version = ">= 1.10"
  required_providers {
    aws    = { source = "hashicorp/aws", version = "~> 6.75" }
    random = { source = "hashicorp/random", version = "~> 3.9" }
    tls    = { source = "hashicorp/tls", version = "~> 4.4" }
  }
  # The state holds secrets, so keep it in a private, encrypted bucket:
  # terraform init -backend-config=bucket=<your-bucket> -backend-config=region=<region>
  backend "s3" {
    key          = "goshop/terraform.tfstate"
    encrypt      = true
    use_lockfile = true
  }
}

provider "aws" {
  region = var.region
  default_tags { tags = { Project = "goshop" } }
}
