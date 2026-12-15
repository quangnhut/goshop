# Pinned developer tools, installed into ./bin so every machine and CI agree.
BIN := $(CURDIR)/bin
export PATH := $(BIN):$(PATH)

BUF_VERSION           := v1.76.0
PROTOC_GEN_GO_VERSION := v1.36.12
PROTOC_GEN_GRPC_VERSION := v1.6.2
SQLC_VERSION          := v1.31.1
SWAG_VERSION          := v1.16.6
GOLANGCI_VERSION      := v2.16.0
K3D_VERSION           := v5.9.0
HELM_VERSION          := v3.22.2
KUBECTL_VERSION       := v1.37.4
TERRAFORM_VERSION     := 1.17.3

OS   := $(shell uname -s | tr A-Z a-z)
ARCH := $(shell uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')

.PHONY: tools tools-gen tools-lint tools-k8s tools-tf
tools: tools-gen tools-lint tools-k8s tools-tf ## Install every developer tool into ./bin

tools-gen:
	GOBIN=$(BIN) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
	GOBIN=$(BIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	GOBIN=$(BIN) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GRPC_VERSION)
	GOBIN=$(BIN) go install github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)
	GOBIN=$(BIN) go install github.com/swaggo/swag/cmd/swag@$(SWAG_VERSION)

tools-lint:
	GOBIN=$(BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)

tools-k8s:
	mkdir -p $(BIN)
	GOBIN=$(BIN) go install github.com/k3d-io/k3d/v5@$(K3D_VERSION)
	curl -fsSL https://get.helm.sh/helm-$(HELM_VERSION)-$(OS)-$(ARCH).tar.gz | tar -xz -C $(BIN) --strip-components=1 $(OS)-$(ARCH)/helm
	curl -fsSL -o $(BIN)/kubectl https://dl.k8s.io/release/$(KUBECTL_VERSION)/bin/$(OS)/$(ARCH)/kubectl && chmod +x $(BIN)/kubectl

tools-tf:
	mkdir -p $(BIN)
	curl -fsSL -o $(BIN)/tf.zip https://releases.hashicorp.com/terraform/$(TERRAFORM_VERSION)/terraform_$(TERRAFORM_VERSION)_$(OS)_$(ARCH).zip
	unzip -oq $(BIN)/tf.zip terraform -d $(BIN) && rm $(BIN)/tf.zip
