# Dev helpers. Postgres runs in Docker Compose; the server and CLI run natively
# for fast iteration. Production uses the Helm chart + an external database, not
# this. See compose.yaml.

DEV_DSN       := postgres://witself:witself@localhost:5432/witself?sslmode=disable
DEV_TOKEN     := .dev/bootstrap.token
DEV_OPERATOR  := .dev/operator.token
# Fixed dev-only provision token so account-provisioning is hand-testable
# locally (see docs/runbooks.md). Never a real credential.
DEV_PROVISION := witself_prv_dev-local-only
ENDPOINT      := http://localhost:8080

# Pin golangci-lint to the same version ci.yml installs so `make check`
# and CI can never disagree about what clean means.
GOLANGCI_LINT_VERSION := v2.14.0

# Keep the vulnerability scanner identical locally and in CI; upgrade these
# pins together so the gate cannot float between runs.
GOVULNCHECK_VERSION := v1.7.0

DASHBOARD_ACCEPTANCE_OUT ?= evidence/dashboard-acceptance
REHEARSAL_ARGS ?=

# Operators may override the timeout for store integration tests and the full
# root-module test run, where Go applies the limit to every package.
STORE_TEST_TIMEOUT ?= 30m
# Use two store workers with a non-empty test database address and one otherwise.
STORE_TEST_WORKERS ?= $(if $(value WITSELF_TEST_DATABASE_URL),2,1)
# Processes for the race tests of internal/localcell, side by side; 1 is no split.
# Four is fixed on purpose: it is CI's number, so part 3 holds the same tests here
# and there. A part takes up to about 1.5 GB, four take 6 GB of the smallest gate
# host's 15 GB. A number made from the cores says nothing about memory: half of its
# 16 cores would take 12 GB. Set more with more memory, 1 or 2 on a small host.
LOCALCELL_TEST_PARTS ?= 4

# Each roll state owns its fixture and homes; serialize with an override if needed.
WITSELF_ROLL_STATES_JOBS ?= 4

MEMORY_LOAD_QUALITY_RESULTS     ?= /tmp/witself-memory-load-quality.json
MEMORY_LOAD_QUALITY_SEED        ?= 20260717
MEMORY_LOAD_QUALITY_NOISE       ?= 250
MEMORY_LOAD_QUALITY_ITERATIONS  ?= 25
MEMORY_LOAD_QUALITY_CONCURRENCY ?= 4
MEMORY_LOAD_QUALITY_RELEASE     ?= $(shell git describe --tags --always --dirty)
MEMORY_LOAD_QUALITY_COMMIT      ?= $(shell git rev-parse HEAD)
MEMORY_LOAD_QUALITY_PROVIDER    ?= local
MEMORY_LOAD_QUALITY_HARDWARE    ?= unspecified

MEMORY_CURATION_LOAD_RESULTS              ?= /tmp/witself-memory-curation-load.json
MEMORY_CURATION_LOAD_SEED                 ?= 20260831
MEMORY_CURATION_LOAD_COALESCING_REQUESTS  ?= 24
MEMORY_CURATION_LOAD_CLAIM_REQUESTS       ?= 6
MEMORY_CURATION_LOAD_CLAIM_WORKERS        ?= 4
MEMORY_CURATION_LOAD_PAGING_CARDINALITIES ?= 4,16,64
MEMORY_CURATION_LOAD_PAGE_SIZE            ?= 8
MEMORY_CURATION_LOAD_CHAIN_BACKLOG        ?= 24
MEMORY_CURATION_LOAD_CHAIN_CAP            ?= 6
MEMORY_CURATION_LOAD_LEASE_CYCLES         ?= 3
MEMORY_CURATION_LOAD_MAX_ATTEMPTS         ?= 3
MEMORY_CURATION_LOAD_RELEASE              ?= $(shell git describe --tags --always --dirty)
MEMORY_CURATION_LOAD_COMMIT               ?= $(shell git rev-parse HEAD)
MEMORY_CURATION_LOAD_PROVIDER             ?= local
MEMORY_CURATION_LOAD_HARDWARE             ?= unspecified

# Leave the recall result path empty by default so ParseRecallOptions can use
# its pid-scoped path. This avoids concurrent Make invocations choosing the
# same retained evidence file.
MEMORY_RECALL_LOAD_RESULTS                     ?=
MEMORY_RECALL_LOAD_SEED                        ?= 20260831
MEMORY_RECALL_LOAD_CARDINALITIES               ?= 100,500,2000
MEMORY_RECALL_LOAD_QUERY_ITERATIONS            ?= 10
MEMORY_RECALL_LOAD_CONCURRENCY                 ?= 4
MEMORY_RECALL_LOAD_VECTOR_DIMENSIONS           ?= 32
MEMORY_RECALL_LOAD_VECTOR_COVERAGE_PERCENTAGES ?= 100,50
MEMORY_RECALL_LOAD_PAGINATION_LIMIT            ?= 64
MEMORY_RECALL_LOAD_RESULT_BUDGET               ?= 256
MEMORY_RECALL_LOAD_RELEASE                     ?= $(shell git describe --tags --always --dirty)
MEMORY_RECALL_LOAD_COMMIT                      ?= $(shell git rev-parse HEAD)
MEMORY_RECALL_LOAD_PROVIDER                    ?= local
MEMORY_RECALL_LOAD_HARDWARE                    ?= unspecified

