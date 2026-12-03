
SCENARIO ?= temporal-priority-tracker-unbounded-keys
NS       := faultlab-$(SCENARIO)

.PHONY: up obs lint lint-check verify urls status clean list run

up:
	@echo "context: $$(kubectl config current-context)  -- applying namespace conventions here"
	kubectl apply -f namespaces.yaml

ROOTS          := scenarios systems systems/overlays
KUSTOMIZATIONS := $(foreach r,$(ROOTS),$(wildcard $(r)/*/kustomization.yaml))
LINTABLE       := $(subst /kustomization.yaml,,$(KUSTOMIZATIONS))
APPLYABLE      := $(notdir $(LINTABLE))
$(APPLYABLE):
	@for p in $(addsuffix /$@,$(ROOTS)); do [ -d $$p ] && { set -x; kubectl apply -k $$p; exit 0; }; done; \
	echo "no kustomization for '$@' in $(ROOTS)"; exit 1

obs:
	kubectl apply -k observability

KUBECONFORM ?= kubeconform
KUBECONFORM_FLAGS ?= -strict -summary
KUBECONFORM_CACHE ?= $(CURDIR)/.kubeconform-cache
LINT_TIMEOUT ?= 60
lint: lint-check
	@mkdir -p $(KUBECONFORM_CACHE)
	@timeout $(LINT_TIMEOUT) $(KUBECONFORM) $(KUBECONFORM_FLAGS) -cache $(KUBECONFORM_CACHE) namespaces.yaml
	@set -o pipefail; for d in $(LINTABLE); do \
		echo "--- $$d"; \
		kubectl kustomize $$d | timeout $(LINT_TIMEOUT) $(KUBECONFORM) $(KUBECONFORM_FLAGS) -cache $(KUBECONFORM_CACHE) || exit 1; \
	done
	@echo "--- observability"
	@kubectl kustomize observability | timeout $(LINT_TIMEOUT) $(KUBECONFORM) $(KUBECONFORM_FLAGS) -cache $(KUBECONFORM_CACHE)
	@echo "lint: every declared manifest conforms"

lint-check:
	@command -v $(KUBECONFORM) >/dev/null 2>&1 || { \
		echo "lint: $(KUBECONFORM) is not on PATH (override with KUBECONFORM=/path/to/kubeconform)"; exit 1; }

verify:
	@kubectl -n $(NS) wait --for=condition=complete job --all --timeout=180s || true
	@kubectl -n $(NS) logs job/verdict 2>/dev/null || echo "no verdict job in $(NS) yet"

urls:
	@echo "Grafana            http://localhost:3000    (anonymous, Admin -- lab only)"
	@echo "GoDES Observatory  http://localhost:3000/d/godes-observatory"
	@echo "raft (Consul)      http://localhost:3000/d/consul-raft    (after: make raft)"
	@echo "Prometheus         http://localhost:9090"
	@echo "nats               nats monitoring, once a scenario exposing it is up"

status:
	@kubectl get pods -A -l faultlab.dev/scenario 2>/dev/null || kubectl get pods -A
	@echo
	@kubectl get networkchaos -A 2>/dev/null || echo "(Chaos Mesh not installed: scenarios will need it)"

clean:
	kubectl delete namespace $(NS) --ignore-not-found

list:
	@echo "scenarios - one finding each.   make <name>  applies it;  make run SCENARIO=<name>  applies and prints the verdict"
	@for d in $(LINTABLE); do \
	  case $$d in \
	    scenarios/*) n=$${d#scenarios/}; t=$$(sed -n '1{s/^# *//; s/^Scenario: //; s/^`[^`]*` *\xe2\x80\x94 *//; s/^`[^`]*`$$//; p}' $$d/README.md 2>/dev/null); \
	      [ "$$t" = "$$n" ] && t=; printf '  %-44s %s\n' "$$n" "$${t:-(see $$d/README.md)}";; \
	  esac; \
	done
	@echo
	@echo 'host-driven - a real experiment with no manifests of its own: its client runs from a host shell, so'
	@echo '              there is nothing for make <name> to apply. These are the ones easy to forget exist.'
	@for d in $(wildcard scenarios/*/); do \
	  [ -f $$d/kustomization.yaml ] || { \
	    n=$$(basename $$d); t=$$(sed -n '1{s/^# *//; s/^Scenario: //; s/^`[^`]*` *\xe2\x80\x94 *//; s/^`[^`]*`$$//; p}' $$d/README.md 2>/dev/null); \
	    [ "$$t" = "$$n" ] && t=; printf '  %-44s %s\n' "$$n" "$${t:-(see $${d}README.md)}"; }; \
	done
	@echo
	@echo "systems - production-shaped counterparts: no fault, no verdict, no claim of their own"
	@for d in $(LINTABLE); do \
	  case $$d in systems/*) case $$d in systems/overlays/*) continue;; esac; \
	    n=$${d#systems/}; t=$$(sed -n '1{s/^# *//; s/^system: //; s/^`[^`]*` *\xe2\x80\x94 *//; s/^`[^`]*`$$//; p}' $$d/README.md 2>/dev/null); \
	    [ "$$t" = "$$n" ] && t=; printf '  %-44s %s\n' "$$n" "$${t:-(see $$d/README.md)}";; esac; \
	done
	@echo
	@echo "arms - a declared departure from a system's shipped behaviour. 'named by' is a grep of the scenario"
	@echo "       READMEs, so the umbrella scenario appears for arms it names but deliberately does not assert"
	@for d in $(LINTABLE); do \
	  case $$d in \
	    systems/overlays/*) n=$${d#systems/overlays/}; \
	      u=$$(grep -l "$$n" scenarios/*/README.md 2>/dev/null | sed 's|scenarios/||;s|/README.md||' | tr '\n' ' '); \
	      printf '  %-44s named by: %s\n' "$$n" "$${u:-(none)}";; \
	  esac; \
	done
	@echo
	@echo "expected verdict per scenario, arm by arm: scripts/verify-finding-scenarios.sh"
	@echo "what is running now:  make status          dashboards:  make urls"

run:
	@[ "$(origin SCENARIO)" = "command line" ] || { echo "usage: make run SCENARIO=<scenario>   (make list)"; exit 2; }
	@[ -d scenarios/$(SCENARIO) ] || { echo "run: '$(SCENARIO)' is not a scenario - see 'make list'; for a system or an arm use 'make $(SCENARIO)'"; exit 2; }
	@[ -f scenarios/$(SCENARIO)/kustomization.yaml ] || { echo "run: '$(SCENARIO)' is host-driven - it declares no cluster objects, so there is nothing to apply and no verdict Job to wait for."; echo "     run it per its README: scenarios/$(SCENARIO)/README.md"; exit 2; }
	@other=$$(kubectl get ns -o name 2>/dev/null | sed -n 's|namespace/faultlab-\(.*\)|\1|p' | grep -vx 'observability' | grep -vx '$(SCENARIO)' | tr '\n' ' '); \
	 [ -z "$$other" ] || echo "run: WARNING - another scenario namespace is up: $$other. Contract item 6: one scenario at a time, a neighbour's CPU pressure shows up in your latencies."
	@kubectl -n $(NS) delete job verdict --ignore-not-found >/dev/null 2>&1 || true
	@$(MAKE) --no-print-directory $(SCENARIO)
	@$(MAKE) --no-print-directory verify SCENARIO=$(SCENARIO)
	@code=$$(kubectl -n $(NS) get pod -l job-name=verdict -o jsonpath='{.items[0].status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null); \
	 case "$$code" in \
	   0) echo "run: exit 0 - the probe ran, and the finding REPRODUCED";; \
	   1) echo "run: exit 1 - the probe ran, and the finding did NOT reproduce. A real negative, not a setup failure.";; \
	   2) echo "run: exit 2 - the probe COULD NOT RUN. Check the log above for 'no probe matched' (stale probe image) or 'namespace default:'.";; \
	   '') echo "run: no terminated verdict container yet - read the log above, or 'kubectl -n $(NS) describe pod -l job-name=verdict'.";; \
	   *) echo "run: exit $$code - see the log above";; \
	 esac
	@echo "run: teardown: make clean SCENARIO=$(SCENARIO)  (left up on purpose, so a failure can be inspected)"
