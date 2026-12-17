#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"
mkdir -p var
export GOTOOLCHAIN=auto
export GOENV=off
export GOFLAGS="-mod=readonly"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

set +e
go test ./internal/governance ./tests/parity -count=1 -json | tee var/parity-test.jsonl
STATUS=${PIPESTATUS[0]}
set -e

python - "$STATUS" "$ROOT/var/parity-test.jsonl" "$ROOT/var/parity-report.json" <<'PY'
import json
import sys
from datetime import datetime, timezone
status_code, input_path, output_path = sys.argv[1:]
tests = []
with open(input_path, encoding="utf-8") as handle:
    for line in handle:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if event.get("Action") in {"pass", "fail", "skip"} and event.get("Test"):
            tests.append({"name": event["Test"], "action": event["Action"]})
report = {
    "generated_at": datetime.now(timezone.utc).isoformat(),
    "status": "passed" if status_code == "0" else "failed",
    "exit_code": int(status_code),
    "tests": tests,
}
with open(output_path, "w", encoding="utf-8") as handle:
    json.dump(report, handle, ensure_ascii=False, indent=2)
print(f"[parity] report: {output_path}")
PY
exit "$STATUS"
