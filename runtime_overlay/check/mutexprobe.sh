#!/usr/bin/env bash
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SEAM="$(cd "$HERE/.." && pwd)"
BUILD="$HERE/build"
TIMEOUT="${PROBE_TIMEOUT:-8}"
mkdir -p "$BUILD"

export GOTOOLCHAIN=local

echo "== building probe binaries =="
( cd "$HERE" && go test -c -tags mutexprobe -o "$BUILD/probe-stock.test" . ) || exit 1
echo "  probe-stock.test   stock toolchain"
( cd "$HERE" && go test -c -tags 'mutexprobe dstseed' -overlay="$SEAM/patch/overlay.json" -o "$BUILD/probe-overlay.test" . ) || exit 1
echo "  probe-overlay.test overlay + seam"

classify() { # classify <logfile> <exitcode>
	local log="$1" rc="$2"
	if grep -qi "deadlock" "$log"; then echo "DEADLOCK reported"
	elif [ "$rc" = "124" ]; then echo "TIMEOUT (killed, no detection)"
	elif [ "$rc" = "0" ]; then echo "no detection (returned normally)"
	else echo "exit $rc"; fi
}

# run_case <label> <binary> <test> <envmode>
run_case() {
	local label="$1" bin="$2" test="$3" mode="$4"
	local log="$BUILD/probe-$test-$label.log" rc=0
	if [ "$mode" = "seamenv" ]; then
		timeout "$TIMEOUT" env GOMAXPROCS=1 GODEBUG=asyncpreemptoff=1 DSTSEED=42 \
			"$bin" -test.run "^$test\$" >"$log" 2>&1 || rc=$?
	else
		timeout "$TIMEOUT" "$bin" -test.run "^$test\$" >"$log" 2>&1 || rc=$?
	fi
	printf '  %-28s %-14s %s\n' "$test" "$label" "$(classify "$log" "$rc")"
}

echo
echo "== probe results (timeout ${TIMEOUT}s per case) =="
for test in TestOrderInversionDeadlock TestSelfReentryDeadlock TestNonYieldingSpinLivelock TestRWMutexRecursiveReadDeadlock TestWaitGroupDeadlock; do
	run_case "stock-default" "$BUILD/probe-stock.test"    "$test" default
	run_case "stock-seamenv" "$BUILD/probe-stock.test"    "$test" seamenv
	run_case "overlay"       "$BUILD/probe-overlay.test" "$test" seamenv
done

echo
echo "== smoke: can the overlay reach internal/sync/mutex.go at all? =="
GOROOT="$(go env GOROOT)"
TMP="$(mktemp -d)"
mkdir -p "$TMP/src/internal/sync"
python3 - "$GOROOT/src/internal/sync/mutex.go" "$TMP/src/internal/sync/mutex.go" <<'PY'
import sys
src = open(sys.argv[1]).read()
marker = "func (m *Mutex) Lock() {"
assert src.count(marker) == 1, f"marker count {src.count(marker)}"
src = src.replace(marker, marker + '\n\tpanic("PROBE: overlay reached internal/sync/mutex.go")')
open(sys.argv[2], "w").write(src)
PY
python3 - "$SEAM/patch/overlay.json" "$GOROOT/src/internal/sync/mutex.go" "$TMP/src/internal/sync/mutex.go" "$TMP/overlay.json" <<'PY'
import json, sys
o = json.load(open(sys.argv[1]))
o["Replace"][sys.argv[2]] = sys.argv[3]
json.dump(o, open(sys.argv[4], "w"))
PY
cat > "$TMP/main.go" <<'EOF'
package main

import (
	"fmt"
	"sync"
)

func main() {
	var mu sync.Mutex
	mu.Lock()
	mu.Unlock()
	fmt.Println("SMOKE no-panic: overlay did NOT reach internal/sync/mutex.go")
}
EOF
( cd "$TMP" && go mod init smoke >/dev/null 2>&1
  out=$(go run -overlay="$TMP/overlay.json" . 2>&1)
  if printf '%s' "$out" | grep -q "PROBE: overlay reached"; then
    echo "  ok   overlay's copy of internal/sync/mutex.go is the one that runs"
  else
    echo "  FAIL overlay did not reach internal/sync/mutex.go:"
    printf '%s\n' "$out" | head -5 | sed 's/^/       /'
  fi )
rm -rf "$TMP"

echo
echo "raw logs: $BUILD/probe-*.log"
