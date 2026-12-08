GO       ?= go
GOFMT    ?= gofmt

# The active toolchain is the one under test. Never let a Makefile target
# silently download another: mkpatch.py fails closed on an unsupported release,
# and a go.mod floor must be satisfied by the toolchain already on PATH.
export GOTOOLCHAIN ?= local

.PHONY: all
all: overlay check-toolchains check-format lint lint-modules build vet test-all vet-modules bench-modules

# Generated from the installed GOROOT for the Go releases in
# runtime_overlay/mkpatch.py (SUPPORTED_GO: go1.27.4 primary, go1.27.3 also
# supported). The patched sources and overlay.json are gitignored;
# patch/goroot-<version>.patch is the tracked record for the active release and
# should be committed when it changes. Run this under each supported toolchain
# to refresh its patch.
.PHONY: overlay overlay-selftest
overlay: overlay-selftest
	$(GO) tool godes overlay gen
	$(GO) tool godes overlay verify

# The generator's own regression tests: mid-line and duplicate anchors, a
# recipe that changes nothing, --omit, guard reporting, the supported list, a
# future release and a patched tree failing closed, and per-version patches.
overlay-selftest:
	python3 runtime_overlay/mkpatch_selftest.py

# One list is the source of truth: SUPPORTED_GO in runtime_overlay/mkpatch.py.
# Every module's `go` directive must be satisfied by the oldest supported
# release (so all of them build with GOTOOLCHAIN=local), the root toolchain
# names the primary, and every supported release has a tracked patch.
.PHONY: check-toolchains
check-toolchains:
	python3 runtime_overlay/mkpatch.py --check-repo

# Contract suite for the overlay: each test asserts the observable result a
# recipe exists for. A missing contract is a failure (TestMain checks the
# registry); the cross-process determinism driver and the leak scoreboard run
# in the same pass.
.PHONY: check-overlay
check-overlay: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 OVERLAY_CONTRACT_SUITE=1 \
		$(GO) test -tags dstseed,faultcheck,dstfault \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^(TestContract.*|TestCrossProcessDeterminism|TestDeterminismNegativeControl|TestProbeGoldenComparisonRejectsBothDirections|TestLeakScoreboard|TestOverlayContractInventory)$$' \
			-count=1 -timeout 600s .

# The generated net hook keeps a re-entrancy guard and a skip counter shared by
# all goroutines. Build the concurrent-dial contract with the race detector so
# an unsynchronised guard is a test failure, not a latent race.
.PHONY: check-overlay-race
check-overlay-race: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) test -race -tags dstseed,faultcheck,dstfault \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^(TestContractNetDialConcurrent|TestContractNetDialRoutes|TestContractNetListenRoutes)$$' \
			-count=1 -timeout 300s .

# One recipe at a time: omit it, build, run the contracts, require a declared
# failure, a build failure, or an allowlist entry. Writes mutation-matrix.md.
.PHONY: mutation-gate
mutation-gate: overlay
	python3 -I runtime_overlay/check/mutation_gate.py

# Probe digests for every seed and scheduling mode, and whole-record digests
# for the in-process bubble cells. Both tables are compared on every CI run;
# this target is the deliberate way to change one. Review the diff before
# committing it.
.PHONY: goldens check-record-goldens temporal-golden
goldens: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 DSTGOLDEN_UPDATE=1 \
		$(GO) test -tags dstseed,faultcheck,dstfault \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^TestCrossProcessDeterminism$$' -count=1 -timeout 600s .
	cd spotlight/runner && DSTGOLDEN_UPDATE=1 \
		$(GO) test -tags recordgolden -run '^TestRecordGoldens$$' -count=1 -timeout 30m .
	@echo "goldens: rerun the checks and review the diff before committing the tables"

# The primary-toolchain CI leg for the record table. Probe digests run in the
# overlay job, on every supported toolchain.
check-record-goldens: overlay
	cd spotlight/runner && $(GO) test -tags recordgolden -run '^TestRecordGoldens$$' -count=1 -timeout 30m .

