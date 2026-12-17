#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PIDS_FILE="$ROOT/var/qaq.pids"
[[ -f "$PIDS_FILE" ]] || { echo "no pid file"; exit 0; }

while read -r pid; do
  [[ -n "$pid" ]] || continue
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
  fi
done <"$PIDS_FILE"

sleep 0.5
while read -r pid; do
  [[ -n "$pid" ]] || continue
  if kill -0 "$pid" 2>/dev/null; then
    kill -9 "$pid" 2>/dev/null || true
  fi
done <"$PIDS_FILE"
: >"$PIDS_FILE"
echo "QAQ stopped"
