GO       ?= go
GOFMT    ?= gofmt
HUGO     ?= hugo

# The active toolchain is the one under test. Never let a Makefile target
# silently download another: mkpatch.py fails closed on an unsupported release,
# and a go.mod floor must be satisfied by the toolchain already on PATH.
export GOTOOLCHAIN ?= local

.PHONY: all
all: overlay check-toolchains check-scripts check-format lint lint-modules build vet test-all vet-modules bench-modules check-shrink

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

# One CLI: shell and Python scripts live only under runtime_overlay (the
# overlay generator and its checks). Everything users run is `go tool godes`.
.PHONY: check-scripts
check-scripts:
	@stray=$$(git ls-files '*.sh' '*.py' | grep -v '^runtime_overlay/' || true); \
	if [ -n "$$stray" ]; then \
		echo 1>&2 "Scripts outside runtime_overlay (move the behaviour into cmd/godes):"; \
		echo "$$stray" 1>&2; \
		exit 1; \
	fi

# Contract suite for the overlay: each test asserts the observable result a
# recipe exists for. A missing contract is a failure (TestMain checks the
# registry); the cross-process determinism driver and the leak scoreboard run
# in the same pass.
.PHONY: check-overlay
check-overlay: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 OVERLAY_CONTRACT_SUITE=1 \
		$(GO) test -tags dstseed,faultcheck,dstfault,dstseam \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^(TestContract.*|TestCrossProcessDeterminism|TestDeterminismNegativeControl|TestProbeGoldenComparisonRejectsBothDirections|TestLeakScoreboard.*|TestOverlayContractInventory)$$' \
			-count=1 -timeout 600s .

# PCT's probabilistic guarantee over many seeds. It runs one process per seed,
# so it is its own target rather than part of the mutation-gated contract suite.
# The theorem's bound 1/(n*k^(d-1)) is recomputed from n, d and k in the test.
.PHONY: check-pct-guarantee
check-pct-guarantee: overlay
	cd runtime_overlay/check && \
		PCT_GUARANTEE=1 GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) test -tags dstseed,faultcheck,dstfault,dstseam \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^TestPCTGuarantee$$' -count=1 -timeout 30m .

# The generated net hook keeps a re-entrancy guard and a skip counter shared by
# all goroutines, and the node identity table is shared runtime state. Build the
# concurrent-dial and identity contracts with the race detector so an
# unsynchronised table is a test failure, not a latent race.
.PHONY: check-overlay-race
check-overlay-race: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) test -race -tags dstseed,faultcheck,dstfault,dstseam \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^(TestContractNode(Hostname|User|NumCPU|TimeLocal|IdentityAcrossProcesses)|TestContractNetDialConcurrent|TestContractNetDialRoutes|TestContractNetListenRoutes)$$' \
			-count=1 -timeout 300s .

# One recipe at a time: omit it, build, run the contracts, require a declared
# failure, a build failure, or an allowlist entry. Writes mutation-matrix.md.
# The gate defaults to min(6, CPU) parallel builds; a small orb can saturate
# and hit a recipe's 600s build timeout, so MUTATION_JOBS=2 is the safe local
# setting. CI keeps the default.
MUTATION_JOBS ?=
.PHONY: mutation-gate
mutation-gate: overlay
	python3 -I runtime_overlay/check/mutation_gate.py $(if $(MUTATION_JOBS),--jobs $(MUTATION_JOBS),)

# Probe digests for every seed and scheduling mode, and whole-record digests
# for the in-process bubble cells. Both tables are compared on every CI run;
# this target is the deliberate way to change one. Review the diff before
# committing it.
.PHONY: goldens check-record-goldens temporal-golden
goldens: overlay
	cd runtime_overlay/check && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 DSTGOLDEN_UPDATE=1 \
		$(GO) test -tags dstseed,faultcheck,dstfault,dstseam \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^TestCrossProcessDeterminism$$' -count=1 -timeout 600s .
	cd runner && DSTGOLDEN_UPDATE=1 \
		$(GO) test -tags recordgolden -run '^TestRecordGoldens$$' -count=1 -timeout 30m .
	@echo "goldens: rerun the checks and review the diff before committing the tables"