MEMORY_ARCHIVE_LOAD_PROFILE                                ?= ladder
MEMORY_ARCHIVE_LOAD_TIMEOUT                                ?= 15m
MEMORY_ARCHIVE_LOAD_FOUNDER_PHASE                          ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_DIR                            ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_TRANSCRIPT_ENTRIES             ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_EMAILS                         ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_EMAIL_BYTES                    ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_MEMORIES                       ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_DECODE                         ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_FAKE_CGROUP_BYTES              ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_EXPECT_CGROUP_BYTES            ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_TOTAL_BYTES             ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_LIVE_BYTES              ?=
MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_ANON_BYTES                 ?=

# Leave the archive result path empty by default so ParseArchiveOptions can use
# its pid-scoped path. This avoids concurrent Make invocations choosing the
# same retained evidence file.
MEMORY_ARCHIVE_LOAD_RESULTS                                ?=
MEMORY_ARCHIVE_LOAD_SEED                                   ?= 20260831
MEMORY_ARCHIVE_LOAD_CARDINALITIES                          ?= 100,500,2000
MEMORY_ARCHIVE_LOAD_VERSIONS_PER_MEMORY                    ?= 2
MEMORY_ARCHIVE_LOAD_EVIDENCE_PER_MEMORY                    ?= 2
MEMORY_ARCHIVE_LOAD_RELATIONS_PER_MEMORY                   ?= 1
MEMORY_ARCHIVE_LOAD_TAGS_PER_VERSION                       ?= 3
MEMORY_ARCHIVE_LOAD_TRANSCRIPT_SHARE_PERCENT               ?= 25
MEMORY_ARCHIVE_LOAD_TRANSCRIPT_ENTRIES_PER_SELECTED_MEMORY ?= 2
MEMORY_ARCHIVE_LOAD_VECTOR_DIMENSIONS                      ?= 32
MEMORY_ARCHIVE_LOAD_RELEASE                                ?= $(shell git describe --tags --always --dirty)
MEMORY_ARCHIVE_LOAD_COMMIT                                 ?= $(shell git rev-parse HEAD)
MEMORY_ARCHIVE_LOAD_PROVIDER                               ?= local
MEMORY_ARCHIVE_LOAD_HARDWARE                               ?= unspecified

# Leave the concurrency result path empty by default so the harness can select
# its pid-scoped path and concurrent invocations cannot replace each other's
# retained evidence.
MEMORY_CONCURRENCY_LOAD_RESULTS                   ?=
MEMORY_CONCURRENCY_LOAD_SEED                      ?= 20260901
MEMORY_CONCURRENCY_LOAD_ACCOUNTS                  ?= 4
MEMORY_CONCURRENCY_LOAD_REALMS_PER_ACCOUNT        ?= 2
MEMORY_CONCURRENCY_LOAD_AGENTS_PER_REALM          ?= 4
MEMORY_CONCURRENCY_LOAD_SEED_MEMORIES_PER_AGENT   ?= 4
MEMORY_CONCURRENCY_LOAD_WORKERS_PER_AGENT         ?= 2
MEMORY_CONCURRENCY_LOAD_OPERATIONS_PER_WORKER     ?= 2
MEMORY_CONCURRENCY_LOAD_ISOLATION_ITERATIONS      ?= 2
MEMORY_CONCURRENCY_LOAD_CLAIM_WORKERS             ?= 4
MEMORY_CONCURRENCY_LOAD_RELEASE                   ?= $(shell git describe --tags --always --dirty)
MEMORY_CONCURRENCY_LOAD_COMMIT                    ?= $(shell git rev-parse HEAD)
MEMORY_CONCURRENCY_LOAD_PROVIDER                  ?= local
MEMORY_CONCURRENCY_LOAD_HARDWARE                  ?= unspecified

# A fixed relevance corpus has no workload knobs. Empty output uses the
# harness's private, process-specific default path.
MEMORY_RELEVANCE_RESULTS  ?=
MEMORY_RELEVANCE_RELEASE  ?= $(shell git describe --tags --always --dirty)
MEMORY_RELEVANCE_COMMIT   ?= $(shell git rev-parse HEAD)
MEMORY_RELEVANCE_PROVIDER ?= local
MEMORY_RELEVANCE_HARDWARE ?= unspecified

.PHONY: help db-up db-down db-reset serve login test test-integration test-memory-cloud-conformance test-memory-load-quality test-memory-curation-load test-memory-recall-load test-memory-archive-load test-memory-concurrency-load test-memory-relevance dashboard-acceptance rehearse-migrations feature-status plan-contract gitops-cell-values build check check-go-phase check-local check-localcell-stream check-node-selftests check-static check-go-mod-tidy govulncheck security-scan check-infra check-cell-secrets check-postgres-backup-image check-postgres-image-mirror check-product-site check-docs check-apple

