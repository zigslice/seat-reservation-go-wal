.DEFAULT_GOAL := help
SHELL := /bin/sh
GO ?= go
PYTHON ?= python3
GOTOOLCHAIN ?= go1.26.11
export GOTOOLCHAIN

MODE ?= strict
USERS ?= $(if $(filter strict,$(MODE)),3000,1000000)
CONCURRENCY ?= $(if $(filter strict,$(MODE)),128,16384)
CONNECTIONS ?= 256
PROCS ?= 4
SAMPLE_SIZE ?= 4
PORT ?= 19202
TIMEOUT ?= 10m
ENGINE ?= auto
LAYOUT ?= native
BENCH_ARGS ?=
SEATS ?= 2700
WAL ?= run/manual-$(SEATS).wal
RESULT ?=
COMMON = --connections $(CONNECTIONS) --procs $(PROCS) --port $(PORT) --timeout $(TIMEOUT)
WORKLOAD = --mode $(MODE) --engine $(ENGINE) --layout $(LAYOUT) --concurrency $(CONCURRENCY) --sample-size $(SAMPLE_SIZE)

.PHONY: help all build test smoke bench bench-latency bench-strict bench-sample bench-compare profile serve report clean

help: ## Show targets and common parameters
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@printf '\nExamples:\n  make build\n  make bench MODE=strict USERS=30000 CONCURRENCY=256\n  make bench-latency MODE=sample USERS=1000000\n  make serve SEATS=2700 PORT=19204\n'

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
	$(PYTHON) bench.py --users 3000 $(WORKLOAD) $(COMMON) --latency --label smoke $(BENCH_ARGS)

bench: build ## Benchmark MODE=strict (default) or MODE=sample, with isolated WAL and recovery checks
	$(PYTHON) bench.py --users $(USERS) $(WORKLOAD) $(COMMON) $(BENCH_ARGS)

bench-latency: build ## Measure QPS and p50/p95/p99 in either mode (goroutines or pipeline)
	$(PYTHON) bench.py --users $(USERS) $(WORKLOAD) $(COMMON) --latency $(BENCH_ARGS)

bench-compare: build ## Compare both lists sequentially with identical USERS/CONCURRENCY and goroutines; includes latency
	$(PYTHON) bench.py --users $(USERS) --mode strict --engine goroutines --layout $(LAYOUT) --concurrency $(CONCURRENCY) $(COMMON) --latency $(BENCH_ARGS)
	$(PYTHON) bench.py --users $(USERS) --mode sample --sample-size $(SAMPLE_SIZE) --engine goroutines --layout $(LAYOUT) --concurrency $(CONCURRENCY) $(COMMON) --latency $(BENCH_ARGS)

bench-strict: ## Alias: make bench MODE=strict; accepts USERS and CONCURRENCY
	$(MAKE) bench MODE=strict

bench-sample: ## Alias: make bench MODE=sample; extension results are not assignment rankings
	$(MAKE) bench MODE=sample

profile: build ## Collect client/server CPU, lock, blocking and allocation profiles for MODE
	$(PYTHON) bench.py --users $(USERS) $(WORKLOAD) $(COMMON) --profile $(BENCH_ARGS)

serve: build ## Run the local UI and API in the foreground; Ctrl-C to stop
	$(PYTHON) scripts/serve.py --seats $(SEATS) --port $(PORT) --wal '$(WAL)'

report: ## Print a compact Markdown report: make report RESULT=results/.../result.json
	@test -n "$(RESULT)" || { printf 'Set RESULT to a result.json file\n' >&2; exit 2; }
	$(PYTHON) scripts/report.py '$(RESULT)'

clean: ## Remove build output; keep WALs and benchmark results
	rm -rf bin