# The slow end-to-end shrink proof: a real woven bench with four faults, a
# planted failure in one, a two-minute search, and godes replay of the result.
# It is gated out of `go test ./...` because it would starve the sample-module
# replay test in the same 10-minute package budget; the unit tests in
# cmd/godes cover the search itself.
.PHONY: check-shrink
check-shrink: overlay
	GODES_SHRINK_TEST=1 $(GO) test ./cmd/godes -run '^TestShrinkPlantedBenchAndReplay$$' -count=1 -timeout 15m

# The primary-toolchain CI leg for the record table. Probe digests run in the
# overlay job, on every supported toolchain.
check-record-goldens: overlay
	cd runner && $(GO) test -tags recordgolden -run '^TestRecordGoldens$$' -count=1 -timeout 30m .

# Replay is part of the record contract: a cell selected or shaped by the
# environment must replay with the shell's selectors unset. TestDisk skips
# without GODES_EXPERIMENT=disk, so a record that did not capture the selector
# replays as "the rerun wrote no record"; it is the cheap env-selected cell.
# The showcase metastable cluster is the same contract at full size.
.PHONY: check-replay-env
check-replay-env: overlay
	rm -rf out/check-replay-env
	GODES_EXPERIMENT=disk $(GO) tool godes bench etcd -seed 1 -budget 10m \
		-record out/check-replay-env -- -run '^TestDisk$$' -timeout 9m
	@rec=$$(find out/check-replay-env -name record.json -print -quit); \
	if [ -z "$$rec" ]; then echo "check-replay-env: the cell wrote no record" >&2; exit 1; fi; \
	if ! grep -Eq '"test_timeout": *"00000000540000ms"' "$$rec"; then \
		echo "check-replay-env: the record did not capture the go test timeout" >&2; exit 1; \
	fi; \
	env -u GODES_EXPERIMENT -u TEMPORAL_PINS $(GO) tool godes replay "$$rec"

# The same conformance bodies, twice: the host half is a plain `go test` (the
# !dstseam build), and the simulated half is godes.Run over the simulated
# transport, a node mount and the virtual clock. Both assert the same
# transcripts; the two declared differences name the host behaviour too.
.PHONY: check-conformance
check-conformance: overlay
	$(GO) test ./internal/conformance -run '^TestHostConformance$$' -count=1 -timeout 300s
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes test ./internal/conformance -run '^TestSimConformance$$' -count=1 -timeout 300s

# Crash and restart proofs on real embedded etcd over per-node simulated disks:
# one member with a lost fsync, and three members with a follower and then a
# leader crash. Each proof runs in 3 separate processes for each of 3 seeds;
# every record and SEAMTRACE event stream must agree, so the per-seed VFS digest
# is compared across processes too.
.PHONY: check-crash-proofs
check-crash-proofs: overlay
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3 \
		-run '^TestCrashSingle$$' -budget 15m -record out/determinism/crash-single
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3 \
		-run '^TestCrashCluster$$' -budget 20m -record out/determinism/crash-cluster
	# A scheduled crash.host of the elected leader, then a pause longer than
	# the election timeout. The registered etcd bench carries dstfault on quiet
	# cells because the pause is enforced by the patched run queue.
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism etcd -n 3 -seeds 1,2,3 \
		-run '^TestScheduledLeaderCrashHost$$' -budget 20m -record out/determinism/node-crash-host
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism etcd -n 3 -seeds 1,2,3 \
		-run '^TestScheduledLeaderPause$$' -budget 20m -record out/determinism/node-pause
	$(GO) tool godes record check out/determinism/node-crash-host
	$(GO) tool godes record check out/determinism/node-pause

