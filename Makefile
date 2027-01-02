include scripts/.env

UNAME_S := $(shell uname -s)

identity={"identity": {"org_id": "3340851", "type": "System", "auth_type": "cert-auth", "system": {"cn": "1b36b20f-7fa0-4454-a6d2-008294e06378", "cert_type": "system"}, "internal": {"org_id": "3340851", "auth_time": 6300}}}
ifeq ($(UNAME_S),Darwin)
    b64_identity=$(shell echo '${identity}' | base64)
else
    b64_identity=$(shell echo '${identity}' | base64 -w 0 -)
endif

ros_ocp_msg='{"request_id": "uuid1234", "b64_identity": "test", "metadata": {"org_id": "3340851", "source_id": "111", "cluster_uuid": "1b36b20f-7fa0-4454-a6d2-008294e06378", "cluster_alias": "name222"}, "files": ["http://localhost:8888/ros-ocp-usage.csv"]}'
ros_ocp_msg_24Hrs='{"request_id": "uuid1234", "b64_identity": "test", "metadata": {"org_id": "3340851", "source_id": "111", "cluster_uuid": "1b36b20f-7fa0-4454-a6d2-008294e06378", "cluster_alias": "name222"}, "files": ["http://localhost:8888/ros-ocp-usage-24Hrs.csv"]}'
ros_ocp_namespace_msg='{"request_id": "uuid1234", "b64_identity": "test", "metadata": {"org_id": "3340851", "source_id": "111", "cluster_uuid": "1b36b20f-7fa0-4454-a6d2-008294e06378", "cluster_alias": "name222"}, "files": ["http://localhost:8888/ros_ocp_namespace.csv"]}'
file=./scripts/samples/cost-mgmt.tar.gz
CSVfile=./scripts/samples/ros-ocp-usage.csv
CSVfile_name_tuple := $(subst /, ,$(CSVfile:%=%))
CSVfile_name := $(word 4,$(CSVfile_name_tuple))
INGRESS_PORT ?= 3000

ifdef env
	short_env=$(shell echo '${env}' | cut -d'-' -f2)
	server=$(shell oc get clowdenvironments env-ephemeral-${short_env} -o=jsonpath='{.status.hostname}')
	username=$(shell oc get secret env-ephemeral-${short_env}-keycloak -n ephemeral-${short_env} -o=jsonpath='{.data.defaultUsername}' | base64 -d)
	password=$(shell oc get secret env-ephemeral-${short_env}-keycloak -n ephemeral-${short_env} -o=jsonpath='{.data.defaultPassword}' | base64 -d)
	auth_header=$(shell echo -n '${username}:${password}' | base64)
	minio_accessKey=$(shell oc get secret env-ephemeral-${short_env}-minio -o=jsonpath='{.data.accessKey}' | base64 -d)
	minio_secretKey=$(shell oc get secret env-ephemeral-${short_env}-minio -o=jsonpath='{.data.secretKey}' | base64 -d)
endif

LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
ifeq (,$(wildcard $(LOCALBIN)))
	@echo "🤖 Ensuring $(LOCALBIN) is available"
	mkdir -p $(LOCALBIN)
	@echo "✅ Done"
endif

.PHONY: golangci-lint
GOLANGCILINT := $(LOCALBIN)/golangci-lint
GOLANGCI_URL := https://golangci-lint.run/install.sh
start_date := 1970-01-01
GOLANGCI_VERSION := v2.16.0
GOLANGCI_VERSION_NUMBER := $(patsubst v%,%,$(GOLANGCI_VERSION))

