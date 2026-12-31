#!/usr/bin/env sh
# Start a local Airu demo: two mock LLM upstreams + gateway on :8080.
set -eu
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"
OUT="${DEMO_DIR:-.demo}"
mkdir -p "$OUT/data"
echo "[demo] building binaries..."
CGO_ENABLED=0 go build -o "$OUT/airu" .
CGO_ENABLED=0 go build -o "$OUT/mockllm" ./cmd/mockllm
PIDS=""
cleanup() {
  for p in $PIDS; do kill "$p" 2>/dev/null || true; done
}
trap cleanup EXIT INT TERM
"$OUT/mockllm" --host 127.0.0.1 --port 9000 >"$OUT/mockllm-9000.log" 2>&1 &
PIDS="$PIDS $!"
"$OUT/mockllm" --host 127.0.0.1 --port 9001 >"$OUT/mockllm-9001.log" 2>&1 &
PIDS="$PIDS $!"
sleep 0.5
echo "[demo] Airu: http://127.0.0.1:8080/  (admin: admin / Demo@12345, superuser: superadmin / Super@12345)"
echo "[demo] Data directory: $OUT/data (Ctrl+C to stop)"
AIRU_ADMIN_PASSWORD="${AIRU_ADMIN_PASSWORD:-Demo@12345}" \
AIRU_SUPER_PASSWORD="${AIRU_SUPER_PASSWORD:-Super@12345}" \
  "$OUT/airu" --config deploy/demo/config.json --data-dir "$OUT/data" --host 127.0.0.1 --port 8080
