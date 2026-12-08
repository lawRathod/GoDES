#!/usr/bin/env bash
set -u
ORIG_PWD=$PWD
cd "$(dirname "$0")/.."
ROOT=$PWD

bench=${1:-}
[ $# -gt 0 ] && shift
run=0
extra=()
for a in "$@"; do
  case "$a" in
    --run) run=1 ;;
    --) ;;
    *) extra+=("$a") ;;
  esac
done

all_benches() { ./scripts/bench.sh --list | python3 -c 'import json,sys;print(" ".join(r["name"] for r in json.load(sys.stdin)))'; }
if [ -z "$bench" ]; then
  echo "usage: scripts/bench_check.sh <bench|dir> [--run] [-faults PROFILE]" >&2
  echo "known benches: $(all_benches)" >&2
  echo "any package directory with a TestBench also works, e.g. ./examples/workerpool" >&2
  exit 2
fi

row=$(python3 - "$bench" <<'PY'
import json, subprocess, sys
name = sys.argv[1]
for r in json.loads(subprocess.check_output(["./scripts/bench.sh", "--list"])):
    if r["name"] == name:
        print("|".join([r["dir"], r["quietTags"], r["faultTags"], r["toolchain"], r["overlay"]]))
        break
PY
)
pathmode=0
if [ -z "$row" ]; then
  case "$bench" in
    /*) candidate=$bench ;;
    *)  candidate=$ORIG_PWD/$bench ;;
  esac
  if [ -d "$candidate" ]; then
    pathmode=1
    dir=$(cd "$candidate" && pwd)
    qtags=dstseam
    ftags=dstseam,dstfault
    which_go=host
    own_overlay=""
  else
    echo "bench_check: $bench: FAIL not registered in scripts/bench.sh and not a directory (known: $(all_benches))" >&2
    exit 1
  fi
fi
if [ $pathmode -eq 0 ]; then
  IFS='|' read -r dir qtags ftags which_go own_overlay <<<"$row"
fi

toolchain=$(command -v go)
if [ "$which_go" = pinned ]; then
  toolchain=$HOME/toolchains/go1.26.6/bin/go
  [ -x "$toolchain" ] || { echo "bench_check: $bench: FAIL pinned toolchain missing at $toolchain" >&2; exit 3; }
fi
ov=$own_overlay
[ -z "$ov" ] && ov=$ROOT/runtime_overlay/patch/overlay.json
if [ $pathmode -eq 1 ]; then
  runfrom=$dir
  pkg=.
  if [ -f "$dir/go.mod" ]; then module="own module ($dir/go.mod)"; else module="package in a module"; fi
elif [ -f "$dir/go.mod" ]; then
  pkg=./...
  runfrom=$ROOT/$dir
  module="own module ($dir/go.mod)"
else
  pkg=./$dir/
  runfrom=$ROOT
  module="root module"
fi

fail=0
# Colour only when a human is watching: piped output (a sweep log, a CI capture) must stay plain, and
# NO_COLOR is honoured. Never colour the ONLY signal -- every line still says ok/warn/FAIL in words.
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then
  C_OK=$'\033[32m'; C_WARN=$'\033[33m'; C_NO=$'\033[1;31m'; C_KEY=$'\033[2m'; C_HEAD=$'\033[1m'; C_OFF=$'\033[0m'
else
  C_OK=; C_WARN=; C_NO=; C_KEY=; C_HEAD=; C_OFF=
fi
ok()    { printf '  %sok%s    %-12s %s\n' "$C_OK" "$C_OFF" "$1" "$2"; }
warn()  { printf '  %swarn%s  %-12s %s\n' "$C_WARN" "$C_OFF" "$1" "$2"; }
no()    { printf '  %sFAIL%s  %-12s %s\n' "$C_NO" "$C_OFF" "$1" "$2"; fail=1; }
fact()  { printf '  %-6s %s%-12s%s %s\n' "" "$C_KEY" "$1" "$C_OFF" "$2"; }

printf '%sbench_check: %s (%s)%s\n' "$C_HEAD" "$bench" "$dir" "$C_OFF"

# ---- the Bench literal: which fields it sets -------------------------------------------------
files=$(grep -rl 'runner\.Bench\[' "$dir" --include=*.go 2>/dev/null || true)
if [ -z "$files" ]; then
  no struct "no 'runner.Bench[' literal in $dir: nothing for runner.Run to take"
else
  sets() { grep -lqE "^[[:space:]]*($1:|[A-Za-z_][A-Za-z0-9_]*\.$1[[:space:]]*=)" $files 2>/dev/null; }
  # shellcheck disable=SC2086
  fieldline() { grep -hm1 -E "^[[:space:]]*$1:" $files 2>/dev/null | sed 's/^[[:space:]]*//; s/[[:space:]]*$//'; }

  group() { # label, required?, fields...
    local label=$1 required=$2; shift 2
    local have=() miss=()
    for f in "$@"; do sets "$f" && have+=("$f") || miss+=("$f"); done
    local h="${have[*]:-none}" m="${miss[*]:-}"
    [ -n "$m" ] || m="(all set)"
    fact "$label" "set: $h | unset: $m"
    if [ "$required" = required ] && [ ${#have[@]} -ne $# ]; then
      no struct "${label} missing: ${miss[*]}"
    fi
  }
  group "runner" required Budget Build Drive
  group "world"  required Name Seeds Checks Stop Describe World Details
  group "planes" optional RequiresNet StreamDrop OneBubblePerProcess Determinism Faults Settle Exp
  group "record" optional Envelope Samples Units PushWindow Tolerance Monitor Deadlines
  if sets Samples; then
    if sets Units; then
      fact series "samples with declared units: the row's series is plottable"
    else
      warn series "Samples is set but Units is not: every measure is written with an undeclared unit (D7)"
    fi
  else
    warn series "Samples is unset: the row carries no series and the regime channel is unfed (D7; legal only when the system has no state worth a baseline)"
  fi
  fact "budget" "$(fieldline Budget)"
  fact "seeds"  "$(fieldline Seeds)"
  [ -f "$dir/checks_test.go" ] && fact "controls" "checks_test.go: each check is proved to fire" \
                               || warn controls "no checks_test.go: this bench's checks are never shown to fire"
fi

# ---- what it builds in ------------------------------------------------------------------------
fact "module" "$module"
fact "build" "quiet: ${qtags:-stock} | fault: ${ftags:-$qtags} | $(basename "$toolchain")${own_overlay:+, own overlay}"
case ",$ftags," in
  *dstfault*) fact "faults" "machine plane installable (dstfault); sites and fired counts need --run -faults" ;;
  *) warn faults "fault tags '${ftags:-none}' cannot install machine faults: a faulted cell is refused" ;;
