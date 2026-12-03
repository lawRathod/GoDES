#!/usr/bin/env bash
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
DASH=${1:-$HERE/../observability/dashboards/godes-observatory.json}
NS=${NS:-faultlab-observability}
PORT=${PORT:-19090}

[ -f "$DASH" ] || { echo "verify-observatory: no dashboard at $DASH" >&2; exit 1; }

kubectl -n "$NS" port-forward svc/prometheus "$PORT:9090" >/dev/null 2>&1 &
PF=$!
trap 'kill $PF 2>/dev/null || true' EXIT

for _ in $(seq 40); do
  curl -sf "http://localhost:$PORT/-/ready" >/dev/null 2>&1 && break
  sleep 0.5
done
curl -sf "http://localhost:$PORT/-/ready" >/dev/null || {
  echo "verify-observatory: Prometheus never became ready on localhost:$PORT" >&2; exit 1; }

python3 - "$DASH" "$PORT" <<'PY'
import json, re, sys, urllib.parse, urllib.request

dash, port = sys.argv[1], sys.argv[2]
d = json.load(open(dash))

# Template defaults, so `namespace=~"$namespace"` is a query Prometheus can parse. `$__all` is Grafana's
# sentinel for "everything selected" and becomes the match-everything regex it stands for.
defaults = {}
for v in d.get("templating", {}).get("list", []):
    cur = v.get("current", {}).get("value")
    if isinstance(cur, list):
        cur = cur[0] if cur else ""
    defaults[v["name"]] = ".*" if cur in ("$__all", "", None) else str(cur)
defaults["__range"] = "15m"
defaults["__interval"] = "1m"
defaults["__rate_interval"] = "1m"

def expand(expr):
    def sub(m):
        name = m.group(1) or m.group(2)
        return defaults.get(name, m.group(0))
    return re.sub(r"\$\{(\w+)(?::\w+)?\}|\$(\w+)", sub, expr)

def walk(panels):
    for p in panels:
        yield p
        yield from walk(p.get("panels") or [])

rows, errors, empties = [], 0, 0
for p in walk(d.get("panels", [])):
    for t in p.get("targets") or []:
        if not t.get("expr"):
            continue
        expr = expand(t["expr"])
        url = f"http://localhost:{port}/api/v1/query?" + urllib.parse.urlencode({"query": expr})
        try:
            body = json.load(urllib.request.urlopen(url, timeout=30))
        except urllib.error.HTTPError as e:
            try:
                msg = json.load(e)["error"]
            except Exception:
                msg = f"HTTP {e.code}"
            rows.append(("ERROR", p.get("title", "?"), t.get("refId", "?"), 0, msg))
            errors += 1
            continue
        n = len(body.get("data", {}).get("result", []))
        if n == 0:
            rows.append(("EMPTY", p.get("title", "?"), t.get("refId", "?"), 0, ""))
            empties += 1
        else:
            rows.append(("ok", p.get("title", "?"), t.get("refId", "?"), n, ""))

w = max(len(r[1]) for r in rows) if rows else 10
for state, title, ref, n, note in rows:
    detail = note if note else f"{n} series"
    print(f"{state:5} {title:<{w}}  {ref}  {detail}")

print(f"\n{len(rows)} targets: {errors} error, {empties} empty, {len(rows) - errors - empties} with data")
if empties:
    print("empty is a warning: confirm each one is legitimately quiet, not misnamed")
sys.exit(1 if errors else 0)
PY
