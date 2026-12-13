# Common tasks. Run `make help` to list them.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: help build web go web-dev test race bench run mock lab load check prices docker site site-dev clean

help: ## list targets
	@grep -E '^[a-z-]+:.*##' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-9s %s\n", $$1, $$2}'

build: web go ## build the admin UI, then every binary into bin/

web: ## build the admin UI into web/dist (needs Node and pnpm; embedded by go:embed)
	pnpm --dir web install --frozen-lockfile
	pnpm --dir web build

go: ## build the binaries alone, with whatever web/dist holds
	CGO_ENABLED=0 go build -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

web-dev: ## run the admin UI with live reload on :5173 (start the gateway first)
	pnpm --dir web install
	pnpm --dir web dev

test: ## run every test
	go vet ./...
	go test ./...

race: ## run tests with the race detector
	go test -race ./...

bench: ## run micro-benchmarks
	go test -run '^$$' -bench . -benchmem ./internal/...

run: go ## run the gateway with gateway.yaml
	./bin/tiny-ai-gateway serve

mock: go ## run the mock provider on :9999
	./bin/mockllm

# examples/lab.yaml is imported on the first run only; later runs use
# data/lab.db (remove it to start over), so there is no stale file to warn about.
lab: go ## run the mock provider and a gateway wired to it, no real keys needed (data/lab.db)
	@echo "lab: make a key with ./bin/tiny-ai-gateway keys create -db data/lab.db -name lab"
	@./bin/mockllm & trap 'kill $$!' EXIT; \
	TINY_AIGW_SECRET_KEY=$${TINY_AIGW_SECRET_KEY:-lab-only-not-secret} \
	./bin/tiny-ai-gateway serve -db data/lab.db $$([ -f data/lab.db ] || echo -config examples/lab.yaml)

load: go ## 500 req/s for 10s against a local gateway (needs TINY_AIGW_KEY)
	./bin/loadgen -model mock/mock_tokens50 -rate 500 -duration 10s

check: go ## validate gateway.yaml (if present) and the stored configuration
	./bin/tiny-ai-gateway check

prices: ## refresh the list prices built into the binary from models.dev
	go run ./cmd/pricegen

docker: ## build the container image
	docker build --build-arg VERSION=$(VERSION) -t tiny-ai-gateway:$(VERSION) .

site: ## build the project website into website/dist (needs Node)
	cd website && npm ci && npm run build

site-dev: ## run the website locally with live reload
	cd website && npm install && npm run dev

clean:
	rm -rf bin
	find web/dist -mindepth 1 ! -name .gitkeep -exec rm -rf {} +
