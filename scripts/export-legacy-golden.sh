#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LEGACY="$(cd "$ROOT/../qaq-agent" && pwd)"
mkdir -p "$ROOT/var" "$ROOT/tests/parity/golden"
OVERLAY="$ROOT/var/legacy-golden-overlay.json"
export QAQ_GOLDEN_OUT="$ROOT/tests/parity/golden/golden.json"
export QAQ_RESOLVE_GOLDEN_OUT="$ROOT/tests/parity/golden/resolve-golden.json"
export QAQ_GOVERNANCE_GOLDEN_OUT="$ROOT/tests/parity/golden/governance-golden.json"

python - "$ROOT" "$LEGACY" "$OVERLAY" <<'PY'
import json
import os
import sys
root, legacy, overlay = sys.argv[1:]
replace = {
    os.path.join(legacy, "internal", "server", "m2_golden_export_test.go"):
        os.path.join(root, "tests", "parity", "legacy", "legacy_exporter_test.go"),
    os.path.join(legacy, "internal", "server", "resolve_golden_export_test.go"):
        os.path.join(root, "tests", "parity", "legacy", "resolve_exporter_test.go"),
    os.path.join(legacy, "internal", "gov", "governance_golden_export_test.go"):
        os.path.join(root, "tests", "parity", "legacy", "governance_exporter_test.go"),
}
with open(overlay, "w", encoding="utf-8") as handle:
    json.dump({"Replace": replace}, handle, ensure_ascii=False, indent=2)
PY

cd "$LEGACY"
TZ=UTC GOTOOLCHAIN=auto GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" \
  go test -tags=legacygolden -overlay="$OVERLAY" -run '^TestExport(M2|Resolve|Governance)Golden$' ./internal/server ./internal/gov -v