help: ## List targets
	@grep -hE '^[a-z-]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:[^#]*## /\t/' | sort

db-up: ## Start the dev Postgres (waits until healthy)
	docker compose up -d --wait

db-down: ## Stop the dev Postgres
	docker compose down

db-reset: ## Stop the dev Postgres and wipe its data volume
	docker compose down -v

serve: db-up ## Run witself-server against the dev DB (mints a fresh bootstrap token)
	@mkdir -p .dev
	@go run ./cmd/witself gen-bootstrap-token --out $(DEV_TOKEN)
	@echo "bootstrap token written to $(DEV_TOKEN); run 'make login' in another terminal"
	@echo "account provisioning enabled with dev token: $(DEV_PROVISION)"
	WITSELF_DATABASE_URL="$(DEV_DSN)" WITSELF_BOOTSTRAP_TOKEN="$$(cat $(DEV_TOKEN))" \
		WITSELF_PROVISION_TOKEN="$(DEV_PROVISION)" \
		go run ./cmd/witself-server serve

login: ## Exchange the dev bootstrap token for an operator token (saved to .dev/operator.token)
	go run ./cmd/witself auth login --endpoint $(ENDPOINT) --bootstrap-token-file $(DEV_TOKEN) --out $(DEV_OPERATOR)

psql: ## Open psql against the dev database
	docker compose exec postgres psql -U witself -d witself

build: ## Build every ./cmd/... binary into ./bin, including the server and worker
	@mkdir -p bin
	go build -o bin/ ./cmd/...

test: ## Run the Go tests
	go test ./...

rehearse-migrations: ## Rehearse store migrations in disposable capped PostgreSQL (set REHEARSAL_ARGS)
	GOROOT="$$(go env GOROOT)" bash scripts/rehearse-store-migrations.sh $(REHEARSAL_ARGS)

dashboard-acceptance: ## Run the release's headless Agent Console acceptance on this host (Node 22)
	@set -eu; \
		dashboard_acceptance_tmp="$$(mktemp -d "$${TMPDIR:-/tmp}/witself-dashboard-acceptance.XXXXXX")"; \
		trap 'rm -rf "$$dashboard_acceptance_tmp"' EXIT HUP INT TERM; \
		dashboard_acceptance_exe="$$(go env GOEXE)"; \
		go build -o "$$dashboard_acceptance_tmp/witself$$dashboard_acceptance_exe" ./cmd/witself; \
		go build -o "$$dashboard_acceptance_tmp/dashboard-stub-cell$$dashboard_acceptance_exe" ./internal/dashboard/cmd/dashboard-stub-cell; \
		npm --prefix scripts/dashboard-acceptance ci; \
		(cd scripts/dashboard-acceptance && node --test && \
			if [ "$$(go env GOOS)" = linux ]; then \
				npx playwright install --with-deps chromium; \
			else \
				npx playwright install chromium; \
			fi && npm run test:browser); \
		rm -rf evidence/dashboard-acceptance; \
		node scripts/dashboard-acceptance/run.mjs \
			--witself "$$dashboard_acceptance_tmp/witself$$dashboard_acceptance_exe" \
			--stub-cell "$$dashboard_acceptance_tmp/dashboard-stub-cell$$dashboard_acceptance_exe" \
			--out "$(DASHBOARD_ACCEPTANCE_OUT)"

test-integration: db-up ## Run the PostgreSQL-backed store tests in a disposable database
	bash scripts/run-store-integration.sh "$(STORE_TEST_TIMEOUT)"

test-memory-cloud-conformance: ## Run the opt-in 3x3 memory/account-move rehearsal or certification
	WITSELF_MEMORY_CLOUD_CONFORMANCE=1 go test ./internal/store \
		-run '^TestNarrativeMemoryManagedCloudConformance$$' -count=1 -v -timeout 90m

test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY := 1
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_RESULTS := $(MEMORY_LOAD_QUALITY_RESULTS)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_SEED := $(MEMORY_LOAD_QUALITY_SEED)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_NOISE_MEMORIES := $(MEMORY_LOAD_QUALITY_NOISE)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_QUERY_ITERATIONS := $(MEMORY_LOAD_QUALITY_ITERATIONS)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_CONCURRENCY := $(MEMORY_LOAD_QUALITY_CONCURRENCY)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_RELEASE := $(MEMORY_LOAD_QUALITY_RELEASE)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_COMMIT := $(MEMORY_LOAD_QUALITY_COMMIT)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_PROVIDER := $(MEMORY_LOAD_QUALITY_PROVIDER)
test-memory-load-quality: export WITSELF_MEMORY_LOAD_QUALITY_HARDWARE_TIER := $(MEMORY_LOAD_QUALITY_HARDWARE)
test-memory-load-quality: ## Run the opt-in deterministic PostgreSQL memory load/quality baseline
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryLoadQualityPostgres$$' \
			-count=1 -v -timeout 30m
	@printf 'sanitized result: %s\n' "$$WITSELF_MEMORY_LOAD_QUALITY_RESULTS"

