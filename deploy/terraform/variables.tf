variable "region" {
  type    = string
  default = "ap-southeast-1"
}

variable "github_repository" {
  type        = string
  description = "owner/name of the repository that may deploy"
  default     = "quangnhut/goshop"
}

variable "create_github_oidc_provider" {
  type        = bool
  description = "Set to false if the AWS account already trusts GitHub Actions"
  default     = true
}

variable "admin_email" {
  type        = string
  description = "Login of the first GoShop administrator; also receives budget alerts"
}

variable "monthly_budget_usd" {
  type    = number
  default = 60
}

variable "instance_type" {
  type    = string
  default = "t3.medium"
}

variable "db_instance_class" {
  type    = string
  default = "db.t4g.micro"
}

variable "protect_database" {
  type        = bool
  description = "Block deletion and keep a final snapshot. Set to false and apply before terraform destroy."
  default     = true
}

variable "k3s_version" {
  type    = string
  default = "v1.37.3+k3s1"
}

variable "cert_manager_version" {
  type    = string
  default = "v1.21.3"
}
