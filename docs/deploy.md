# Deploy to AWS

One VM runs k3s, and RDS runs PostgreSQL. It is the cheap option: a single VM means a few minutes of
downtime when it restarts.

> This Terraform code has been validated, but not yet applied to a real account. Read the plan
> carefully the first time.

## Set up once

You need an AWS account, a domain, and an S3 bucket for the Terraform state.

1. **Create the infrastructure.** This costs money from this moment on. You get an email when you reach
   half of the monthly budget.

   ```bash
   cd deploy/terraform
   cp terraform.tfvars.example terraform.tfvars    # set your email
   terraform init -backend-config=bucket=<bucket> -backend-config=region=<bucket region>
   terraform plan
   terraform apply
   ```

2. **Point your domain** at `terraform output public_ip` with an A record.

3. **Configure GitHub.** Under *Settings → Environments*, create `production` with these variables. Add
   yourself as a required reviewer if every release should wait for your approval.

   | Variable | Value |
   | --- | --- |
   | `AWS_REGION` | `terraform output aws_region` |
   | `AWS_ROLE_ARN` | `terraform output aws_role_arn` |
   | `INSTANCE_ID` | `terraform output instance_id` |
   | `APP_HOST` | your domain |
   | `LETSENCRYPT_EMAIL` | your email |

4. **Protect `main`.** Require a pull request and the checks `lint`, `test`, `infra` and all five
   `images (…)` checks.

5. **Make the packages public** on GitHub after the first build on `main`, or set `image.pullSecrets`.

Emails are only logged until you set `services.worker.env.SMTP_ADDR` and `SMTP_FROM` in the chart, and
add `SMTP_USERNAME` and `SMTP_PASSWORD` to the `goshop-secrets` secret.

## Release

Wait until CI has finished on `main`, because the release uses the images it built. Then:

```bash
git tag v1.0.0
git push origin v1.0.0
```

If the new pods do not become healthy, Helm goes back to the previous version by itself.

Migrations run before new pods start, while old pods are still serving. So each migration must also
work with the previous version: add a column in one release, and remove the old one in a later one.

## When something is wrong

Connect with `aws ssm start-session --target <instance ID>`, then `sudo -i`. There is no SSH.

| Question | Command |
| --- | --- |
| What is running? | `kubectl -n goshop get pods` |
| What happened to this request? | `kubectl -n goshop logs -l app.kubernetes.io/part-of=goshop --tail=-1 \| grep <request or trace ID>` |
| Which events failed for good? | `kubectl -n goshop exec deploy/worker -- /app dlq list` |
| Process them again, after fixing the cause | `kubectl -n goshop exec deploy/worker -- /app dlq replay` |
| Go back one version | From your laptop, tag the older commit as a new release: `git tag v1.0.2 v1.0.0^{}`, then push the tag |

## Take it down

```bash
terraform apply -var protect_database=false   # allows deleting the database, without a final snapshot
terraform destroy
```