esac

# ---- does it build in the mode it runs -------------------------------------------------------
vetarm() {
  local tags=$1 label=$2
  local -a a=(vet)
  [ -n "$tags" ] && a+=(-tags "$tags")
  case "$tags" in
    *dstfault*|*dstnet*|*dstseam*)
      [ -f "$ov" ] || { no "$label" "overlay missing: $ov"; return; }
      a+=(-overlay "$ov") ;;
  esac
  local out
  out=$(cd "$runfrom" && timeout 900 "$toolchain" "${a[@]}" "$pkg" 2>&1)
  [ $? -eq 0 ] && ok "$label" "${tags:-stock build}" || no "$label" "$(echo "$out" | head -2 | tr '\n' ' ')"
}
vetarm "$qtags" "vet quiet"
vetarm "$ftags" "vet fault"

# ---- does a declaration match the arm that runs it -------------------------------------------
seam_tag() { case "$qtags" in *dstnet*|*dstseam*) return 0 ;; *) return 1 ;; esac; }
full_tag() { case "$qtags" in *dstseam*) return 0 ;; *) return 1 ;; esac; }
declares() { [ -n "$files" ] && grep -lqE "^[[:space:]]*$1:[[:space:]]*true" $files 2>/dev/null; }

if declares RequiresNet; then
  seam_tag && ok "net seam" "RequiresNet with $qtags" \
           || no "net seam" "RequiresNet:true but quiet tags '${qtags:-none}': the run self-SKIPs"