golangci-lint: $(LOCALBIN)
	@set -e; \
	expected='$(GOLANGCI_VERSION_NUMBER)'; \
	current="$$($(GOLANGCILINT) --version 2>/dev/null | sed -n 's/.*version \([0-9][0-9.]*\).*/\1/p')"; \
	if [ "$$current" != "$$expected" ]; then \
		echo "📥 Downloading golangci-lint $(GOLANGCI_VERSION) (found $${current:-none})"; \
		curl -sSfL $(GOLANGCI_URL) | sh -s -- -b $(LOCALBIN) $(GOLANGCI_VERSION); \
	fi; \
	installed="$$($(GOLANGCILINT) --version 2>/dev/null | sed -n 's/.*version \([0-9][0-9.]*\).*/\1/p')"; \
	if [ "$$installed" != "$$expected" ]; then \
		echo "❌ golangci-lint version mismatch: expected $$expected, got $${installed:-none}" >&2; \
		exit 1; \
	fi; \
	echo "✅ Using golangci-lint $$installed"


.PHONY: install-golang-migrate-cli-tool
install-golang-migrate-cli-tool: $(LOCALBIN)
	curl -L https://github.com/golang-migrate/migrate/releases/download/v4.15.2/migrate.linux-amd64.tar.gz | tar xvz -C $(LOCALBIN) migrate


.PHONY: db-migrate
db-migrate:
	go run rosocp.go db migrate up

.PHONY: run-processor
run-processor:
	PROMETHEUS_PORT=5005 go run rosocp.go start processor

.PHONY: run-api-server
run-api-server:
	PROMETHEUS_PORT=5007 go run rosocp.go start api

LDFLAGS ?= -s -w

# #1239: PLUGINS takes registry names (cluster-quota,vm) and PLUGIN_TAGS takes
# Go build tags (ros_plugins_minimal,ros_plugin_vm). Both are normalized and
# validated by the same helper the image workflows use, so an unknown name
# fails before the compiler sees a partial build set. Empty means today's full
# build, byte-identical.
PLUGINS ?=
PLUGIN_TAGS ?=

.PHONY: plugin-tags
plugin-tags: ## Resolve PLUGINS=/PLUGIN_TAGS= to the validated space-separated build tags
	@if [ -z "$(strip $(PLUGINS)$(PLUGIN_TAGS))" ]; then \
		:; \
	elif [ -n "$(strip $(PLUGINS))" ] && [ -n "$(strip $(PLUGIN_TAGS))" ]; then \
		echo "set only one of PLUGINS= or PLUGIN_TAGS= (both were provided)" >&2; exit 2; \
	elif [ -n "$(strip $(PLUGINS))" ]; then \
		./scripts/expected_plugin_set.sh --make-tags '$(PLUGINS)'; \
	else \
		./scripts/expected_plugin_set.sh --normalize-tags '$(PLUGIN_TAGS)'; \
	fi

.PHONY: build
build: ## Build rosocp (CGO required: confluent-kafka-go); PLUGINS= or PLUGIN_TAGS= selects the compiled plugin set
	@set -e; \
	if [ -z "$(strip $(PLUGINS)$(PLUGIN_TAGS))" ]; then \
		tags=""; \
	elif [ -n "$(strip $(PLUGINS))" ] && [ -n "$(strip $(PLUGIN_TAGS))" ]; then \
		echo "set only one of PLUGINS= or PLUGIN_TAGS= (both were provided)" >&2; exit 2; \
	elif [ -n "$(strip $(PLUGINS))" ]; then \
		tags="$$(./scripts/expected_plugin_set.sh --make-tags '$(PLUGINS)')"; \
	else \
		tags="$$(./scripts/expected_plugin_set.sh --normalize-tags '$(PLUGIN_TAGS)')"; \
	fi; \
	if [ -n "$$tags" ]; then set -- -tags "$$tags"; else set --; fi; \
	CGO_ENABLED=1 go build -ldflags="$(LDFLAGS)" "$$@" -o bin/rosocp rosocp.go

# Injected only by make robne. go test / go build keep the source default "devel".
ROBNE_VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo devel)

