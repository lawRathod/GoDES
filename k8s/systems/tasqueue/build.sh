#!/usr/bin/env bash
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)   # GoDES/
# Every kustomization that names the image: the system and each scenario's client pods. Discovered rather than
# listed, so adding a scenario cannot silently leave it on an older tag.
KUSTS=$(grep -rl 'name: faultlab-tasqueue' "$ROOT/k8s" --include=kustomization.yaml | sort)
SYS_KUST="$HERE/kustomization.yaml"
BIN=$HERE/faultlab-tasqueue
IMAGE=faultlab-tasqueue

# The tag lives in exactly two kustomizations (the system's and the scenario's) and they must agree: one image
# with two tags would let two pods disagree about which library they run.
current_tag() {
  awk '/name: faultlab-tasqueue$/{seen=1; next} seen && /newTag:/{gsub(/[" ]/,"",$2); print $2; exit}' "$1"
}
set_tag() {
  python3 - "$1" "$2" <<'PY'
import re, sys
path, tag = sys.argv[1], sys.argv[2]
s = open(path).read()
new, n = re.subn(r'(- name: faultlab-tasqueue\n\s+newTag: )"[^"]*"', r'\1"%s"' % tag, s)
if n != 1:
    sys.exit("expected exactly one faultlab-tasqueue newTag in %s, found %d" % (path, n))
open(path, "w").write(new)
PY
}

TAG=$(current_tag "$SYS_KUST")
if [ "${1:-}" = "--check" ]; then
  for k in $KUSTS; do
    if [ "$(current_tag "$k")" != "$TAG" ]; then
      echo "tag mismatch: $SYS_KUST=$TAG but $k=$(current_tag "$k")" >&2; exit 1
    fi
  done
  if docker image inspect "$IMAGE:$TAG" >/dev/null 2>&1; then
    echo "image $IMAGE:$TAG present (the tag every kustomization names)"
  else
    echo "image $IMAGE:$TAG MISSING: run $0" >&2; exit 1
  fi
  exit 0
fi

if [ "${1:-}" = "--binary" ]; then
  echo "== building $BIN from $ROOT"
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BIN" ./cmd/faultlab-tasqueue)
  exit 0
fi

NEXT=$((TAG + 1))
echo "== building $BIN from $ROOT"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BIN" ./cmd/faultlab-tasqueue)

echo "== building $IMAGE:$NEXT (was :$TAG)"
docker build -q -t "$IMAGE:$NEXT" "$HERE"
for k in $KUSTS; do set_tag "$k" "$NEXT"; done
docker image inspect "$IMAGE:$NEXT" --format 'image {{.RepoTags}} id={{.Id}} size={{.Size}}'
echo "tagged :$NEXT in:"; for k in $KUSTS; do echo "  $k"; done
