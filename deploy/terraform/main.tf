# One small VM running k3s, plus a managed PostgreSQL. Images live in ghcr.io.

# First of all: get an email before the bill becomes a surprise.
resource "aws_budgets_budget" "monthly" {
  name         = "goshop-monthly"
  budget_type  = "COST"
  limit_amount = var.monthly_budget_usd
  limit_unit   = "USD"
  time_unit    = "MONTHLY"
  dynamic "notification" {
    for_each = { ACTUAL = 50, FORECASTED = 100 }
    content {
      comparison_operator        = "GREATER_THAN"
      threshold                  = notification.value
      threshold_type             = "PERCENTAGE"
      notification_type          = notification.key
      subscriber_email_addresses = [var.admin_email]
    }
  }
}

# --- Network ---

data "aws_availability_zones" "available" {
  state = "available"
}

resource "aws_vpc" "main" {
  cidr_block           = "10.20.0.0/16"
  enable_dns_hostnames = true
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
}

resource "aws_subnet" "public" {
  vpc_id            = aws_vpc.main.id
  cidr_block        = "10.20.0.0/24"
  availability_zone = data.aws_availability_zones.available.names[0]
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.main.id
  }
}

resource "aws_route_table_association" "public" {
  subnet_id      = aws_subnet.public.id
  route_table_id = aws_route_table.public.id
}

# RDS wants two zones. These subnets have no route to the internet.
resource "aws_subnet" "database" {
  count             = 2
  vpc_id            = aws_vpc.main.id
  cidr_block        = cidrsubnet(aws_vpc.main.cidr_block, 8, 10 + count.index)
  availability_zone = data.aws_availability_zones.available.names[count.index]
}

# No SSH and no Kubernetes API from outside: administration goes through SSM.
resource "aws_security_group" "server" {
  name_prefix = "goshop-server-"
  description = "k3s server"
  vpc_id      = aws_vpc.main.id
  dynamic "ingress" {
    for_each = { HTTP = 80, HTTPS = 443 }
    content {
      description = ingress.key
      from_port   = ingress.value
      to_port     = ingress.value
      protocol    = "tcp"
      cidr_blocks = ["0.0.0.0/0"]
    }
  }
  egress {
    description = "Image pulls, AWS APIs, database, SMTP"
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
  lifecycle { create_before_destroy = true }
}

resource "aws_security_group" "database" {
  name_prefix = "goshop-database-"
  description = "PostgreSQL, reachable from the k3s server only"
  vpc_id      = aws_vpc.main.id
  ingress {
    description     = "PostgreSQL"
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_security_group.server.id]
  }
  lifecycle { create_before_destroy = true }
}

# --- Database ---

resource "random_password" "generated" {
  for_each = toset(["postgres", "user_svc", "product_svc", "order_svc", "admin", "internal"])
  length   = 40
  special  = false # used inside URLs
}

resource "aws_db_subnet_group" "main" {
  name_prefix = "goshop-"
  subnet_ids  = aws_subnet.database[*].id
}

resource "aws_db_instance" "main" {
  identifier_prefix            = "goshop-"
  engine                       = "postgres"
  engine_version               = "17"
  instance_class               = var.db_instance_class
  allocated_storage            = 20
  max_allocated_storage        = 100
  storage_type                 = "gp3"
  storage_encrypted            = true
  username                     = "postgres"
  password                     = random_password.generated["postgres"].result
  db_subnet_group_name         = aws_db_subnet_group.main.name
  vpc_security_group_ids       = [aws_security_group.database.id]
  backup_retention_period      = 7
  performance_insights_enabled = true
  deletion_protection          = var.protect_database
  skip_final_snapshot          = !var.protect_database
  final_snapshot_identifier    = "goshop-final"
}

# --- Secrets: the server reads them once, when it creates the Kubernetes secret ---

resource "tls_private_key" "jwt" {
  algorithm = "ED25519"
}

locals {
  databases = { user_svc = "users", product_svc = "products", order_svc = "orders" }
  database_urls = {
    for role, db in local.databases :
    role => "postgres://${role}:${random_password.generated[role].result}@${aws_db_instance.main.endpoint}/${db}?sslmode=require"
  }
}

resource "aws_ssm_parameter" "bootstrap_sql" {
  name = "/goshop/bootstrap-sql"
  type = "SecureString"
  value = join("\n", flatten([
    for role, db in local.databases : [
      "CREATE ROLE ${role} LOGIN PASSWORD '${random_password.generated[role].result}';",
      "GRANT ${role} TO postgres;", # on RDS, needed to hand over ownership
      "CREATE DATABASE ${db} OWNER ${role};",
      "REVOKE CONNECT ON DATABASE ${db} FROM PUBLIC;",
    ]
  ]))
}