.PHONY: robne
robne: ## Build the standalone robne CLI (Phase 1+2a, CGO_ENABLED=0)
	CGO_ENABLED=0 go build -ldflags="$(LDFLAGS) -X main.version=$(ROBNE_VERSION)" -o bin/robne ./cmd/robne

.PHONY: robne-release-version
robne-release-version: ## Print the release version computed from HEAD (#877; no side effects)
	@./scripts/robne-release-version.sh

# Tag HEAD as a robne release and push the tag; GitHub Actions (release-robne.yml)
# then builds and publishes the binaries. One commit = one immutable release: an
# existing tag fails loudly here — delete tag and release first to re-release.
# Before tagging, the guard refuses when the previous tag never published its
# release (#1107): its commits would otherwise fall out of the release history.
ROBNE_RELEASE_REMOTE ?= pgarciaq
.PHONY: robne-release
robne-release: ## Tag HEAD with the robne release version and push the tag (#877)
	@v=$$(./scripts/robne-release-version.sh) && \
		./scripts/robne-release-guard.sh && \
		git tag "robne-$$v" && \
		git push $(ROBNE_RELEASE_REMOTE) "robne-$$v" && \
		echo "robne-release: pushed robne-$$v; release-robne.yml builds and publishes it"

# The nightly release used to encode its decisions in a scheduled prompt, where
# no test could reach them. The preflight prints one verdict and the exit code
# says what it means: 0 cut, 10 skip (nothing to do), 2 stop (needs a human).
# See .opencode/skills/cut-robne-cli-release/SKILL.md for the procedure.
.PHONY: robne-release-preflight
robne-release-preflight: ## Verdict for an unattended robne release: cut / skip / stop (#1143)
	@./scripts/robne-release-check.sh

# "Tag pushed" is not "release published"; this waits for release-robne.yml and
# then asserts the release object and the assets SHA256SUMS promises.
.PHONY: robne-release-verify
robne-release-verify: ## Wait for a robne tag's publish run, then verify the release (#1143)
	@test -n "$(TAG)" || { echo "robne-release-verify: TAG=<robne-0.x.y-z-sha7> is required"; exit 2; }
	@./scripts/robne-release-verify.sh "$(TAG)"

.PHONY: man
man: ## Generate robne manpages + markdown docs into docs/man (#703; commit the result)
	go run ./cmd/robne man --out docs/man/man1 --markdown-out docs/man/markdown

.PHONY: man-check
man-check: ## Fail when committed docs/man drifted from the command tree (#703)
	@tmp=$$(mktemp -d); \
	trap 'rm -rf $$tmp' EXIT; \
	go run ./cmd/robne man --out $$tmp/man1 --markdown-out $$tmp/markdown >/dev/null || exit 1; \
	if ! diff -r docs/man/man1 $$tmp/man1 >/dev/null 2>&1; then \
		echo "man-check: docs/man/man1 is stale; run 'make man' and commit"; exit 1; \
	fi; \
	if ! diff -r docs/man/markdown $$tmp/markdown >/dev/null 2>&1; then \
		echo "man-check: docs/man/markdown is stale; run 'make man' and commit"; exit 1; \
	fi; \
	echo "man-check: docs/man is up to date with the command tree"

.PHONY: build-all
build-all: build robne ## Build rosocp and robne (not the docs site)

.PHONY: vendor-librobne-check
vendor-librobne-check: ## Fail if vendor librobne != go mod vendor from ./librobne (#510)
	./scripts/check-librobne-vendor.sh

.PHONY: lint
lint: golangci-lint
	$(GOLANGCILINT) run --timeout=3m ./...
	# Nested module is not part of parent ./...
	cd librobne && $(GOLANGCILINT) run --timeout=3m --config=../.golangci.yml ./...

