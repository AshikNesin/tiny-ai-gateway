# groot.mk: make targets every groot-go project shares. Synced from groot-go
# (`go run ./.groot sync`): add a project's own targets to its Makefile,
# which includes this file, never here.
#
# A project's Makefile sets, before `include groot.mk`:
#   APP      the binary name, built from ./cmd/$(APP)          (required)

ifndef APP
$(error set APP (the binary name, built from ./cmd/APP) before including groot.mk)
endif

# Keep the including Makefile's default goal: groot.mk's targets must
# not become what a bare `make` runs.
_groot_default_goal := $(.DEFAULT_GOAL)

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS ?= -s -w -X main.version=$(VERSION)
# pnpm reads web/package.json's packageManager; never let it swap itself.
PNPM ?= npm_config_manage_package_manager_versions=false pnpm
GROOT ?= go run ./.groot

.PHONY: web web-dev go-build go-test go-vet groot-test \
	groot-check groot-sync groot-resolve groot-upstream groot-version

web: ## build the UI into web/dist (embedded by go:embed)
	$(PNPM) --dir web install --frozen-lockfile
	$(PNPM) --dir web build

web-dev: ## run the UI with live reload on :5173 (proxies the API to the Go server)
	$(PNPM) --dir web install
	$(PNPM) --dir web dev

go-build: ## build ./cmd/$(APP) into bin/ with whatever web/dist holds
	CGO_ENABLED=0 go build -ldflags '$(LDFLAGS)' -o bin/$(APP) ./cmd/$(APP)

go-vet:
	go vet ./...
	go vet ./.groot

go-test: ## Go tests, the sync tool's included
	go test ./...
	go test ./.groot

groot-check: ## dry run: what `groot-sync` would change
	$(GROOT) check

groot-sync: ## pull groot-go updates (3-way merge; conflicts get markers)
	$(GROOT) sync

groot-resolve: ## resolve sync conflicts with an AI coding agent
	$(GROOT) resolve

groot-upstream: ## send your groot/ fixes back to groot-go as a pull request
	$(GROOT) upstream

groot-version: ## the groot-go version this project last synced
	@$(GROOT) version

.DEFAULT_GOAL := $(_groot_default_goal)