resource "aws_ssm_parameter" "postgres_url" {
  name  = "/goshop/postgres-url"
  type  = "SecureString"
  value = "postgres://postgres:${random_password.generated["postgres"].result}@${aws_db_instance.main.endpoint}/postgres?sslmode=require"
}

resource "aws_ssm_parameter" "app_secret" {
  name = "/goshop/app-secret"
  type = "SecureString"
  value = jsonencode({
    apiVersion = "v1"
    kind       = "Secret"
    metadata   = { name = "goshop-secrets", namespace = "goshop" }
    stringData = {
      USER_DATABASE_URL    = local.database_urls.user_svc
      PRODUCT_DATABASE_URL = local.database_urls.product_svc
      ORDER_DATABASE_URL   = local.database_urls.order_svc
      REDIS_URL            = "redis://redis:6379/0"
      INTERNAL_AUTH_SECRET = random_password.generated["internal"].result
      JWT_PRIVATE_KEY      = tls_private_key.jwt.private_key_pem_pkcs8
      JWT_PUBLIC_KEY       = tls_private_key.jwt.public_key_pem
      ADMIN_EMAIL          = var.admin_email
      ADMIN_PASSWORD       = random_password.generated["admin"].result
    }
  })
}

# --- Server ---

data "aws_caller_identity" "current" {}

data "aws_ssm_parameter" "al2023" {
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64"
}

locals {
  parameter_arn = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter/goshop"
}

resource "aws_iam_role" "server" {
  name_prefix = "goshop-server-"
  assume_role_policy = jsonencode({
    Version   = "2012-10-17"
    Statement = [{ Effect = "Allow", Action = "sts:AssumeRole", Principal = { Service = "ec2.amazonaws.com" } }]
  })
}

resource "aws_iam_role_policy_attachment" "server_ssm" {
  role       = aws_iam_role.server.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_role_policy" "server" {
  role = aws_iam_role.server.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "ssm:GetParameter", Resource = "${local.parameter_arn}/*" },
      { Effect = "Allow", Action = "ssm:PutParameter", Resource = "${local.parameter_arn}/kubeconfig" },
    ]
  })
}

resource "aws_iam_instance_profile" "server" {
  role = aws_iam_role.server.name
}

resource "aws_instance" "server" {
  ami                    = data.aws_ssm_parameter.al2023.insecure_value
  instance_type          = var.instance_type
  subnet_id              = aws_subnet.public.id
  vpc_security_group_ids = [aws_security_group.server.id]
  iam_instance_profile   = aws_iam_instance_profile.server.name
  user_data = templatefile("${path.module}/server.sh", {
    region               = var.region
    k3s_version          = var.k3s_version
    cert_manager_version = var.cert_manager_version
  })
  root_block_device {
    volume_size = 30
    volume_type = "gp3"
    encrypted   = true
  }
  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1 # pods cannot reach the instance's credentials
  }
  # Redis keeps its queue on this disk, so never replace the server as a side effect.
  lifecycle { ignore_changes = [ami, user_data] }
  # The boot script needs all of these.
  depends_on = [
    aws_route_table_association.public, aws_iam_role_policy.server, aws_iam_role_policy_attachment.server_ssm,
    aws_ssm_parameter.app_secret, aws_ssm_parameter.bootstrap_sql, aws_ssm_parameter.postgres_url,
  ]
}

resource "aws_eip" "server" {
  instance   = aws_instance.server.id
  domain     = "vpc"
  depends_on = [aws_internet_gateway.main]
}

# --- Deployment from GitHub Actions, without stored AWS keys ---

resource "aws_iam_openid_connect_provider" "github" {
  count          = var.create_github_oidc_provider ? 1 : 0
  url            = "https://token.actions.githubusercontent.com"
  client_id_list = ["sts.amazonaws.com"]
}

resource "aws_iam_role" "deploy" {
  name_prefix = "goshop-deploy-"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:oidc-provider/token.actions.githubusercontent.com" }
      Condition = { StringEquals = {
        "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com"
        # Only jobs that run in the repository's "production" environment.
        "token.actions.githubusercontent.com:sub" = "repo:${var.github_repository}:environment:production"
      } }
    }]
  })
}

resource "aws_iam_role_policy" "deploy" {
  role = aws_iam_role.deploy.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "ssm:GetParameter", Resource = "${local.parameter_arn}/kubeconfig" },
      { Effect = "Allow", Action = "ssm:StartSession", Resource = [
        aws_instance.server.arn,
        "arn:aws:ssm:${var.region}::document/AWS-StartPortForwardingSession",
      ] },
    ]
  })
}