.PHONY: test
RACE ?=
test: ## Run all tests (RACE=1 to enable the race detector)
	# Pre-run sweep (#1259): start from a bounded baseline — the suite leaks
	# ~22 testcontainers containers by design and the lab host's podman lock
	# pool can exhaust at ~2 unswept runs. Serial-use assumption: do not run
	# two suites concurrently (the sweep would remove a live run's containers).
	$(MAKE) test-reclaim
	# Nested module is not part of parent ./...
	go test -C librobne $(if $(RACE),-race) -count=1 ./...
	# -p=1 avoids testcontainers starvation when many integration tests spin up PostgreSQL in parallel.
	# -timeout=30m covers the full integration suite (~25m serial on typical CI runners).
	go test -v $(if $(RACE),-race) -count=1 -timeout=30m -p=1 ./...
	# Post-run sweep (#1259): remove this run's leaked containers so the next
	# run starts clean without anyone remembering to sweep.
	$(MAKE) test-reclaim

.PHONY: test-race
test-race: ## Run all tests with the race detector enabled
	# GOMAXPROCS=4 caps compiler parallelism; -race instrumentation makes the
	# Go compiler allocate ~2-3× more memory per package, and with the default
	# GOMAXPROCS (== NumCPU, often 16-22) cold-cache builds can exceed 25-35 GB
	# and OOM.  GOMAXPROCS=4 + -p=1 (already in the test target) keeps peak RSS
	# under ~8 GB.  Adjust GOMAXPROCS upward on machines with more RAM.
	GOMAXPROCS=4 $(MAKE) test RACE=1

.PHONY: test-short
test-short: ## Run unit tests only (skips Docker/testcontainers integration tests)
	go test -C librobne -short -count=1 ./...
	go test -short ./... -count=1

.PHONY: test-reclaim
test-reclaim: ## Reclaim leaked testcontainers containers AND volumes (the #902 leak-by-design sweep, #1259)
	# Containers leak one per test process (Ryuk cannot run under rootless
	# podman) and each carries a NAMED volume that podman rm -f does not
	# remove — ~2,000 orphaned volumes accumulated silently and ate the
	# podman lock pool (the real #902 lock mechanism; container counts alone
	# never explained the wall). Sweeping both keeps every cap healthy.
	# make test runs this before and after the suite; run it manually before
	# test-invocation-heavy work (build-tag matrices). Only testcontainers
	# objects are touched: containers by label, volumes by the 64-hex
	# testcontainers name pattern; in-use volumes (named working containers)
	# fail the removal harmlessly. No podman (CI runners): clean no-op.
	@if ! command -v podman >/dev/null 2>&1; then \
		echo "podman not available; nothing to reclaim"; exit 0; \
	fi; \
	ids=$$(podman ps -aq --filter label=org.testcontainers=true); \
	if [ -n "$$ids" ]; then \
		podman rm -f $$ids; \
	else \
		echo "no leaked testcontainers containers to reclaim"; \
	fi; \
	vols=$$(podman volume ls -q 2>/dev/null | grep -E '^[0-9a-f]{64}$$' || true); \
	if [ -n "$$vols" ]; then \
		echo "$$vols" | xargs podman volume rm 2>/dev/null || true; \
		echo "removed orphaned testcontainers volumes"; \
	else \
		echo "no orphaned testcontainers volumes to reclaim"; \
	fi

.PHONY: new-plugin
new-plugin: ## Scaffold a plugin: make new-plugin NAME=foo [PHASE=produce] [PRIORITY=50] [TRAITS=csv,terms] [DRY_RUN=1]
ifndef NAME
	$(error NAME is required (e.g. make new-plugin NAME=machineset))
endif
	go run ./cmd/newplugin -name "$(NAME)" \
		$(if $(PHASE),-phase "$(PHASE)",) \
		$(if $(PRIORITY),-priority "$(PRIORITY)",) \
		$(if $(TRAITS),-traits "$(TRAITS)",) \
		$(if $(filter 1 true TRUE yes YES,$(DRY_RUN)),-dry-run,)

MCCILINT := $(LOCALBIN)/mc
.PHONY: archive-to-minio
archive-to-minio:
ifdef env
	-oc expose svc env-${env}-minio -n ${env}
