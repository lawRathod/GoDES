#!/usr/bin/env bash
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)   # GoDES/
KUST="$HERE/kustomization.yaml"
BIN="$HERE/faultlab-raftnode"
IMAGE=faultlab-raftnode

current_tag() {
  awk '/name: faultlab-raftnode$/{seen=1; next} seen && /newTag:/{gsub(/[" ]/,"",$2); print $2; exit}' "$KUST"
}
set_tag() {
  python3 - "$KUST" "$1" <<'PY'
import re, sys
path, tag = sys.argv[1], sys.argv[2]
s = open(path).read()
new, n = re.subn(r'(- name: faultlab-raftnode\n\s+newTag: )"[^"]*"', r'\1"%s"' % tag, s)
if n != 1:
    sys.exit("expected exactly one faultlab-raftnode newTag in %s, found %d" % (path, n))
open(path, "w").write(new)
PY
}

TAG=$(current_tag "$KUST")
if [ "${1:-}" = "--check" ]; then
  if docker image inspect "$IMAGE:$TAG" >/dev/null 2>&1; then
    echo "image $IMAGE:$TAG present (the tag kustomization.yaml names)"
  else
    echo "image $IMAGE:$TAG MISSING: run $0" >&2; exit 1
  fi
  exit 0
fi

echo "== building $BIN from $ROOT"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BIN" ./cmd/faultlab-raftnode)
if [ "${1:-}" = "--binary" ]; then exit 0; fi

NEXT=$((TAG + 1))
echo "== building $IMAGE:$NEXT (was :$TAG)"
docker build -q -t "$IMAGE:$NEXT" "$HERE"
set_tag "$NEXT"
docker image inspect "$IMAGE:$NEXT" --format 'image {{.RepoTags}} id={{.Id}} size={{.Size}}'
echo "tagged :$NEXT in $KUST"
