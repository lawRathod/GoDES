#!/usr/bin/env bash
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../../../.." && pwd)"          # the repo root: GoDES/spotlight/etcd/patch -> thesis
ETCD="${ETCD_DIR:-$ROOT/systems/etcd}"
PATCH="$HERE/etcd-keepalive-over-seam.patch"
TARGET="client/pkg/transport/keepalive_listener.go"

[ -d "$ETCD" ] || { echo "FAIL no etcd checkout at $ETCD (set ETCD_DIR to a v3.7.2 tree)"; exit 1; }
[ -f "$PATCH" ] || { echo "FAIL missing patch file $PATCH"; exit 1; }

if grep -q "GoDES local patch (not upstream)" "$ETCD/$TARGET"; then
  echo "ok   already applied: $TARGET serves a simulated connection without keepalive"
  exit 0
fi
if [ "${1:-}" = "--check" ]; then
  echo "FAIL not applied: $TARGET still refuses a non-TCP conn with ErrNotTCP"
  exit 1
fi
if ! git -C "$ETCD" apply --check "$PATCH" 2>/dev/null; then
  echo "FAIL cannot apply $PATCH: $TARGET is not pristine."
  echo "     Resolve the divergence by hand; the hunk is one branch of createKeepaliveConn's caller."
  exit 1
fi
git -C "$ETCD" apply "$PATCH" || { echo "FAIL git apply failed"; exit 1; }
echo "ok   applied $PATCH to $ETCD"
