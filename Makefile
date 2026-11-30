BINARY  := kitchenowl-mcp
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
E2E_COMPOSE := deploy/docker-compose.e2e.yml

.PHONY: all build test race lint fmt vet e2e e2e-up e2e-down docker run clean

all: lint test build

build: ## Build a static binary into ./bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/kitchenowl-mcp

test: ## Unit tests
	go test -count=1 ./...

race: ## Unit tests with the race detector
	go test -race -count=1 ./...

lint: ## golangci-lint (v2)
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run ./...

fmt:
	gofmt -w .

vet:
	go vet ./... && go vet -tags=e2e ./e2e/...

e2e-up: ## Start a throw-away KitchenOwl on :18081
	docker compose -f $(E2E_COMPOSE) up -d --wait

e2e-down:
	docker compose -f $(E2E_COMPOSE) down -v

e2e: e2e-up ## End-to-end tests against a real KitchenOwl
	KITCHENOWL_E2E_URL=http://localhost:18081 go test -tags=e2e -count=1 -v ./e2e/...

docker: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t $(BINARY):$(VERSION) .

run: build ## Run locally (needs env, see README)
	./bin/$(BINARY) serve

clean:
	rm -rf bin coverage.out
