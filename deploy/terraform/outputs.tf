output "public_ip" {
  description = "Point the DNS A record of your domain here"
  value       = aws_eip.server.public_ip
}

output "aws_region" { value = var.region }
output "aws_role_arn" { value = aws_iam_role.deploy.arn }
output "instance_id" { value = aws_instance.server.id }

output "admin_password" {
  description = "terraform output -raw admin_password"
  value       = random_password.generated["admin"].result
  sensitive   = true
}
