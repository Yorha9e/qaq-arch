#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"

CONFIG="deploy/config.example.toml"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --config)
      [[ $# -ge 2 ]] || { echo "error: --config requires a path" >&2; exit 2; }
      CONFIG="$2"
      shift 2
      ;;
    *) echo "usage: $0 [--config path]" >&2; exit 2 ;;
  esac
done

command -v go >/dev/null 2>&1 || { echo "error: Go is required" >&2; exit 1; }
GO_VERSION_TEXT="$(go version | awk '{print $3}')"
[[ "$GO_VERSION_TEXT" == "go$GO_VERSION" ]] || { echo "error: Go $GO_VERSION is required; found $GO_VERSION_TEXT" >&2; exit 1; }
[[ -f go.mod ]] || { echo "error: go.mod is missing; initialize the Go module first" >&2; exit 1; }
[[ -f "$CONFIG" ]] || { echo "error: config not found: $CONFIG" >&2; exit 1; }
[[ -n "${QAQ_TOKENS_JSON:-}" ]] || { echo "error: QAQ_TOKENS_JSON is required" >&2; exit 1; }
for cmd in qaqd qaq-worker qaq-index; do
  [[ -f "cmd/$cmd/main.go" ]] || { echo "error: missing cmd/$cmd/main.go" >&2; exit 1; }
done

export GOFLAGS="-mod=readonly"
export GOTOOLCHAIN=auto
export GOENV=off
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
mkdir -p bin var

SUFFIX=""
if [[ "${OS:-}" == "Windows_NT" ]]; then
  SUFFIX=".exe"
fi

for cmd in qaqd qaq-worker qaq-index; do
  echo "[run] building $cmd"
  go build -o "bin/$cmd$SUFFIX" "./cmd/$cmd"
done

PIDS=()
cleanup() {
  trap - INT TERM EXIT
  if [[ ${#PIDS[@]} -gt 0 ]]; then
    kill "${PIDS[@]}" 2>/dev/null || true
    wait "${PIDS[@]}" 2>/dev/null || true
  fi
}
trap cleanup INT TERM EXIT

echo "[run] starting qaq-worker"
"$ROOT/bin/qaq-worker$SUFFIX" --config "$CONFIG" >"var/qaq-worker.log" 2>&1 &
PIDS+=("$!")

DB_PATH="$(python -c 'import tomllib,sys; print(tomllib.load(open(sys.argv[1],"rb"))["storage"]["path"])' "$CONFIG" 2>/dev/null || true)"
if [[ -n "$DB_PATH" ]]; then
  for _ in $(seq 1 100); do
    [[ -f "$DB_PATH" ]] && break
    sleep 0.1
  done
  [[ -f "$DB_PATH" ]] || { echo "error: worker did not create SQLite database: $DB_PATH" >&2; exit 1; }
fi

for cmd in qaq-index qaqd; do
  echo "[run] starting $cmd"
  "$ROOT/bin/$cmd$SUFFIX" --config "$CONFIG" >"var/$cmd.log" 2>&1 &
  PIDS+=("$!")
done

echo "[run] qaqd/qaq-worker/qaq-index started; logs: var/*.log"
echo "[run] press Ctrl+C to stop all processes"

while true; do
  for pid in "${PIDS[@]}"; do
    if ! kill -0 "$pid" 2>/dev/null; then
      rc=0
      wait "$pid" || rc=$?
      echo "[run] a process exited (status $rc); stopping the remaining processes" >&2
      exit "$rc"
    fi
  done
  sleep 0.5
done