test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD := 1
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_RESULTS := $(MEMORY_CURATION_LOAD_RESULTS)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_SEED := $(MEMORY_CURATION_LOAD_SEED)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_COALESCING_REQUESTS := $(MEMORY_CURATION_LOAD_COALESCING_REQUESTS)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_CLAIM_REQUESTS := $(MEMORY_CURATION_LOAD_CLAIM_REQUESTS)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_CLAIM_WORKERS := $(MEMORY_CURATION_LOAD_CLAIM_WORKERS)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_PAGING_CARDINALITIES := $(MEMORY_CURATION_LOAD_PAGING_CARDINALITIES)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_PAGE_SIZE := $(MEMORY_CURATION_LOAD_PAGE_SIZE)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_CHAIN_BACKLOG := $(MEMORY_CURATION_LOAD_CHAIN_BACKLOG)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_CHAIN_CAP := $(MEMORY_CURATION_LOAD_CHAIN_CAP)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_LEASE_CYCLES := $(MEMORY_CURATION_LOAD_LEASE_CYCLES)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_MAX_ATTEMPTS := $(MEMORY_CURATION_LOAD_MAX_ATTEMPTS)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_RELEASE := $(MEMORY_CURATION_LOAD_RELEASE)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_COMMIT := $(MEMORY_CURATION_LOAD_COMMIT)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_PROVIDER := $(MEMORY_CURATION_LOAD_PROVIDER)
test-memory-curation-load: export WITSELF_MEMORY_CURATION_LOAD_HARDWARE_TIER := $(MEMORY_CURATION_LOAD_HARDWARE)
test-memory-curation-load: ## Run the opt-in deterministic PostgreSQL memory-curation load/lifecycle harness
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryCurationLoadPostgres$$' \
			-count=1 -v -timeout 12m
	@printf 'sanitized result: %s\n' "$$WITSELF_MEMORY_CURATION_LOAD_RESULTS"

test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD := 1
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_RESULTS := $(MEMORY_RECALL_LOAD_RESULTS)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_SEED := $(MEMORY_RECALL_LOAD_SEED)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_CARDINALITIES := $(MEMORY_RECALL_LOAD_CARDINALITIES)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_QUERY_ITERATIONS := $(MEMORY_RECALL_LOAD_QUERY_ITERATIONS)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_CONCURRENCY := $(MEMORY_RECALL_LOAD_CONCURRENCY)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_VECTOR_DIMENSIONS := $(MEMORY_RECALL_LOAD_VECTOR_DIMENSIONS)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_VECTOR_COVERAGE_PERCENTAGES := $(MEMORY_RECALL_LOAD_VECTOR_COVERAGE_PERCENTAGES)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_PAGINATION_LIMIT := $(MEMORY_RECALL_LOAD_PAGINATION_LIMIT)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_RESULT_BUDGET := $(MEMORY_RECALL_LOAD_RESULT_BUDGET)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_RELEASE := $(MEMORY_RECALL_LOAD_RELEASE)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_COMMIT := $(MEMORY_RECALL_LOAD_COMMIT)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_PROVIDER := $(MEMORY_RECALL_LOAD_PROVIDER)
test-memory-recall-load: export WITSELF_MEMORY_RECALL_LOAD_HARDWARE_TIER := $(MEMORY_RECALL_LOAD_HARDWARE)
test-memory-recall-load: ## Run the opt-in deterministic PostgreSQL memory-recall load/quality harness
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryRecallLoadPostgres$$' \
			-count=1 -v -timeout 12m
	@if [ -n "$$WITSELF_MEMORY_RECALL_LOAD_RESULTS" ]; then \
		printf 'sanitized result: %s\n' "$$WITSELF_MEMORY_RECALL_LOAD_RESULTS"; \
	else \
		printf 'sanitized result: pid-scoped path reported by the harness\n'; \
	fi