ifeq (,$(wildcard $(MCCILINT)))
	@ echo "📥 Downloading minio client"
    ifeq ($(UNAME_S),Darwin)
		curl https://dl.min.io/client/mc/release/darwin-amd64/mc --create-dirs -o $(MCCILINT)
    else
		curl https://dl.min.io/client/mc/release/linux-amd64/mc --create-dirs -o $(MCCILINT)
    endif
	chmod +x $(MCCILINT)
	@ echo "✅ Done"
endif
	bin/mc alias set myminio http://env-${env}-minio-${env}.apps.crc-eph.r9lp.p1.openshiftapps.com ${minio_accessKey} ${minio_secretKey}
	bin/mc cp ${CSVfile} myminio/insights-upload-perma/
	sleep 5
	$(eval SHAREURL=$(shell bin/mc share download --json myminio/insights-upload-perma/${CSVfile_name} | jq -r '.share'))
	$(eval KAFKAPOD=$(shell oc get pods -o custom-columns=POD:.metadata.name --no-headers -n ${env} | grep kafka))
	$(eval ros_ocp_msg_ephemeral = '{\"request_id\": \"uuid1234\", \"b64_identity\": \"test\", \"metadata\": {\"org_id\": \"3340851\", \"source_id\": \"111\", \"cluster_uuid\": \"222\", \"cluster_alias\": \"name222\"}, \"files\": [\"$(SHAREURL)\"]}')
	oc exec ${KAFKAPOD} -n ${env} -- /bin/bash -c "echo ${ros_ocp_msg_ephemeral} | /opt/kafka/bin/kafka-console-producer.sh --topic hccm.ros.events   --broker-list localhost:9092"
else
	@ echo "Env not defined"
endif

upload-msg-to-rosocp:
	echo ${ros_ocp_msg} | docker compose -f scripts/docker-compose.yml exec -T kafka kafka-console-producer --topic hccm.ros.events  --broker-list localhost:29092

upload-ns-msg-to-rosocp:
	echo ${ros_ocp_namespace_msg} | docker compose -f scripts/docker-compose.yml exec -T kafka kafka-console-producer --topic hccm.ros.events  --broker-list localhost:29092


upload-msg-to-rosocp-24Hrs:
	echo ${ros_ocp_msg_24Hrs} | docker compose -f scripts/docker-compose.yml exec -T kafka kafka-console-producer --topic hccm.ros.events  --broker-list localhost:29092


get-recommendations:
ifdef env
	$(eval APIPOD=$(shell oc get pods -o custom-columns=POD:.metadata.name --no-headers -n ${env} | grep ros-ocp-backend-api))
	oc exec ${APIPOD} -c ros-ocp-backend-api -n ${env} -- /bin/bash -c 'curl -v -H "X-Rh-Identity: ${b64_identity}" -H "x-rh-request_id: testtesttest" http://localhost:8000/api/cost-management/v1/recommendations/openshift?start_date=${start_date}' | python -m json.tool
else
	curl -v -H "x-rh-identity: ${b64_identity}" \
		 -H "x-rh-request_id: testtesttest" \
		 http://localhost:8000/api/cost-management/v1/recommendations/openshift?start_date=${start_date} | python -m json.tool
endif

get-ns-recommendations:
ifdef env
	$(eval APIPOD=$(shell oc get pods -o custom-columns=POD:.metadata.name --no-headers -n ${env} | grep ros-ocp-backend-api))
	oc exec ${APIPOD} -c ros-ocp-backend-api -n ${env} -- /bin/bash -c 'curl -v -H "X-Rh-Identity: ${b64_identity}" -H "x-rh-request_id: testtesttest" http://localhost:8000/api/cost-management/v1/recommendations/openshift/namespace?start_date=${start_date}' | python -m json.tool