# The transport's link faults through plain net.Conn calls: a directed
# partition (A->B dropped, B->A delivered, a dial times out), a connection reset
# at a scheduled instant, and a per-link bandwidth that queues writes in virtual
# time. Each cell must also agree across 3 processes for each seed; the node
# labels come from the seam, so the overlay is required.
.PHONY: check-net-faults
check-net-faults: overlay
	cd net/seam && \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) test -tags dstseam \
			-overlay=$(CURDIR)/runtime_overlay/patch/overlay.json \
			-run '^(TestDirectedPartitionOnPlainConn|TestConnectionResetOnPlainConn|TestBandwidthOnPlainConn|TestTransportFaultsDeterministic)$$' \
			-count=1 -timeout 300s .

# A dropped-fsync window on a member's mount, writes acknowledged inside it, then
# crash.host. The single member loses every in-window ack (the check FAILs in the
# record and the bench logs it); the leader and follower cells keep every ack
# through the surviving quorum. Three processes per seed.
.PHONY: check-fsync-window
check-fsync-window: overlay
	rm -rf out/check-fsync-window
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3,4,5,6,7,8,9,10 \
		-run '^TestCrashFsyncWindowSingle$$' -budget 20m -record out/check-fsync-window/single
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3,4,5,6,7,8,9,10 \
		-run '^TestCrashFsyncWindowLeader$$' -budget 20m -record out/check-fsync-window/leader
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3,4,5,6,7,8,9,10 \
		-run '^TestCrashFsyncWindowFollower$$' -budget 20m -record out/check-fsync-window/follower
	$(GO) tool godes record check out/check-fsync-window

# The bootstrap crash probe: with the pre-sync off, crash.host before etcd's
# first directory sync. A single member loses member/ (and with it the WAL and
# db), refuses to restart and loses every acknowledged key; a three-member
# cluster rejoins with the same member ID and catches up from the quorum. These
# are finding cells: their checks FAIL by design and the determinism driver
# compares the rows anyway. Three processes per seed.
.PHONY: check-bootstrap-crash
check-bootstrap-crash: overlay
	rm -rf out/check-bootstrap-crash
	GODES_EXPERIMENT=crash-bootstrap GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3,4,5,6,7,8,9,10 \
		-run '^TestCrashBootstrapSingle$$' -budget 10m -record out/check-bootstrap-crash/single
	GODES_EXPERIMENT=crash-bootstrap GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3,4,5,6,7,8,9,10 \
		-run '^TestCrashBootstrapCluster$$' -budget 10m -record out/check-bootstrap-crash/cluster
	$(GO) tool godes record check out/check-bootstrap-crash

# The directed partition on real three-member etcd: m0's outbound links are
# dropped for five virtual seconds, the followers elect a new leader, and every
# acknowledged key must survive the heal. This is a determinism cell: three
# processes per seed, comparing the record, the whole trace, including the
# teardown in etcd's Close (pointer-keyed maps range by virtual identity, not
# by address, so the Close order is a function of the seed too), and the
# timeline.ndjson bytes the generic viewer reads.
.PHONY: check-etcd-partition
check-etcd-partition: overlay
	rm -rf out/check-etcd-partition
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism bench/etcd -n 3 -seeds 1,2,3 \
		-run '^TestPartitionLeaderOutbound$$' -budget 10m \
		-record out/check-etcd-partition
	$(GO) tool godes record check out/check-etcd-partition

# Temporal's cold build takes 14 to 26 minutes, so its digest is a local
# reference file, not a CI gate.
temporal-golden: overlay
	cd runner && \
		DSTGOLDEN_UPDATE=1 DST_GOLDEN_FILE=runner/testdata/record_goldens_temporal.json \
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

# The root module is the library and its commands (covered by build/vet/test).
# The rest are nested so their dependency graphs stay separate: the benches keep
# Temporal and etcd out of the library, and the overlay checks keep their own
# module. runtime_overlay/patch is generated GOROOT source guarded by its own
# go.mod and is not listed here.
MODULES := bench/etcd bench/etcdwatch bench/etcdwatch/fixed bench/temporal \
           runtime_overlay/check runtime_overlay/audit
