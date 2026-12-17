#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
if [[ -z "${QAQ_TOKENS_JSON:-}" ]]; then
  export QAQ_TOKENS_JSON='[{"token":"dev-token","claims":{"subject":"dev-user","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":[],"global_write":true,"all_access":false}}]'
fi

bash "$ROOT/scripts/start.sh"
trap 'bash "$ROOT/scripts/stop.sh"' EXIT
bash "$ROOT/scripts/health.sh"
SUFFIX=""
if [[ "${OS:-}" == "Windows_NT" ]]; then SUFFIX=".exe"; fi
"$ROOT/bin/qaqctl$SUFFIX" --config "$ROOT/deploy/config.example.toml" doctor
echo "delivery smoke passed"