else
	curl -v -H "x-rh-identity: ${b64_identity}" \
		 -H "x-rh-request_id: testtesttest" \
		 "http://localhost:8000/api/cost-management/v1/recommendations/openshift/namespace?start_date=${start_date}" | python -m json.tool
endif

get-openapi:
	curl -v -H "x-rh-identity: ${b64_identity}" -H "x-rh-request_id: testtesttest" http://localhost:8000/api/cost-management/v1/recommendations/openshift/openapi.json

# --- Container Image ---

IMAGE_NAME ?= ros-ocp-backend
IMAGE_TAG ?= latest
CONTAINER_RUNTIME ?= $(shell command -v podman 2>/dev/null || echo docker)

.PHONY: docker-build
docker-build: ## Build container image; PLUGINS= or PLUGIN_TAGS= selects the compiled plugin set
	@set -e; \
	if [ -z "$(strip $(PLUGINS)$(PLUGIN_TAGS))" ]; then \
		tags=""; \
	elif [ -n "$(strip $(PLUGINS))" ] && [ -n "$(strip $(PLUGIN_TAGS))" ]; then \
		echo "set only one of PLUGINS= or PLUGIN_TAGS= (both were provided)" >&2; exit 2; \
	elif [ -n "$(strip $(PLUGINS))" ]; then \
		tags="$$(./scripts/expected_plugin_set.sh --make-tags '$(PLUGINS)')"; \
	else \
		tags="$$(./scripts/expected_plugin_set.sh --normalize-tags '$(PLUGIN_TAGS)')"; \
	fi; \
	$(CONTAINER_RUNTIME) build --build-arg PLUGIN_TAGS="$$tags" -t $(IMAGE_NAME):$(IMAGE_TAG) .

.PHONY: docker-push
docker-push: ## Push container image (set IMAGE_REGISTRY)
ifdef IMAGE_REGISTRY
	$(CONTAINER_RUNTIME) tag $(IMAGE_NAME):$(IMAGE_TAG) $(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)
	$(CONTAINER_RUNTIME) push $(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)
else
	@echo "Set IMAGE_REGISTRY to push (e.g., make docker-push IMAGE_REGISTRY=quay.io/myuser)"
	@exit 1
endif

# --- Documentation ---

.PHONY: docs-install
docs-install: ## Install documentation dependencies (gomarkdoc, mkdocs-material, doc2go)
	go install github.com/princjef/gomarkdoc/cmd/gomarkdoc@latest
	go install go.abhg.dev/doc2go@v0.12.2
	pip install --quiet mkdocs-material mkdocs-section-index \
		mkdocs-git-revision-date-localized-plugin mkdocs-macros-plugin

.PHONY: docs-pdf-install
docs-pdf-install: docs-install ## Install pinned PDF book dependencies (WeasyPrint + mkdocs-to-pdf)
	pip install --quiet -r scripts/docs-pdf/requirements.txt
	@command -v mmdc >/dev/null 2>&1 || \
		echo "NOTE: install Mermaid CLI: npm install -g @mermaid-js/mermaid-cli@11.12.0"
	@command -v google-chrome-stable >/dev/null 2>&1 || \
	 command -v google-chrome >/dev/null 2>&1 || \
	 command -v chromium >/dev/null 2>&1 || \
		echo "NOTE: install Chrome/Chromium for mmdc (or set DOCS_PDF_CHROME)"

# #1239: cmd/docsgen links the internal/plugins aggregator, so a tag-bearing
# GOFLAGS would silently render a partial plugin matrix. Every docs target that
# reads the registry (the generator and the five guards) fails closed instead.
# The helper reads `go env GOFLAGS` because make's $(GOFLAGS) misses --tags
# forms, quoting, and settings persisted with `go env -w`.
DOCS_GOFLAGS_GUARD = @./scripts/check-docs-goflags.sh

