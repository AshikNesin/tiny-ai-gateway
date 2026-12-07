# Common tasks. Run `make help` to list them.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: help build test race bench run mock load check docker site site-dev clean

help: ## list targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-9s %s\n", $$1, $$2}'

build: ## build all binaries into bin/
	CGO_ENABLED=0 go build -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

test: ## run every test
	go vet ./...
	go test ./...

race: ## run tests with the race detector
	go test -race ./...

bench: ## run micro-benchmarks
	go test -run '^$$' -bench . -benchmem ./internal/...

run: build ## run the gateway with gateway.yaml
	./bin/tiny-ai-gateway serve

mock: build ## run the mock provider on :9999
	./bin/mockllm

load: build ## 500 req/s for 10s against a local gateway (needs TINY_AIGW_KEY)
	./bin/loadgen -model mock/mock_tokens50 -rate 500 -duration 10s

check: build ## validate gateway.yaml
	./bin/tiny-ai-gateway check

docker: ## build the container image
	docker build --build-arg VERSION=$(VERSION) -t tiny-ai-gateway:$(VERSION) .

site: ## build the project website into website/dist (needs Node)
	cd website && npm ci && npm run build

site-dev: ## run the website locally with live reload
	cd website && npm install && npm run dev

clean:
	rm -rf bin