else
  seam_tag && ok "net seam" "not required, seam present anyway" || ok "net seam" "not required"
fi
if declares Determinism; then
  full_tag && ok determinism "Determinism with $qtags" \
           || no determinism "Determinism:true but quiet tags '${qtags:-none}': needs dstseam, not the net-only arm"
else
  ok determinism "not claimed"
fi
fact "clock" "synctest bubble (the requirement, not a mode)"

# ---- one real cell ---------------------------------------------------------------------------
runarg=$bench
if [ $pathmode -eq 1 ]; then
  runarg=$dir
fi
if [ $run -eq 1 ]; then
  out=$(./scripts/bench.sh "$runarg" -budget 60s "${extra[@]+"${extra[@]}"}" 2>&1)
  if echo "$out" | grep -q "SKIP:"; then
    reason=$(echo "$out" | grep -m1 -B2 -E 'SKIP:' | grep -v -E 'SKIP:|^--$' | tr '\n' ' ' |
             sed 's/  */ /g; s/^ *//; s/ *$//')
    no run "${reason:-SKIP with no reason}"
  elif ! echo "$out" | grep -q "BENCH .*@seed"; then
    no run "no BENCH line: $(echo "$out" | grep -m1 -E 'FAIL|panic|go: ' | head -1)"
  else
    line=$(echo "$out" | grep -m1 "BENCH .*@seed")
    ok run "$(echo "$line" | grep -oE 'arm=[^ ]+|checks=[^ ]+ [^ ]+ [^ ]+|applied=[0-9]+|leaders=[0-9]+' | tr '\n' ' ')"
    if echo "$line" | grep -q "faults="; then
      fact faults "$(echo "$line" | grep -oE 'net=[^ ]+|faults=[^ ]+|transport=[^ ]+|machine=[^ ]+|unreached=[^ ]*[^ ]*' | tr '\n' ' ')"
      fact faults "declared/reached/fired per plane (faults = all sites, transport = net seam, machine = clock)"
    else
      fact faults "quiet cell: nothing armed (use -faults <profile> for site counts)"
    fi
    if declares Determinism && echo "$line" | grep -q "profile=quiet"; then
      # Only a quiet cell runs the pair in-process; a faulted cell's armed/control are joined across
      # runs by the sweep driver on (bench, seed), so there is no "again" arm to look for here.
      [ "$(echo "$out" | grep -c 'arm=quiet')" -ge 2 ] && ok "gate" "quiet-again arm ran: determinism gate checked" \
        || no "gate" "quiet-again arm missing, so Determinism was claimed but never gate-checked"
    fi
  fi
fi

if [ $pathmode -eq 0 ] && command -v python3 >/dev/null 2>&1 && [ -d out/"$bench" ]; then
  rowout=$(python3 scripts/rowcheck.py --root out/"$bench" 2>&1); rowrc=$?
  if [ $rowrc -eq 0 ]; then
    ok rows "$(printf '%s' "$rowout" | tail -1)"
  elif [ $rowrc -eq 2 ]; then
    fact rows "$(printf '%s' "$rowout" | tail -1) (known debt: drivers not yet Benches)"
  else
    no rows "$(printf '%s' "$rowout" | grep '^FAIL' | head -2 | tr '\n' ' ')"
  fi
fi

if [ $fail -eq 0 ]; then printf '%sBENCHCHECK PASS%s\n' "$C_OK" "$C_OFF"; else printf '%sBENCHCHECK FAIL%s\n' "$C_NO" "$C_OFF"; fi
exit $fail
