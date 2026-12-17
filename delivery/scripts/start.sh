#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONFIG="${QAQ_CONFIG:-$ROOT/deploy/config.example.toml}"
cd "$ROOT"
SUFFIX=""
if [[ "${OS:-}" == "Windows_NT" ]]; then SUFFIX=".exe"; fi
if [[ -n "${QAQ_PYTHON:-}" ]]; then
  PYTHON="$QAQ_PYTHON"
elif command -v python3 >/dev/null 2>&1; then
  PYTHON="python3"
else
  PYTHON="python"
fi

[[ -f "$CONFIG" ]] || { echo "config not found: $CONFIG" >&2; exit 2; }
[[ -n "${QAQ_TOKENS_JSON:-}" ]] || { echo "QAQ_TOKENS_JSON is required" >&2; exit 2; }
mkdir -p "$ROOT/var" "$ROOT/logs"

PIDS_FILE="$ROOT/var/qaq.pids"
: >"$PIDS_FILE"

cleanup_on_error() {
  bash "$ROOT/scripts/stop.sh" >/dev/null 2>&1 || true
}
trap cleanup_on_error ERR

"$ROOT/bin/qaq-worker$SUFFIX" --config "$CONFIG" >"$ROOT/logs/qaq-worker.log" 2>&1 &
echo $! >>"$PIDS_FILE"

DB_PATH="$("$PYTHON" -c 'import tomllib,sys; print(tomllib.load(open(sys.argv[1],"rb"))["storage"]["path"])' "$CONFIG")"
for _ in $(seq 1 100); do
  [[ -f "$DB_PATH" ]] && break
  sleep 0.1
done
[[ -f "$DB_PATH" ]] || { echo "worker did not create database: $DB_PATH" >&2; exit 1; }

"$ROOT/bin/qaq-index$SUFFIX" --config "$CONFIG" >"$ROOT/logs/qaq-index.log" 2>&1 &
echo $! >>"$PIDS_FILE"
"$ROOT/bin/qaqd$SUFFIX" --config "$CONFIG" >"$ROOT/logs/qaqd.log" 2>&1 &
echo $! >>"$PIDS_FILE"

trap - ERR
echo "QAQ started; logs: $ROOT/logs; pids: $PIDS_FILE"