BENCH_MODULES := bench/etcd bench/etcdwatch bench/etcdwatch/fixed
# The shared-state packages: a schedule, the transports that sample it and the
# clock primitives. The race detector is slower, so it runs as its own target
# rather than in test-all.
RACE_PACKAGES := ./seed/... ./faults/... ./net/...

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
	$(GO) test -race $(RACE_PACKAGES)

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

# Documentation. `docs` is the narrative site (Hugo + Hextra); `docs-api` is the
# pkg.go.dev-style API reference (pkgsite). Both open a browser; one is not the other.
# The site root is docs/: docs/hugo.yaml is the config and docs/go.mod is the
# Hugo module for Hextra (no Go code; not part of MODULES).
.PHONY: docs docs-deps docs-build docs-api
docs-deps:
	cd docs && $(GO) mod download

docs: docs-deps
	cd docs && $(HUGO) server --disableFastRender --openBrowser

docs-build: docs-deps
	cd docs && $(HUGO) --gc --minify --panicOnWarning --cleanDestinationDir -d ../site

docs-api:
	go run golang.org/x/pkgsite/cmd/pkgsite@latest -open

.PHONY: bench bench-list bench-check bench-build bench-determinism check-kvstore sweep record-check
bench:
	go tool godes bench run $(BENCH) $(ARGS)

# The table `make bench` addresses. Read from cmd/godes, not from a copy of it: --list exists so nothing
# else keeps per-bench facts that can go stale. JSON for a driver, this for a human.
bench-list:
	@go tool godes bench list

bench-check:
	@[ -n "$(BENCH)" ] || { echo 'make bench-check: BENCH is required, e.g. make bench-check BENCH=etcd'; echo '                  (a bare word -- `make bench-check etcd` -- is a second make GOAL, not an argument)'; echo "                  benches: $$(go tool godes bench list | awk 'NR>1 && NF==5 {print $$1}' | paste -sd' ' -)"; exit 2; }
	@go tool godes bench check $(BENCH) $(ARGS)

bench-build:
	go tool godes bench build $(BENCH) $(ARGS)

bench-determinism:
	@[ -n "$(BENCH)" ] || { echo 'make bench-determinism: BENCH is required, e.g. make bench-determinism BENCH=./examples/kvstore'; exit 2; }
	go tool godes bench determinism $(BENCH) $(ARGS)

# The tutorial's clean and armed cells in separate processes: three runs of
# each seed, comparing the canonical record digest, the trace and the timeline.
# Each cell is under a minute; the armed cells are finding cells, so the driver
# reports their check FAILs but still requires the three runs to agree.
.PHONY: check-kvstore
check-kvstore: overlay
	@set -e; for cell in Clean Burst Crash Clock Queue Storm QueueStorm Race RaceClean; do \
		echo "== TestBench$$cell"; \
		GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
			$(GO) tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
			-run "^TestBench$$cell$$" -budget 40s \
			-record out/determinism/kvstore-$$cell; \
	done
	# The clean world under the exponential link profile: the profile's draws
	# must be a function of the seed too, so the record, trace and timeline
	# agree across three processes for each seed.
	@echo "== TestBenchClean faults=explatency"; \
	GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
		-run '^TestBenchClean$$' -faults explatency -budget 40s \
		-record out/determinism/kvstore-Explatency

# Automatic GC on the program's allocation count (DST_AUTOGC=1): with a 2 MiB
# step the clean kvstore world runs 9 cycles, and the record, trace and
# timeline must agree across three processes for each seed. This is the check
# for the GC clock recipes that no in-process contract can distinguish.
.PHONY: check-autogc
check-autogc: overlay
	DST_AUTOGC=1 DST_AUTOGC_STEP_MIB=2 GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 \
		$(GO) tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
		-run '^TestBenchClean$$' -budget 40s \
		-record out/determinism/kvstore-autogc

sweep:
	go tool godes sweep $(ARGS)

record-check:
	go tool godes record check $(or $(ROOT),out) $(ARGS)