.PHONY: docs-pdf-nav-check
docs-pdf-nav-check: ## Verify every mkdocs.yml nav page exists and every section has a PDF slug (#383)
	$(DOCS_GOFLAGS_GUARD)
	python3 scripts/docs_pdf_nav.py verify

.PHONY: docs-generate
docs-generate: ## Assemble docs-site/contributing.md and changelog.md from their repo-root sources (optional gomarkdoc via DOC_GENERATE_GOMARKDOC=1)
	$(DOCS_GOFLAGS_GUARD)
	./scripts/generate-docs.sh

.PHONY: docs-check-generated
docs-check-generated: ## Verify the generator does not overwrite committed docs-site pages, and Known Limitations is still the real page (#777)
	$(DOCS_GOFLAGS_GUARD)
	go run ./cmd/docsgen -check
	./scripts/check-generated-docs.sh

.PHONY: docs-check-rendered
docs-check-rendered: ## Verify the built Known Limitations page still carries the caveats table (#777)
	./scripts/check-generated-docs.sh --site-dir _site

.PHONY: docs-drift
docs-drift: ## Lightweight Class A docs footgun checks (tags default, plugin import files, Last verified)
	$(DOCS_GOFLAGS_GUARD)
	./scripts/check-docs-drift.sh

.PHONY: docs-sync-check
docs-sync-check: ## List known docs/ ↔ docs-site parallel pairs (DIFF expected for links/depth)
	$(DOCS_GOFLAGS_GUARD)
	./scripts/check-docs-sync.sh

.PHONY: docs-lint
docs-lint: ## Docs-site link/anchor/Class A/table-structure lint
	$(DOCS_GOFLAGS_GUARD)
	./scripts/check-docs-lint.sh

.PHONY: docs-lint-soft
docs-lint-soft: ## Same as docs-lint but always exit 0 (report-only)
	DOCS_LINT_SOFT=1 ./scripts/check-docs-lint.sh

.PHONY: docs-links
docs-links: ## Internal docs link gate: relative links and GitHub anchors in docs/** and the root guides (#778)
	./scripts/check-internal-links.sh

.PHONY: docs-page-budget
docs-page-budget: ## Reject Markdown pages over 1 MiB before a renderer starts (#1237)
	./scripts/check-docs-lint.sh --page-budget-only

.PHONY: docs-build
docs-build: docs-page-budget ## Build the static documentation site (→ _site/); includes librobne HTML under _site/pkg/
	mkdocs build --config-file mkdocs.yml --site-dir _site
	./scripts/generate-librobne-docs.sh _site/pkg

.PHONY: docs-serve
docs-serve: docs-page-budget ## Serve MkDocs with live reload (http://localhost:8000); does not include _site/pkg
	mkdocs serve --config-file mkdocs.yml

.PHONY: docs-pdf-features
docs-pdf-features: ## Generate Features PDF book locally (→ dist/pdf/features.pdf)
	./scripts/docs-pdf.sh features

.PHONY: docs-pdf-architecture
docs-pdf-architecture: ## Generate Architecture PDF book (→ dist/pdf/architecture.pdf)
	./scripts/docs-pdf.sh architecture

.PHONY: docs-pdf-operations
docs-pdf-operations: ## Generate Operations PDF book (→ dist/pdf/operations.pdf)
	./scripts/docs-pdf.sh operations

.PHONY: docs-pdf-historical
docs-pdf-historical: ## Generate Historical PDF book (→ dist/pdf/historical.pdf)
	./scripts/docs-pdf.sh historical

.PHONY: docs-pdf-all
docs-pdf-all: ## Generate all nav-section PDF books (→ dist/pdf/*.pdf)
	./scripts/docs-pdf.sh all

.PHONY: docs-clean
docs-clean: ## Remove local MkDocs/PDF build output (does not delete curated docs-site pages)
	rm -rf _site .docs-pdf-work dist/pdf

# --- Help ---

.PHONY: help
help: ## Show all available targets
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'
