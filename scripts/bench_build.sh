#!/usr/bin/env bash
set -u
cd "$(dirname "$0")/.."
FULL=${1:-}
LIST=(
  "spotlight/runner|./...||$PWD/runtime_overlay/patch/overlay.json"
  "spotlight/tasqueue|./...||"
  "spotlight/nats|./...|dstnet|$PWD/runtime_overlay/patch/overlay.json"
  "spotlight/etcd|./...||"
  "spotlight/raft|./...||"
  "spotlight/temporal|./...|integration,dstseam|$PWD/runtime_overlay/patch/overlay.json"
  "spotlight/cockroach|./...|dstfault|$HOME/.cache/godes/ov126full/overlay.json|$HOME/toolchains/go1.26.6/bin/go"
  "spotlight/asynq|./...|dstnet|$PWD/runtime_overlay/patch/overlay.json"
)
fail=0
for row in "${LIST[@]}"; do
  IFS='|' read -r dir pkg tags overlay gotool <<<"$row"
  # The cockroach bench needs a source checkout; there is no usable module release.
  if [ "$dir" = "spotlight/cockroach" ] && [ ! -d "../systems/cockroach" ]; then
    printf 'SKIP  %-32s needs ../systems/cockroach\n' "$dir"
    continue
  fi
  [ -z "${gotool:-}" ] && gotool=go
  args=(vet)
  [ "$FULL" = "--full" ] && args=(test -c -o /dev/null)
  [ -n "$tags" ] && args+=(-tags "$tags")
  [ -n "$overlay" ] && args+=(-overlay "$overlay")
  out=$(cd "$dir" && GOFLAGS=-mod=readonly GOTMPDIR=$HOME/.cache/go-tmp TMPDIR=$HOME/.cache/go-tmp \
        timeout 900 "$gotool" "${args[@]}" "$pkg" 2>&1)
  if [ $? -eq 0 ]; then
    printf 'OK    %-32s %s%s\n' "$dir" "$(basename "$gotool")" "${tags:+ ($tags)}"
  else
    printf 'FAIL  %-32s %s%s\n' "$dir" "$(basename "$gotool")" "${tags:+ ($tags)}"
    echo "$out" | head -4 | sed 's/^/        /'
    fail=1
  fi
done
[ $fail -eq 0 ] && echo "BENCHBUILD PASS" || echo "BENCHBUILD FAIL"
exit $fail