# Temporal's cold build takes 14 to 26 minutes, so its digest is a local
# reference file, not a CI gate.
temporal-golden: overlay
	cd spotlight/runner && \
		DSTGOLDEN_UPDATE=1 DST_GOLDEN_FILE=spotlight/runner/testdata/record_goldens_temporal.json \
		$(GO) test -tags recordgolden -run '^TestRecordGoldens$$' -count=1 -timeout 90m .

.PHONY: test
test:
	$(GO) test ./...

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: lint
lint:
	golangci-lint run

.PHONY: format
format:
	$(GOFMT) -w .
.PHONY: fmt
fmt:
	$(GO) fmt ./...

.PHONY: check-format
check-format:
	@unformatted=$$($(GOFMT) -l .); \
	if [ -n "$$unformatted" ]; then \
		echo 1>&2 "Files need formatting (run 'make format'):"; \
		echo "$$unformatted" 1>&2; \
		exit 1; \
	fi

.PHONY: build
build:
	$(GO) build ./...

# The repo is a set of modules. The root module covers cmd/, export/, observe/ and the
# temporal bench; the rest are nested so their dependency graphs stay separate.
# runtime_overlay/patch is generated GOROOT source guarded by its own go.mod.
MODULES := core faults seed simtest export/seam net/fake net/seam net/fakenats \
           spotlight/runner spotlight/etcd \
           runtime_overlay/check runtime_overlay/audit
BENCH_MODULES := spotlight/etcd
# The shared-state modules: a schedule, the transports that sample it and the simulation
# core. The race detector is slower, so it runs as its own target rather than in test-all.
RACE_MODULES := core faults net/fake net/seam net/fakenats

.PHONY: build-modules vet-modules test-modules test-race lint-modules bench-modules test-all
lint-modules:
	@set -e; for d in $(MODULES); do echo "== $$d"; (cd $$d && golangci-lint run); done

build-modules:
	@set -e; for d in $(MODULES); do echo "== $$d"; (cd $$d && $(GO) build ./...); done

vet-modules:
	@set -e; for d in $(MODULES); do echo "== $$d"; (cd $$d && $(GO) vet ./...); done

test-modules:
	@set -e; for d in $(MODULES); do echo "== $$d"; (cd $$d && $(GO) test ./...); done

test-race:
	@set -e; for d in $(RACE_MODULES); do echo "== race: $$d"; (cd $$d && $(GO) test -race ./...); done

# The bench tests carry build tags; compile them without running the heavy cells.
bench-modules:
	@set -e; for d in $(BENCH_MODULES); do echo "== $$d"; (cd $$d && $(GO) build -tags dstseam ./...); done

test-all: test test-modules

.PHONY: clean
clean:
	$(GO) clean ./...

.PHONY: install-hooks
install-hooks:
	chmod +x .githooks/pre-commit
	git config core.hooksPath .githooks

.PHONY: venv
venv:
	uv venv --allow-existing .venv
	uv pip install --python .venv/bin/python -r dashboard/requirements.txt

.PHONY: dashboard
dashboard: venv
	uv run --python .venv/bin/python -m streamlit run dashboard/records.py

# Documentation. `docs` is the narrative site (MkDocs Material); `docs-api` is the
# pkg.go.dev-style API reference (pkgsite). Both open a browser; one is not the other.
.PHONY: docs docs-deps docs-build docs-api artifact
docs-deps:
	uv venv --allow-existing .venv
	uv pip install --python .venv/bin/python -r docs/requirements.txt

docs: docs-deps
	uv run --python .venv/bin/python mkdocs serve -o

docs-build: docs-deps
	uv run --python .venv/bin/python mkdocs build --strict --clean

docs-api:
	go run golang.org/x/pkgsite/cmd/pkgsite@latest -open

