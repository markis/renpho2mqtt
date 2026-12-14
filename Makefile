BINARY_NAME=renpho2mqtt
DUMP_NAME=renphodump
VERSION=$(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
HOST_ARCH=$(shell go env GOARCH)
LDFLAGS=-ldflags "-X renpho2mqtt/pkg/version.Version=$(VERSION)"

.PHONY: help build build-all build-linux build-dump-all test test-coverage docker clean fmt lint lint-fix deps run dump version

.DEFAULT_GOAL := help

build: ## Build the application and diagnostic tool
	go build $(LDFLAGS) -o $(BINARY_NAME) ./cmd/renpho2mqtt
	go build $(LDFLAGS) -o $(DUMP_NAME) ./cmd/renphodump

build-linux: ## Build Linux binaries for amd64 and arm64 (as CI does)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY_NAME)-linux-amd64 ./cmd/renpho2mqtt
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY_NAME)-linux-arm64 ./cmd/renpho2mqtt
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(DUMP_NAME)-linux-amd64 ./cmd/renphodump
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(DUMP_NAME)-linux-arm64 ./cmd/renphodump

build-all: ## Build the bridge for Linux and the host platform
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY_NAME)-linux-amd64 ./cmd/renpho2mqtt
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY_NAME)-linux-arm64 ./cmd/renpho2mqtt
	GOOS=darwin GOARCH=$(HOST_ARCH) go build $(LDFLAGS) -o $(BINARY_NAME)-darwin-$(HOST_ARCH) ./cmd/renpho2mqtt

build-dump-all: ## Build the diagnostic tool for Linux and the host platform
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(DUMP_NAME)-linux-amd64 ./cmd/renphodump
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build $(LDFLAGS) -o $(DUMP_NAME)-linux-arm64 ./cmd/renphodump
	GOOS=darwin GOARCH=$(HOST_ARCH) go build $(LDFLAGS) -o $(DUMP_NAME)-darwin-$(HOST_ARCH) ./cmd/renphodump

test: ## Run tests
	go test -v ./...

test-coverage: ## Run tests with coverage
	go test -v -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

docker: ## Build Docker image
	docker build --build-arg VERSION=$(VERSION) -t $(BINARY_NAME):$(VERSION) -f Containerfile .
	docker tag $(BINARY_NAME):$(VERSION) $(BINARY_NAME):latest

clean: ## Clean build artifacts
	go clean
	rm -f $(BINARY_NAME) $(DUMP_NAME) $(BINARY_NAME)-* coverage.out coverage.html

fmt: ## Format code
	gofmt -w .

lint: ## Lint code (requires golangci-lint)
	golangci-lint run ./...

lint-fix: ## Lint and auto-fix (requires golangci-lint)
	golangci-lint run --fix ./...

deps: ## Update dependencies
	go mod tidy
	go mod download

run: ## Run the application with the example config
	go run ./cmd/renpho2mqtt -config config.example.yaml

dump: ## Scan for Renpho scales and print live measurements
	go run ./cmd/renphodump -scan 15s

version: ## Show version
	@echo $(VERSION)

help: ## Show help
	@echo ''
	@echo 'Usage:'
	@echo '  make <target>'
	@echo ''
	@echo 'Targets:'
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / { printf "  %-15s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)
