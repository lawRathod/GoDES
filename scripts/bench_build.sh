#!/usr/bin/env bash
set -u
cd "$(dirname "$0")/.."
FULL=${1:-}
LIST=(
  "spotlight/runner|./...||$PWD/runtime_overlay/patch/overlay.json"
  "spotlight/etcd|./...||"
  "spotlight/temporal|./...|integration,dstseam|$PWD/runtime_overlay/patch/overlay.json"
)
fail=0
for row in "${LIST[@]}"; do
  IFS='|' read -r dir pkg tags overlay <<<"$row"
  args=(vet)
  [ "$FULL" = "--full" ] && args=(test -c -o /dev/null)
  [ -n "$tags" ] && args+=(-tags "$tags")
  [ -n "$overlay" ] && args+=(-overlay "$overlay")
  out=$(cd "$dir" && GOFLAGS=-mod=readonly GOTMPDIR=$HOME/.cache/go-tmp TMPDIR=$HOME/.cache/go-tmp \
        timeout 900 go "${args[@]}" "$pkg" 2>&1)
  if [ $? -eq 0 ]; then
    printf 'OK    %-32s %s%s\n' "$dir" "go" "${tags:+ ($tags)}"
  else
    printf 'FAIL  %-32s %s%s\n' "$dir" "go" "${tags:+ ($tags)}"
    echo "$out" | head -4 | sed 's/^/        /'
    fail=1
  fi
done
[ $fail -eq 0 ] && echo "BENCHBUILD PASS" || echo "BENCHBUILD FAIL"
exit $fail
