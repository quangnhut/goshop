#!/bin/bash
# Runs once, when the server is created. Log: /var/log/cloud-init-output.log
set -euo pipefail
export AWS_DEFAULT_REGION=${region}
param() { aws ssm get-parameter --name "/goshop/$1" --with-decryption --query Parameter.Value --output text; }

# A bit of swap keeps a 4 GB server out of trouble during rolling updates.
fallocate -l 2G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile
echo '/swapfile none swap sw 0 0' >> /etc/fstab

dnf install -y postgresql17
psql "$(param postgres-url)" -v ON_ERROR_STOP=1 <<< "$(param bootstrap-sql)"

manifests=/var/lib/rancher/k3s/server/manifests
mkdir -p "$manifests"
cat > "$manifests/cert-manager.yaml" <<'YAML'
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: { name: cert-manager, namespace: kube-system }
spec:
  repo: https://charts.jetstack.io
  chart: cert-manager
  version: ${cert_manager_version}
  targetNamespace: cert-manager
  createNamespace: true
  valuesContent: |
    crds: { enabled: true }
YAML
cat > "$manifests/traefik-config.yaml" <<'YAML'
apiVersion: helm.cattle.io/v1
kind: HelmChartConfig
metadata: { name: traefik, namespace: kube-system }
spec:
  valuesContent: |
    # Keep the client's address; the login rate limit depends on it.
    service: { spec: { externalTrafficPolicy: Local } }
    ports: { web: { http: { redirections: { entryPoint: { to: websecure, scheme: https, permanent: true } } } } }
YAML

curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION='${k3s_version}' sh -s - --write-kubeconfig-mode 600 --secrets-encryption
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml PATH=$PATH:/usr/local/bin
until kubectl get --raw /readyz > /dev/null 2>&1; do sleep 2; done
kubectl create namespace goshop
param app-secret | kubectl apply -f -

# GitHub Actions reads this parameter to deploy.
aws ssm put-parameter --name /goshop/kubeconfig --type SecureString --tier Intelligent-Tiering --overwrite --value "file://$KUBECONFIG"
