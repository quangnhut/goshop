include tools.mk

SERVICES := gateway user product order worker
TAG      ?= dev
CLUSTER  := goshop
KUBECONFIG := $(CURDIR)/bin/kubeconfig
export KUBECONFIG
COMPOSE_OBS := docker compose -f docker-compose.yml -f docker-compose.observability.yml

.DEFAULT_GOAL := help
.PHONY: help run up-obs down test test-short cover bench lint lint-infra generate check-generated smoke loadtest images k8s-up k8s-deploy k8s-down

help: ## Show this help
	@grep -hE '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

run: ## Start the whole stack on http://localhost:8080
	docker compose up --build --wait

up-obs: ## Same, plus Prometheus, Grafana and Jaeger
	$(COMPOSE_OBS) up --build --wait

down: ## Stop the stack and delete its data
	$(COMPOSE_OBS) down -v

test: ## Run all tests with the race detector (needs Docker)
	go test -race ./...

test-short: ## Run only the tests that need no Docker
	go test -race -short ./...

cover: ## Print test coverage per function
	go test -coverprofile=cover.out ./internal/... && go tool cover -func=cover.out

bench: ## Run the benchmarks
	go test -run '^$$' -bench . ./internal/...

lint: ## Run every linter
	golangci-lint run
	buf lint

generate: ## Regenerate gRPC, SQL and OpenAPI code
	buf generate
	sqlc generate
	swag init -q -g gateway.go -d internal/gateway -o internal/gateway/docs --outputTypes go,json

lint-infra: ## Check the Helm chart and Terraform
	helm lint deploy/helm/goshop -f deploy/helm/goshop/values-local.yaml --set image.tag=dev
	helm lint deploy/helm/goshop --set image.tag=dev,ingress.host=x.example,ingress.letsEncryptEmail=a@x.example
	terraform -chdir=deploy/terraform fmt -check
	terraform -chdir=deploy/terraform init -backend=false -input=false >/dev/null
	terraform -chdir=deploy/terraform validate

check-generated: generate ## Fail if generated code is out of date
	git diff --exit-code -- gen internal/gateway/docs internal/user/db internal/product/db internal/order/db

smoke: ## Test a running stack end to end (BASE_URL=http://localhost:8080)
	./scripts/smoke.sh

loadtest: ## Run the k6 load test against a running stack
	docker run --rm -i --network host -e BASE_URL=$(or $(BASE_URL),http://localhost:8080) grafana/k6:2.4.0 run - < loadtest/load.js

images: ## Build all images as goshop/<service>:$(TAG)
	@for s in $(SERVICES); do docker build -q --build-arg SERVICE=$$s -t goshop/$$s:$(TAG) . || exit 1; done

k8s-up: ## Create a local k3d cluster and deploy GoShop on http://localhost:8081
	k3d cluster create $(CLUSTER) --servers 1 --agents 2 -p 8081:80@loadbalancer --kubeconfig-update-default=false --wait
	k3d kubeconfig get $(CLUSTER) > $(KUBECONFIG) && chmod 600 $(KUBECONFIG)
	$(MAKE) k8s-deploy

k8s-deploy: images ## Build and deploy to the local cluster
	k3d image import -c $(CLUSTER) $(SERVICES:%=goshop/%:$(TAG))
	helm upgrade --install goshop deploy/helm/goshop -n goshop --create-namespace \
		-f deploy/helm/goshop/values-local.yaml --set image.tag=$(TAG) --wait --timeout 5m

k8s-down: ## Delete the local cluster
	k3d cluster delete $(CLUSTER)