test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD := 1
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_PROFILE := $(MEMORY_ARCHIVE_LOAD_PROFILE)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_TIMEOUT := $(MEMORY_ARCHIVE_LOAD_TIMEOUT)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_PHASE := $(MEMORY_ARCHIVE_LOAD_FOUNDER_PHASE)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_DIR := $(MEMORY_ARCHIVE_LOAD_FOUNDER_DIR)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_TRANSCRIPT_ENTRIES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_TRANSCRIPT_ENTRIES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_EMAILS := $(MEMORY_ARCHIVE_LOAD_FOUNDER_EMAILS)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_EMAIL_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_EMAIL_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_MEMORIES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_MEMORIES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_DECODE := $(MEMORY_ARCHIVE_LOAD_FOUNDER_DECODE)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_FAKE_CGROUP_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_FAKE_CGROUP_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_EXPECT_CGROUP_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_EXPECT_CGROUP_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_TOTAL_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_TOTAL_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_LIVE_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_GO_LIVE_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_ANON_BYTES := $(MEMORY_ARCHIVE_LOAD_FOUNDER_MAX_ANON_BYTES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_RESULTS := $(MEMORY_ARCHIVE_LOAD_RESULTS)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_SEED := $(MEMORY_ARCHIVE_LOAD_SEED)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_CARDINALITIES := $(MEMORY_ARCHIVE_LOAD_CARDINALITIES)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_VERSIONS_PER_MEMORY := $(MEMORY_ARCHIVE_LOAD_VERSIONS_PER_MEMORY)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_EVIDENCE_PER_MEMORY := $(MEMORY_ARCHIVE_LOAD_EVIDENCE_PER_MEMORY)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_RELATIONS_PER_MEMORY := $(MEMORY_ARCHIVE_LOAD_RELATIONS_PER_MEMORY)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_TAGS_PER_VERSION := $(MEMORY_ARCHIVE_LOAD_TAGS_PER_VERSION)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_TRANSCRIPT_SHARE_PERCENT := $(MEMORY_ARCHIVE_LOAD_TRANSCRIPT_SHARE_PERCENT)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_TRANSCRIPT_ENTRIES_PER_SELECTED_MEMORY := $(MEMORY_ARCHIVE_LOAD_TRANSCRIPT_ENTRIES_PER_SELECTED_MEMORY)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_VECTOR_DIMENSIONS := $(MEMORY_ARCHIVE_LOAD_VECTOR_DIMENSIONS)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_RELEASE := $(MEMORY_ARCHIVE_LOAD_RELEASE)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_COMMIT := $(MEMORY_ARCHIVE_LOAD_COMMIT)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_PROVIDER := $(MEMORY_ARCHIVE_LOAD_PROVIDER)
test-memory-archive-load: export WITSELF_MEMORY_ARCHIVE_LOAD_HARDWARE_TIER := $(MEMORY_ARCHIVE_LOAD_HARDWARE)
test-memory-archive-load: ## Run the opt-in deterministic whole-account archive round-trip harness
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryArchiveLoadPostgres$$' \
			-count=1 -v -timeout $(MEMORY_ARCHIVE_LOAD_TIMEOUT)
	@if [ -n "$$WITSELF_MEMORY_ARCHIVE_LOAD_RESULTS" ]; then \
		printf 'sanitized result: %s\n' "$$WITSELF_MEMORY_ARCHIVE_LOAD_RESULTS"; \
	else \
		printf 'sanitized result: pid-scoped path reported by the harness\n'; \
	fi

test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD := 1
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_RESULTS := $(MEMORY_CONCURRENCY_LOAD_RESULTS)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_SEED := $(MEMORY_CONCURRENCY_LOAD_SEED)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_ACCOUNTS := $(MEMORY_CONCURRENCY_LOAD_ACCOUNTS)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_REALMS_PER_ACCOUNT := $(MEMORY_CONCURRENCY_LOAD_REALMS_PER_ACCOUNT)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_AGENTS_PER_REALM := $(MEMORY_CONCURRENCY_LOAD_AGENTS_PER_REALM)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_SEED_MEMORIES_PER_AGENT := $(MEMORY_CONCURRENCY_LOAD_SEED_MEMORIES_PER_AGENT)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_WORKERS_PER_AGENT := $(MEMORY_CONCURRENCY_LOAD_WORKERS_PER_AGENT)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_OPERATIONS_PER_WORKER := $(MEMORY_CONCURRENCY_LOAD_OPERATIONS_PER_WORKER)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_ISOLATION_ITERATIONS := $(MEMORY_CONCURRENCY_LOAD_ISOLATION_ITERATIONS)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_CLAIM_WORKERS := $(MEMORY_CONCURRENCY_LOAD_CLAIM_WORKERS)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_RELEASE := $(MEMORY_CONCURRENCY_LOAD_RELEASE)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_COMMIT := $(MEMORY_CONCURRENCY_LOAD_COMMIT)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_PROVIDER := $(MEMORY_CONCURRENCY_LOAD_PROVIDER)
test-memory-concurrency-load: export WITSELF_MEMORY_CONCURRENCY_LOAD_HARDWARE_TIER := $(MEMORY_CONCURRENCY_LOAD_HARDWARE)
test-memory-concurrency-load: ## Run the opt-in concurrent-agent and tenant-isolation harness
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryConcurrencyLoadPostgres$$' \
			-count=1 -v -timeout 5h
	@if [ -n "$$WITSELF_MEMORY_CONCURRENCY_LOAD_RESULTS" ]; then \
		printf 'sanitized result: %s\n' "$$WITSELF_MEMORY_CONCURRENCY_LOAD_RESULTS"; \
	else \
		printf 'sanitized result: pid-scoped path reported by the harness\n'; \
	fi

test-memory-relevance: export WITSELF_MEMORY_RELEVANCE := 1
test-memory-relevance: export WITSELF_MEMORY_RELEVANCE_RESULTS := $(MEMORY_RELEVANCE_RESULTS)
test-memory-relevance: export WITSELF_MEMORY_RELEVANCE_RELEASE := $(MEMORY_RELEVANCE_RELEASE)
test-memory-relevance: export WITSELF_MEMORY_RELEVANCE_COMMIT := $(MEMORY_RELEVANCE_COMMIT)
test-memory-relevance: export WITSELF_MEMORY_RELEVANCE_PROVIDER := $(MEMORY_RELEVANCE_PROVIDER)
test-memory-relevance: export WITSELF_MEMORY_RELEVANCE_HARDWARE_TIER := $(MEMORY_RELEVANCE_HARDWARE)
test-memory-relevance: ## Measure the fixed synthetic lexical relevance corpus
	@test -n "$$WITSELF_TEST_DATABASE_URL" || { \
		echo "WITSELF_TEST_DATABASE_URL is required (use a dedicated test database principal)"; \
		exit 2; \
	}
	@go test ./internal/store -run '^TestNarrativeMemoryRelevancePostgres$$' \
			-count=1 -v -timeout 10m

feature-status: ## Regenerate the reviewed feature status scorecard
	go run ./internal/cmd/render-feature-status

plan-contract: ## Generate the Worker plan validator contract from the Go catalog
	go run ./internal/plans/cmd/export-contract

gitops-cell-values: ## Generate per-cell GitOps values overlays from cell config
	bash scripts/gitops-cell-values.sh --write

check-go-mod-tidy: ## Verify both Go modules are tidy without modifying them
	go mod tidy -diff
	cd infra/pulumi && go mod tidy -diff

govulncheck: ## Scan the root Go module with the CI-pinned vulnerability scanner
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

security-scan: ## On-demand vulnerability scan (network; not part of check)
	bash scripts/security-scan.sh all

check-cell-secrets: ## Reject plaintext or invalid cell Secret artifacts without a decryption identity
	bash scripts/cell-secrets.sh check

check-postgres-backup-image: ## Build and smoke-test the backup image; Docker is mandatory in CI
	bash scripts/test-postgres-backup-image-check.sh
	bash scripts/check-postgres-backup-image.sh

check-postgres-image-mirror: ## Verify digest-preserving local copies; Skopeo is mandatory in CI
	bash scripts/test-postgres-image-mirror-check.sh
	bash scripts/check-postgres-image-mirror.sh

check-local: ## Fetch and select the required local pre-push checks
	node scripts/check-local.mjs

check-localcell-stream: ## Check Local Cell test results with the CI JSON checker and regressions
	bash scripts/check-localcell-stream.sh
	bash scripts/test-check-localcell-stream.sh

check-node-selftests: ## Run every repository-root Node self-test the workflow steps name, read from the workflows
	bash scripts/check-node-selftests.sh

check-static: ## Run local ShellCheck/actionlint and their hermetic regression checks
	bash scripts/check-static-local.sh
	bash scripts/test-check-static-local.sh
	bash scripts/test-lint-proxy.sh
	bash scripts/test-check-gate.sh
	bash scripts/test-check-gate-make.sh

check-docs: ## Check audited research documents and any affected index contract
	node --test scripts/check-docs.test.mjs scripts/run-docs-check.test.mjs
	node scripts/run-docs-check.mjs

check-product-site: ## Check brochure output, indexing, screenshots, and deployment without publishing
	node web/product/check.mjs

check-apple: ## Check the WitSelf iPhone and iPad app; with Xcode, build it and run its UI tests
	bash scripts/test-check-apple.sh
	bash scripts/check-apple.sh

# check runs check-infra beside its Go phase through scripts/check-gate.py where
# that script can supervise both sides: on Linux, with python3 on the path and
# GNU make 4 or newer, CHECK_INFRA_SERIAL unset or empty, MAKE make's own, and
# none of the modes -n, -q, -t or -i. Anywhere else check runs the serial recipe,
# check-infra last. The system, python3, make's version and the switch are read
# when make reads this file. The modes, which a later makefile, --eval string or
# MAKEFILES entry can still add, are read again when check's recipe is expanded,
# and the flag variables and MAKE count only with the origin make gives them.
# No flag, and no variable set on the command line or in the environment, turns
# the overlap on where these say off. Make code evaluated into this file (an
# --eval string, a MAKEFILES entry, a makefile that includes this one) can change
# anything here, as it can redefine check itself.
override CHECK_GATE_FLAGS = $(firstword -$(MAKEFLAGS))$(filter-out --% -I% -j% -l% -O%,$(firstword $(MFLAGS)))
override CHECK_GATE_ORIGINS = $(subst $() ,-,$(origin MAKEFLAGS):$(origin MFLAGS):$(origin MAKE_VERSION):$(origin MAKE))
override CHECK_GATE_NOW = $(strip $(if $(filter file:environment:default:default,$(CHECK_GATE_ORIGINS)),$(foreach f,n q t i,$(findstring $f,$(CHECK_GATE_FLAGS))),origin))
override CHECK_GATE_OVERLAP :=
ifeq ($(strip $(CHECK_INFRA_SERIAL))$(CHECK_GATE_NOW),)
ifeq ($(filter 0 1 2 3,$(firstword $(subst ., ,$(MAKE_VERSION)) 0)),)
ifeq ($(shell uname -s 2>/dev/null; command -v python3 >/dev/null 2>&1 && echo python3 || :),Linux python3)
override CHECK_GATE_OVERLAP := 1
endif
endif
endif
# Non-empty where check's recipe is expanded: run the serial lines.
override CHECK_GATE_SERIAL = $(if $(CHECK_GATE_OVERLAP),$(CHECK_GATE_NOW),serial)

# The Go phase of check, written once: the serial recipe runs these two lines in
# place, and the private target check-go-phase runs exactly them.
override CHECK_GO_STREAM = $(MAKE) check-localcell-stream
# No job control: the Go test job stays in the shell's process group. With more than one worker, after INT, TERM or HUP the shell waits up to 5s for the job and drops the allocation only once it has ended, else keeps it.
override CHECK_GO_RACE = exec bash -c 'coverage_dir=; cleanup() { if [[ -z $$coverage_dir ]]; then return 0; fi; if [[ -x $$coverage_dir/storealloc ]] && ! (trap "" INT TERM HUP; exec "$$coverage_dir/storealloc" drop -dir "$$coverage_dir"); then printf "store-allocation: cleanup kept %s\n" "$$coverage_dir" >&2; return 1; fi; rm -rf -- "$$coverage_dir"; return 0; }; ended() { local i=0; while [[ -n $$! ]] && kill -0 "$$!" 2>/dev/null; do if [[ $$i -ge 50 ]]; then return 1; fi; sleep 0.1; i=$$((i + 1)); done; return 0; }; release() { if [[ "$(STORE_TEST_WORKERS)" == 1 ]] || ended; then cleanup; return $$?; fi; printf "store-allocation: cleanup kept %s\n" "$$coverage_dir" >&2; return 1; }; reraise() { trap - "$$1"; kill -s "$$1" "$$$$"; exit 1; }; finish() { status=$$?; trap - EXIT; interruption=; trap "interruption=INT" INT; trap "interruption=TERM" TERM; trap "interruption=HUP" HUP; release || { if [[ $$status -eq 0 ]]; then status=1; fi; }; if [[ -n $$interruption ]]; then reraise "$$interruption"; fi; exit "$$status"; }; interrupted() { trap - EXIT; trap "" INT TERM HUP; release; reraise "$$1"; }; trap finish EXIT; trap "interrupted INT" INT; trap "interrupted TERM" TERM; trap "interrupted HUP" HUP; coverage_dir=$$(mktemp -d /tmp/witself-check-go.XXXXXX) || exit $$?; { trap - INT QUIT; go build -o "$$coverage_dir/storetest" ./internal/tools/storetest >/dev/null 2>&1 || { printf "%s\n" "store-runner: FAIL build failed" >&2; exit 1; }; go build -o "$$coverage_dir/storealloc" ./internal/tools/storealloc >/dev/null 2>&1 || { printf "%s\n" "store-allocation: FAIL build failed" >&2; exit 1; }; converter=$$(go tool -n test2json 2>/dev/null); if [[ $$? -ne 0 || $$converter != /* || ! -f $$converter || ! -x $$converter ]]; then printf "%s\n" "store-runner: FAIL test2json resolution failed" >&2; exit 1; fi; parts_args=; if [[ "$(LOCALCELL_TEST_PARTS)" != 1 ]]; then part=1; while bash scripts/ci-localcell-tests.sh "$$part" "$(LOCALCELL_TEST_PARTS)" >>"$$coverage_dir/localcell-parts" || exit $$?; [[ $$part != "$(LOCALCELL_TEST_PARTS)" ]]; do part=$$((part + 1)); done; parts_args=" -parts \"$$coverage_dir/localcell-parts\""; fi; "$$coverage_dir/storealloc" create -dir "$$coverage_dir" -workers "$(STORE_TEST_WORKERS)" || exit $$?; allocation_args=; if [[ -f $$coverage_dir/allocation ]]; then allocation_args=" -allocation \"$$coverage_dir/allocation\""; fi; export WITSELF_STORE_TEST_LEDGER="$$coverage_dir/store-ledger.txt"; exec go test ./... -race -shuffle=on -timeout=$(STORE_TEST_TIMEOUT) -covermode=atomic -coverprofile="$$coverage_dir/coverage.out" -exec "\"$$coverage_dir/storetest\" -converter \"$$converter\" -workers \"$(STORE_TEST_WORKERS)\"$$allocation_args$$parts_args"; } <&0 & wait "$$!" || exit $$?; bash scripts/check-store-ledger.sh "$$coverage_dir/store-ledger.txt"'

check: ## Run the full application gate set (see CLAUDE.md for the brochure, docs and app lanes)
	bash scripts/check-conflict-markers.sh
	bash scripts/test-conflict-markers.sh
	$(MAKE) check-static
	$(MAKE) check-docs
	$(MAKE) check-cell-secrets
	$(MAKE) check-postgres-backup-image
	$(MAKE) check-go-mod-tidy
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt needs to run on:"; echo "$$unformatted"; exit 1; \
	fi
	go vet ./...
	go vet -tags signup_b2_acceptance ./cmd/witself/
	go build ./...
	+$(if $(CHECK_GATE_SERIAL),$(CHECK_GO_STREAM),python3 scripts/check-gate.py "$(MAKE)" check-go-phase check-infra)
	$(if $(CHECK_GATE_SERIAL),$(CHECK_GO_RACE))
	WITSELF_TEST_REQUIRE_PEAK_MEMORY=1 go test ./internal/store -run '^TestImportPeakMemory$$' -count=1 -v -timeout=15m
	WITSELF_TEST_REQUIRE_PEAK_MEMORY=1 go test ./internal/export -run '^TestReadPeakMemory$$' -count=1 -v -timeout=15m
	WITSELF_TEST_REQUIRE_PEAK_MEMORY=1 go test ./internal/store -run '^(TestImportEntryIndexBytes|TestImportStateMemoryPostgres)$$' -count=1 -v -timeout=40m
	GOPROXY="file://$(shell go env GOMODCACHE)/cache/download,$(shell go env GOPROXY)" go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...
	# Keep Windows scope aligned with the golangci-lint step in .github/workflows/ci.yml.
	GOPROXY="file://$(shell go env GOMODCACHE)/cache/download,$(shell go env GOPROXY)" go run -exec "sh -c 'GOOS=windows GOARCH=amd64 exec \"\$$@\"' sh" github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./cmd/... ./internal/localcell/... ./internal/dashboard/... ./internal/listenerdiagnostic/... ./internal/local/... ./internal/memorycurator/... ./internal/memoryhydration/... ./internal/processtree/... ./internal/runtimeconfig/... ./internal/secretclient/... ./internal/tools/capturemix/... ./internal/tools/localcellharness/... ./internal/transcriptcapture/...
	$(MAKE) govulncheck
	$(if $(CHECK_GATE_SERIAL),$(MAKE) check-infra)
	@echo "check: all gates green"

# Private: the Go phase of check, which scripts/check-gate.py runs beside check-infra.
check-go-phase:
	+$(CHECK_GO_STREAM)
	$(CHECK_GO_RACE)

check-infra: ## Gates for nested Pulumi plus the isolated Cloudflare Workers
	bash scripts/test-build-postgres16-linux.sh
	bash scripts/test-component-set-release.sh
	bash scripts/test-component-set-workflow.sh
	$(MAKE) check-postgres-image-mirror
	go test ./internal/plans -run '^TestWorkerPlanContract'
	cd infra/pulumi && go vet ./...
	cd infra/pulumi && go build ./...
	cd infra/pulumi && go test ./...
	cd infra/pulumi && GOPROXY="file://$(shell go env GOMODCACHE)/cache/download,$(shell go env GOPROXY)" go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...
	npm --prefix infra/cloudflare/agent-email test
	npm --prefix infra/cloudflare/agent-email run bundle:check
	npm --prefix infra/cloudflare/agent-email-send test
	npm --prefix infra/cloudflare/agent-email-send run bundle:check
	npm --prefix infra/cloudflare/support-email-intake ci
	npm --prefix infra/cloudflare/support-email-intake test
	npm --prefix infra/cloudflare/support-email-intake run bundle:check
	bash scripts/test-agent-email-cell-operation.sh
	bash scripts/test-agent-email-receipt-proof.sh
	bash scripts/test-agent-email-cell-smoke.sh
	npm --prefix infra/cloudflare/control-plane test
	npm --prefix infra/cloudflare/control-plane run bundle:check
	bash scripts/test-helm-rollout.sh
	bash scripts/test-cell-secrets.sh
	bash scripts/test-copy-cell-secrets.sh
	bash scripts/gitops-cell-values.sh --check
	bash scripts/test-gitops-cell-values.sh
	WITSELF_ROLL_STATES_JOBS=$(WITSELF_ROLL_STATES_JOBS) bash scripts/test-cell-roll-states.sh
	bash scripts/test-fetch-test-postgresql-chart.sh
	bash scripts/test-roll-cell-gate.sh
	bash scripts/test-roll-train.sh
	bash scripts/test-release-ops.sh
	bash scripts/test-nearest-application-run.sh
	bash scripts/test-goreleaser-product-tags.sh
	bash scripts/test-rehearse-store-migrations.sh
	bash scripts/test-run-store-integration.sh
	bash scripts/test-ci-go-rest-packages.sh
	bash scripts/test-ci-localcell-tests.sh
	bash scripts/test-ci-store-step.sh
	bash scripts/test-memory-load-quality-workflow.sh
	bash scripts/test-provider-contract-workflow.sh
	bash scripts/test-check-store-ledger.sh
	$(MAKE) check-node-selftests
	bash scripts/test-workflow-runner-labels.sh
	bash scripts/test-security-scan.sh
	bash scripts/test-security-scan-images.sh
	bash scripts/test-security-scan-issue.sh
	bash scripts/test-security-scan-workflow.sh
	bash scripts/test-billing-transition-rollout-preflight.sh
	bash scripts/test-capture-billing-rollout-inventory.sh
	bash scripts/test-fetch-monitoring-test-assets.sh
	bash scripts/test-check-chart-schemas.sh
	bash scripts/test-monitoring-rollout.sh
	bash scripts/test-monitoring-alert-canary.sh
	bash scripts/test-avatar-acceptance.sh
	bash scripts/test-collaboration-canary.sh
	@echo "check-infra: infra gates green"
