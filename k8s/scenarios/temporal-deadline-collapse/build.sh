#!/usr/bin/env bash
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)   # GoDES/
BIN=$HERE/faultlab-temporal-s2s
IMAGE=faultlab-temporal-s2s
KUST=$HERE/kustomization.yaml

current_tag() {
  awk '/newTag:/{gsub(/[" ]/,"",$2); print $2; exit}' "$KUST"
}

if [ "${1:-}" = "--binary" ]; then
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BIN" ./cmd/faultlab-temporal-s2s)
  echo "built $BIN"
  exit 0
fi

TAG=$(current_tag)
NEXT=$((TAG + 1))
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$BIN" ./cmd/faultlab-temporal-s2s)
docker build -q -t "$IMAGE:$NEXT" "$HERE"
python3 - "$KUST" "$NEXT" <<'PY'
import re, sys
path, tag = sys.argv[1], sys.argv[2]
s = open(path).read()
new, n = re.subn(r'(- name: faultlab-temporal-s2s\n\s+newTag: )"[^"]*"', r'\1"%s"' % tag, s)
if n != 1:
    sys.exit("expected exactly one faultlab-temporal-s2s newTag in %s, found %d" % (path, n))
open(path, "w").write(new)
PY
docker image inspect "$IMAGE:$NEXT" --format 'image {{.RepoTags}} id={{.Id}} size={{.Size}}'
echo "tagged :$NEXT (was :$TAG) in $KUST"