artifact:
	@test -d out/thesis || { echo "artifact: out/thesis is missing — run the cells in EXPERIMENTS.md first"; exit 1; }
	@set -eu; \
	stamp=$$(date +%Y%m%d); \
	list=$$(mktemp); \
	trap 'rm -f "$$list"' EXIT; \
	find out/thesis -type f > "$$list"; \
	for d in out/determinism out/investigate/k8s-c3 \
	         out/repro/temporal-deletion/k8s-cap-* \
	         out/repro/etcd-c3-cluster/c3-cluster; do \
	  [ -d "$$d" ] || continue; \
	  find "$$d" -type f >> "$$list"; \
	done; \
	if [ -d out/repro ]; then \
	  find out/repro -type f \( -name 'record.json' -o -name '*.csv' -o -name '*.jsonl' -o -name '*.json' \) \
	    ! -name '*.log' ! -size +20M >> "$$list"; \
	fi; \
	sort -u "$$list" -o "$$list"; \
	out="out/godes-thesis-records-$$stamp.tar.zst"; \
	tar --zstd -cf "$$out" -T "$$list"; \
	bytes=$$(stat -c %s "$$out"); \
	if [ "$$bytes" -ge 2147483648 ]; then \
	  echo "artifact: $$out is $$bytes bytes, over the 2 GiB limit"; \
	  rm -f "$$out"; exit 1; \
	fi; \
	python3 scripts/artifact_check.py "$$out"; \
	sha=$${out%.tar.zst}.sha256; \
	sha256sum "$$out" > "$$sha"; \
	printf 'artifact: %s (%s MiB compressed; sha256: %s)\n' "$$out" "$$((bytes/1048576))" "$$sha"

.PHONY: bench bench-list bench-check bench-build sweep report
bench:
	go tool godes bench run $(BENCH) $(ARGS)

# The table `make bench` addresses. Read from cmd/godes, not from a copy of it: --list exists so nothing
# else keeps per-bench facts that can go stale. JSON for a driver, this for a human.
bench-list:
	@go tool godes bench list --json | python3 -c 'import json,sys; rows=json.load(sys.stdin); print("BENCH\tDIR\tQUIET TAGS\tFAULT TAGS\tTOOLCHAIN"); [print("\t".join([r["name"], r["dir"], r["quietTags"] or "-", r["faultTags"] or "-", r["toolchain"]])) for r in rows]' | column -t -s $$'\t'

bench-check:
	@[ -n "$(BENCH)" ] || { echo 'make bench-check: BENCH is required, e.g. make bench-check BENCH=etcd'; echo '                  (a bare word -- `make bench-check etcd` -- is a second make GOAL, not an argument)'; echo "                  benches: $$(./scripts/bench_check.sh 2>&1 >/dev/null | sed -n 's/^known benches: //p')"; exit 2; }
	@go tool godes bench check $(BENCH) $(ARGS)

bench-build:
	./scripts/bench_build.sh $(ARGS)

sweep:
	python3 scripts/sweep.py $(ARGS)

report:
	python3 scripts/report.py $(ARGS)

.PHONY: corpus
corpus:
	python3 scripts/corpus.py --roots $(or $(ROOTS),out) --out out/corpus

# --- Kubernetes thesis cells -------------------------------------------------
# k8s/THESIS.md is the catalogue. This applies the shared systems once and builds
# the worktree images the cells use; it never applies a scenario (each cell is a
# fresh apply). Images go into the host Docker store, which is what the lab's
# documented Docker Desktop venue reads (k8s/README.md). There is no
# teardown-cluster: k8s/README.md describes no cluster-wide teardown.
K8S         ?= k8s
KUBECTL     ?= kubectl
DOCKER      ?= docker
K8S_TIMEOUT ?= 300s
GODES_NS    ?= faultlab-observability
OBS         ?=

