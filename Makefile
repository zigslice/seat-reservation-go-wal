.DEFAULT_GOAL := help
SHELL := /bin/sh
GO ?= go
PYTHON ?= python3
GOTOOLCHAIN ?= go1.26.11
export GOTOOLCHAIN

USERS ?= 1000000
CONCURRENCY ?= 16384
CONNECTIONS ?= 256
PROCS ?= 4
SAMPLE_SIZE ?= 4
PORT ?= 19202
TIMEOUT ?= 10m
ENGINE ?= pipeline
LAYOUT ?= native
BENCH_ARGS ?=
STRICT_USERS ?= 3000
STRICT_CONCURRENCY ?= 128
PROFILE_USERS ?= 3000000
SEATS ?= 2700
WAL ?= run/manual-$(SEATS).wal
RESULT ?=
COMMON = --connections $(CONNECTIONS) --procs $(PROCS) --port $(PORT) --timeout $(TIMEOUT)
SAMPLE = --mode sample --engine $(ENGINE) --layout $(LAYOUT) --concurrency $(CONCURRENCY) --sample-size $(SAMPLE_SIZE)

.PHONY: help all build test smoke bench bench-latency bench-strict profile serve report clean

help: ## Show targets and common parameters
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@printf '\nExamples:\n  make build\n  make bench USERS=30000000\n  make bench-latency USERS=3000000\n  make serve SEATS=2700 PORT=19204\n'

all: build ## Build the project

build: ## Build Go servers, load generator and custom Caddy
	@mkdir -p bin
	$(GO) build -trimpath -o bin/load ./cmd/load
	$(GO) build -trimpath -o bin/server ./cmd/server
	$(GO) build -trimpath -o bin/fast-server ./cmd/fast-server
	cd caddy-host && $(GO) build -trimpath -o ../bin/caddy-seat .

test: ## Run race-enabled tests and compile the Caddy module
	$(GO) test -race ./...
	cd caddy-host && $(GO) test ./...

smoke: build ## Build, test 3000 users with latency metrics, verify recovery, then stop
	$(PYTHON) bench.py --users 3000 $(SAMPLE) $(COMMON) --latency --label smoke $(BENCH_ARGS)

bench: build ## Build and run a complete reservation benchmark (default 1M users)
	$(PYTHON) bench.py --users $(USERS) $(SAMPLE) $(COMMON) $(BENCH_ARGS)

bench-latency: build ## Build and measure QPS plus p50/p95/p99 (pipeline engine)
	$(PYTHON) bench.py --users $(USERS) $(SAMPLE) $(COMMON) --latency $(BENCH_ARGS)

bench-strict: build ## Test the upstream full-list protocol (default 3000 users)
	$(PYTHON) bench.py --users $(STRICT_USERS) --mode strict --engine goroutines --layout $(LAYOUT) --concurrency $(STRICT_CONCURRENCY) $(COMMON) $(BENCH_ARGS)

profile: build ## Collect client/server CPU, lock, blocking and allocation profiles
	$(PYTHON) bench.py --users $(PROFILE_USERS) $(SAMPLE) $(COMMON) --profile $(BENCH_ARGS)

serve: build ## Run the local UI and API in the foreground; Ctrl-C to stop
	$(PYTHON) scripts/serve.py --seats $(SEATS) --port $(PORT) --wal '$(WAL)'

report: ## Print a compact Markdown report: make report RESULT=results/.../result.json
	@test -n "$(RESULT)" || { printf 'Set RESULT to a result.json file\n' >&2; exit 2; }
	$(PYTHON) scripts/report.py '$(RESULT)'

clean: ## Remove build output; keep WALs and benchmark results
	rm -rf bin