# The etcd cells declare their own members inside scenarios/, so systems/etcd
# is not a prerequisite for those cells.
.PHONY: setup-cluster
setup-cluster:
	@command -v $(KUBECTL) >/dev/null 2>&1 || { echo "setup-cluster: kubectl is not on PATH"; exit 1; }
	@ctx=$$($(KUBECTL) config current-context 2>/dev/null) || { echo "setup-cluster: kubectl config current-context failed (is a cluster configured?)"; exit 1; }; \
	[ -n "$$ctx" ] || { echo "setup-cluster: no current kubectl context"; exit 1; }; \
	$(KUBECTL) cluster-info >/dev/null 2>&1 || { echo "setup-cluster: kubectl cluster-info failed for context $$ctx"; exit 1; }; \
	echo "setup-cluster: using context $$ctx"
	@command -v $(DOCKER) >/dev/null 2>&1 || { echo "setup-cluster: docker is not on PATH (needed to build the worktree images)"; exit 1; }
	$(MAKE) -C $(K8S) up
	@set -e; \
	tag=$$(awk '/newTag:/{gsub(/[" ]/,"",$$2); print $$2; exit}' $(K8S)/scenarios/temporal-zombie/kustomization.yaml); \
	[ -n "$$tag" ] || { echo "setup-cluster: no faultlab-temporal-zombie newTag in its kustomization.yaml"; exit 1; }; \
	if $(DOCKER) image inspect faultlab-temporal-zombie:$$tag >/dev/null 2>&1; then \
	  echo "setup-cluster: image faultlab-temporal-zombie:$$tag present"; \
	else \
	  echo "setup-cluster: building faultlab-temporal-zombie:$$tag from this worktree"; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath \
	    -o $(K8S)/scenarios/temporal-zombie/faultlab-temporal-downstream ./cmd/faultlab-temporal-downstream; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath \
	    -o $(K8S)/scenarios/temporal-zombie/faultlab-temporal-zombie ./cmd/faultlab-temporal-zombie; \
	  $(DOCKER) build -q -t faultlab-temporal-zombie:$$tag $(K8S)/scenarios/temporal-zombie; \
	fi
	@set -e; \
	tag=$$(awk '/newTag:/{gsub(/[" ]/,"",$$2); print $$2; exit}' $(K8S)/scenarios/temporal-deadline-collapse/kustomization.yaml); \
	[ -n "$$tag" ] || { echo "setup-cluster: no faultlab-temporal-s2s newTag in its kustomization.yaml"; exit 1; }; \
	if $(DOCKER) image inspect faultlab-temporal-s2s:$$tag >/dev/null 2>&1; then \
	  echo "setup-cluster: image faultlab-temporal-s2s:$$tag present"; \
	else \
	  echo "setup-cluster: building faultlab-temporal-s2s from this worktree (ordinal tag)"; \
	  $(K8S)/scenarios/temporal-deadline-collapse/build.sh; \
	fi
	$(MAKE) -C $(K8S) temporal
	$(KUBECTL) -n temporal rollout status deploy/postgres --timeout=$(K8S_TIMEOUT)
	$(KUBECTL) -n temporal wait --for=condition=complete job/schema --timeout=$(K8S_TIMEOUT)
	$(KUBECTL) -n temporal rollout status sts/temporal-server --timeout=$(K8S_TIMEOUT)
	@echo "setup-cluster: ensuring the Temporal default namespace"
	@$(KUBECTL) -n temporal delete pod godes-temporal-namespace --ignore-not-found >/dev/null 2>&1 || true
	@$(KUBECTL) -n temporal run godes-temporal-namespace --rm -i --restart=Never \
	  --image=temporalio/admin-tools:1.32.1 --command -- sh -c '\
	    T="--address temporal-frontend.temporal.svc.cluster.local:7233"; \
	    if temporal operator namespace list $$T 2>/dev/null | grep -qE "NamespaceInfo.Name[[:space:]]+default"; then \
	      echo "setup-cluster: Temporal namespace default present"; \
	    else \
	      echo "setup-cluster: registering the Temporal namespace default"; \
	      temporal operator namespace create --namespace default $$T; \
	    fi'
ifeq ($(OBS),1)
	$(MAKE) -C $(K8S) obs
endif
	@desc=$$(git describe --tags 2>/dev/null || git rev-parse --short HEAD); \
	now=$$(date -u +%Y-%m-%dT%H:%M:%SZ); \
	ctx=$$($(KUBECTL) config current-context); \
	$(KUBECTL) -n $(GODES_NS) create configmap godes-setup \
	  --from-literal=context="$$ctx" --from-literal=git-describe="$$desc" --from-literal=time="$$now" \
	  --dry-run=client -o yaml | $(KUBECTL) apply -f -
	@echo "setup-cluster: marker godes-setup in $(GODES_NS)"
