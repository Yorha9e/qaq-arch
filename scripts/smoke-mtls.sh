#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"

command -v go >/dev/null 2>&1 || { echo "error: Go is required" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "error: curl is required" >&2; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo "error: OpenSSL is required" >&2; exit 1; }
command -v python >/dev/null 2>&1 || { echo "error: Python 3.11+ is required" >&2; exit 1; }
GO_VERSION_TEXT="$(go version | awk '{print $3}')"
[[ "$GO_VERSION_TEXT" == "go$GO_VERSION" ]] || { echo "error: Go $GO_VERSION is required; found $GO_VERSION_TEXT" >&2; exit 1; }

umask 077
mkdir -p var
TMP="$(mktemp -d "$ROOT/var/smoke-mtls.XXXXXX")"
PIDS=()
cleanup() {
  trap - INT TERM EXIT
  if [[ ${#PIDS[@]} -gt 0 ]]; then
    kill "${PIDS[@]}" 2>/dev/null || true
    wait "${PIDS[@]}" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup INT TERM EXIT

write_req_config() {
  local path="$1"
  local common_name="$2"
  cat >"$path" <<EOF
[req]
distinguished_name = dn
prompt = no
[dn]
CN = $common_name
EOF
}

write_req_config "$TMP/openssl-ca.cnf" qaq-smoke-ca
openssl req -config "$TMP/openssl-ca.cnf" -x509 -newkey rsa:2048 -nodes -days 1 -sha256 \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign' \
  -keyout "$TMP/ca.key" -out "$TMP/ca.crt" >/dev/null 2>&1

cat >"$TMP/leaf.ext" <<'EOF'
[leaf]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature,keyEncipherment
extendedKeyUsage = serverAuth,clientAuth
subjectAltName = DNS:localhost,IP:127.0.0.1
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid,issuer
EOF

for name in qaqd qaq-worker qaq-index qaqctl; do
  write_req_config "$TMP/openssl-$name.cnf" "$name"
  openssl req -config "$TMP/openssl-$name.cnf" -new -newkey rsa:2048 -nodes -sha256 \
    -keyout "$TMP/$name.key" -out "$TMP/$name.csr" >/dev/null 2>&1
  openssl x509 -req -days 1 -sha256 \
    -in "$TMP/$name.csr" \
    -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial \
    -extfile "$TMP/leaf.ext" -extensions leaf \
    -out "$TMP/$name.crt" >/dev/null 2>&1
  openssl verify -CAfile "$TMP/ca.crt" -purpose sslserver \
    -verify_hostname localhost "$TMP/$name.crt" >/dev/null
  openssl verify -CAfile "$TMP/ca.crt" -purpose sslclient \
    "$TMP/$name.crt" >/dev/null
  rm -f "$TMP/$name.csr"
done

python - "$ROOT/deploy/config.example.toml" "$TMP/config.toml" "$TMP" <<'PY'
import json
from pathlib import Path
import sys

src, dst, tmp = sys.argv[1:]
root = Path(tmp)
text = Path(src).read_text(encoding="utf-8")

def replace(old: str, new: str) -> None:
    global text
    if old not in text:
        raise SystemExit(f"config template is missing expected value: {old}")
    text = text.replace(old, new, 1)

replace('mode = "insecure_dev"', 'mode = "mtls"')
replace('server_name = "qaq.local"', 'server_name = "localhost"')
for old, name in (
    ('"./deploy/certs/ca.pem"', "ca.crt"),
    ('"./deploy/certs/qaqd.pem"', "qaqd.crt"),
    ('"./deploy/certs/qaqd.key"', "qaqd.key"),
    ('"./deploy/certs/qaq-worker.pem"', "qaq-worker.crt"),
    ('"./deploy/certs/qaq-worker.key"', "qaq-worker.key"),
    ('"./deploy/certs/qaq-index.pem"', "qaq-index.crt"),
    ('"./deploy/certs/qaq-index.key"', "qaq-index.key"),
    ('"./var/qaq.db"', "qaq.db"),
    ('"./var/snapshots"', "snapshots"),
    ('"./var/uploads"', "uploads"),
    ('"./var/traces.jsonl"', "traces.jsonl"),
):
    replace(old, json.dumps(str(root / name)))
Path(dst).write_text(text, encoding="utf-8")
PY

export QAQ_TOKENS_JSON='[{"token":"dev-token","claims":{"subject":"smoke-mtls-admin","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":["admin:read","admin:write"],"global_write":true,"all_access":false}},{"token":"config-admin-token","claims":{"subject":"smoke-mtls-config-admin","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":["admin:read","admin:write"],"global_write":true,"all_access":true}},{"token":"ordinary-token","claims":{"subject":"smoke-mtls-user","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":[],"global_write":false,"all_access":false}}]'
export GOFLAGS="-mod=readonly"
export GOTOOLCHAIN=auto
export GOENV=off
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

for cmd in qaqd qaq-worker qaq-index qaqctl; do
  go build -o "$TMP/$cmd" "./cmd/$cmd"
done

"$TMP/qaq-worker" --config "$TMP/config.toml" >"$TMP/worker.log" 2>&1 & PIDS+=("$!")
for _ in $(seq 1 100); do [[ -f "$TMP/qaq.db" ]] && break; sleep 0.1; done
[[ -f "$TMP/qaq.db" ]] || { echo "error: worker did not create SQLite database" >&2; cat "$TMP/worker.log" >&2; exit 1; }
"$TMP/qaq-index" --config "$TMP/config.toml" >"$TMP/index.log" 2>&1 & PIDS+=("$!")
"$TMP/qaqd" --config "$TMP/config.toml" >"$TMP/qaqd.log" 2>&1 & PIDS+=("$!")

for url in \
  http://127.0.0.1:19080/healthz \
  http://127.0.0.1:19081/healthz \
  http://127.0.0.1:19082/healthz \
  http://127.0.0.1:18080/healthz; do
  ready=0
  for _ in $(seq 1 100); do
    if curl -fsS "$url" >/dev/null 2>&1; then ready=1; break; fi
    sleep 0.1
  done
  [[ "$ready" -eq 1 ]] || { echo "error: health check failed: $url" >&2; cat "$TMP"/*.log >&2; exit 1; }
done

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","path":"docs/smoke-mtls.md","format":"md","content":"# mTLS Smoke\n\nQAQ mTLS smoke test document.\n\n## 检索\n\nSearch should find this evidence.","scope":"project:project-example","project_id":"project-example","source_type":"project_doc"}' \
  http://127.0.0.1:18080/v1/ingest >"$TMP/ingest.json"

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","context":{"tenant_id":"internal","project_id":"project-example","policy_id":"default"},"query_text":"Search evidence","k":6,"include_raw_candidates":true}' \
  http://127.0.0.1:18080/v1/search >"$TMP/search.json"

python - "$TMP/ingest.json" "$TMP/search.json" <<'PY'
import json
import sys
from pathlib import Path
ingest, search = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert ingest["chunk_count"] >= 1, ingest
assert search["representatives"], search
assert any("Search should find" in item["text"] for item in search["representatives"]), search
print("mTLS HTTP ingest/search assertions: OK")
PY

python - "$TMP" <<'PY'
import json
import sys
from pathlib import Path
tmp = Path(sys.argv[1])
(tmp / "job-request.json").write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal", "project_id": "project-example", "policy_id": "default"},
    "job_type": "ingest",
    "idempotency_key": "smoke-mtls-async-1",
    "payload": {
        "path": "docs/smoke-mtls-async.md",
        "format": "md",
        "content": "# mTLS Async\n\nmTLS async job evidence.",
        "scope": "project:project-example",
        "project_id": "project-example",
        "source_type": "project_doc",
    },
}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/job-request.json" http://127.0.0.1:18080/v1/jobs >"$TMP/job.json"
JOB_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["job_id"])' "$TMP/job.json")"
for _ in $(seq 1 100); do
  curl -fsS -H 'Authorization: Bearer dev-token' "http://127.0.0.1:18080/v1/jobs/$JOB_ID" >"$TMP/job-status.json"
  STATUS="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["status"])' "$TMP/job-status.json")"
  [[ "$STATUS" == "succeeded" || "$STATUS" == "failed" || "$STATUS" == "partial" || "$STATUS" == "cancelled" ]] && break
  sleep 0.1
done
[[ "$STATUS" == "succeeded" ]] || { echo "error: mTLS async job status=$STATUS" >&2; cat "$TMP/job-status.json" >&2; exit 1; }

QAQCTL=(
  "$TMP/qaqctl"
  --config "$TMP/config.toml"
  --ca "$TMP/ca.crt"
  --cert "$TMP/qaqctl.crt"
  --key "$TMP/qaqctl.key"
  --server-name localhost
)

curl -fsS -H 'Authorization: Bearer dev-token' \
  "http://127.0.0.1:19080/v1/admin/jobs/$JOB_ID" >"$TMP/admin-job.json"
python - "$TMP/admin-job.json" "$JOB_ID" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["job_id"] == sys.argv[2], response
assert response["status"] == "succeeded", response
print("admin job read assertion: OK")
PY

python - "$TMP/admin-retry-request.json" "$JOB_ID" <<'PY'
import json
import sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal", "project_id": "project-example", "policy_id": "default"},
    "job_id": sys.argv[2],
    "reason": "mTLS smoke verifies admin retry authorization",
}), encoding="utf-8")
PY
RETRY_STATUS="$(curl -sS -o "$TMP/admin-retry-response.json" -w '%{http_code}' \
  -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/admin-retry-request.json" \
  "http://127.0.0.1:19080/v1/admin/jobs/$JOB_ID/retry")"
[[ "$RETRY_STATUS" == "409" ]] || { echo "error: admin retry status=$RETRY_STATUS" >&2; cat "$TMP/admin-retry-response.json" >&2; exit 1; }
python - "$TMP/admin-retry-response.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["error"]["code"] == "conflict", response
print("admin job retry authorization assertion: OK")
PY

curl -fsS -H 'Authorization: Bearer dev-token' \
  'http://127.0.0.1:19080/v1/admin/knowledge-profile/status?tenant=internal&profile=engineering_v1' \
  >"$TMP/profile-status.json"
PROFILE_HASH="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["config_hash"])' "$TMP/profile-status.json")"
python - "$TMP/profile-reload-request.json" "$PROFILE_HASH" <<'PY'
import json
import sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({
    "schema_version": "1",
    "expected_config_hash": sys.argv[2],
    "tenant_id": "internal",
    "profile_id": "engineering_v1",
}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/profile-reload-request.json" \
  http://127.0.0.1:19080/v1/admin/knowledge-profile/reload >"$TMP/profile-reload.json"
python - "$TMP/profile-reload.json" "$PROFILE_HASH" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["profile_id"] == "engineering_v1", response
assert response["config_hash"] == sys.argv[2], response
print("admin knowledge-profile reload assertion: OK")
PY

curl -fsS -H 'Authorization: Bearer config-admin-token' \
  http://127.0.0.1:19080/v1/admin/config >"$TMP/config-active.json"
CONFIG_HASH="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["config_hash"])' "$TMP/config-active.json")"
python - "$TMP/config.toml" "$TMP/config-candidate.toml" "$TMP/config-validate-request.json" "$TMP/config-reload-request.json" "$CONFIG_HASH" <<'PY'
import json
import sys
from pathlib import Path
source, candidate, validate_path, reload_path, expected_hash = sys.argv[1:]
text = Path(source).read_text(encoding="utf-8")
old = 'default_mode = "legacy"'
assert old in text
content = text.replace(old, 'default_mode = "dual"', 1)
Path(candidate).write_text(content, encoding="utf-8")
Path(validate_path).write_text(json.dumps({
    "schema_version": "1",
    "content_type": "application/toml",
    "content": content,
}), encoding="utf-8")
Path(reload_path).write_text(json.dumps({
    "schema_version": "1",
    "expected_config_hash": expected_hash,
    "content_type": "application/toml",
    "content": content,
}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer config-admin-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/config-validate-request.json" \
  http://127.0.0.1:19080/v1/admin/config/validate >"$TMP/config-validate.json"
curl -fsS -H 'Authorization: Bearer config-admin-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/config-reload-request.json" \
  http://127.0.0.1:19080/v1/admin/config/reload >"$TMP/config-reload.json"
python - "$TMP/config-validate.json" "$TMP/config-reload.json" "$CONFIG_HASH" <<'PY'
import json
import sys
from pathlib import Path
validation, reload = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:3]]
assert validation["valid"] is True and validation["config_hash"], validation
assert reload["config_hash"] == validation["config_hash"], reload
assert reload["config_hash"] != sys.argv[3], reload
print("admin config validate/reload assertions: OK")
PY
python - "$TMP/config.toml" "$TMP/config-candidate-legacy.toml" <<'PY'
import sys
from pathlib import Path
text = Path(sys.argv[1]).read_text(encoding="utf-8")
assert 'default_mode = "dual"' in text
Path(sys.argv[2]).write_text(text.replace('default_mode = "dual"', 'default_mode = "legacy"', 1), encoding="utf-8")
PY
"${QAQCTL[@]}" --admin-url http://127.0.0.1:19080 --admin-token config-admin-token \
  config reload --file "$TMP/config-candidate-legacy.toml" >"$TMP/cli-config-reload.json"
python - "$TMP/cli-config-reload.json" "$CONFIG_HASH" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["config_hash"] == sys.argv[2], response
print("qaqctl config reload assertion: OK")
PY
python - "$TMP/config.toml" "$TMP/config-stale-request.json" "$TMP/config-immutable-request.json" <<'PY'
import json
import sys
from pathlib import Path
source, stale_path, immutable_path = sys.argv[1:]
text = Path(source).read_text(encoding="utf-8")
Path(stale_path).write_text(json.dumps({
    "schema_version": "1",
    "expected_config_hash": "f" * 64,
    "content_type": "application/toml",
    "content": text.replace('default_mode = "legacy"', 'default_mode = "dual"', 1),
}), encoding="utf-8")
Path(immutable_path).write_text(json.dumps({
    "schema_version": "1",
    "content_type": "application/toml",
    "content": text.replace("concurrency = 4", "concurrency = 8", 1),
}), encoding="utf-8")
PY
STALE_CONFIG_STATUS="$(curl -sS -o "$TMP/config-stale-response.json" -w '%{http_code}' \
  -H 'Authorization: Bearer config-admin-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/config-stale-request.json" \
  http://127.0.0.1:19080/v1/admin/config/reload)"
[[ "$STALE_CONFIG_STATUS" == "409" ]] || { echo "error: stale config reload status=$STALE_CONFIG_STATUS" >&2; exit 1; }
curl -fsS -H 'Authorization: Bearer config-admin-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/config-immutable-request.json" \
  http://127.0.0.1:19080/v1/admin/config/validate >"$TMP/config-immutable-response.json"
python - "$TMP/config-stale-response.json" "$TMP/config-immutable-response.json" <<'PY'
import json
import sys
from pathlib import Path
stale, immutable = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert stale["error"]["code"] == "conflict", stale
assert immutable["valid"] is False, immutable
assert any(error["field"] == "worker" and error["code"] == "immutable_field" for error in immutable["errors"]), immutable
print("admin config negative assertions: OK")
PY

"${QAQCTL[@]}" --admin-url http://127.0.0.1:19080 --admin-token dev-token \
  knowledge-profile status --tenant internal --profile engineering_v1 >"$TMP/cli-profile-status.json"
"${QAQCTL[@]}" --admin-url http://127.0.0.1:19080 --admin-token dev-token \
  knowledge-profile reload --tenant internal --profile engineering_v1 --expected-config-hash "$PROFILE_HASH" \
  >"$TMP/cli-profile-reload.json"
"${QAQCTL[@]}" verify-chain --tenant qaq-ops >"$TMP/ops-chain.json"
python - "$TMP/cli-profile-status.json" "$TMP/cli-profile-reload.json" "$TMP/ops-chain.json" "$TMP/qaq.db" <<'PY'
import json
import sqlite3
import sys
from pathlib import Path
status, reload, chain = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:4]]
assert status["profile_id"] == "engineering_v1", status
assert reload["profile_id"] == "engineering_v1", reload
assert chain["tenant"] == "qaq-ops" and chain["verified"] is True, chain
db = sqlite3.connect(sys.argv[4])
rows = db.execute("SELECT payload FROM events WHERE tenant_id='qaq-ops' ORDER BY seq").fetchall()
events = [json.loads(row[0])["event"] for row in rows]
db.close()
assert "knowledge_profile.reload_requested" in events, events
assert "knowledge_profile.reload_applied" in events, events
assert "config.reload_requested" in events, events
assert "config.reload_applied" in events, events
print("qaqctl admin HTTP and qaq-ops chain assertions: OK")
PY

"${QAQCTL[@]}" --admin-url http://127.0.0.1:19080 --admin-token dev-token \
  snapshot status --tenant internal >"$TMP/snapshot-status.json"
ACTIVE_VERSION="$(python - "$TMP/snapshot-status.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
active = response.get("active")
assert isinstance(active, dict), response
version = active.get("index_version")
assert isinstance(version, str) and version, active
assert isinstance(response.get("history"), list), response
print(version)
PY
)"

"${QAQCTL[@]}" doctor >"$TMP/doctor.json"
python - "$TMP/doctor.json" <<'PY'
import json
import sys
from pathlib import Path
report = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert report["ok"] is True, report
checks = {check["name"]: check for check in report["checks"]}
assert checks["tls_material"]["passed"] is True, report
assert all(check["passed"] for check in report["checks"]), report
print("qaqctl doctor assertions: OK")
PY

"${QAQCTL[@]}" --admin-url http://127.0.0.1:19080 --admin-token dev-token \
  snapshot rollback \
  --tenant internal \
  --index-version "$ACTIVE_VERSION" \
  --expected-active-index-version "$ACTIVE_VERSION" \
  --reason "mTLS smoke async rollback" \
  --wait \
  >"$TMP/snapshot-rollback.json"
python - "$TMP/snapshot-rollback.json" "$ACTIVE_VERSION" "$TMP/qaq.db" <<'PY'
import json
import sqlite3
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["job_type"] == "snapshot_rollback", response
assert response["status"] == "succeeded", response
assert response["index_version"] == sys.argv[2], response
db = sqlite3.connect(sys.argv[3])
rows = db.execute("SELECT payload FROM events WHERE tenant_id='qaq-ops' ORDER BY seq").fetchall()
events = [json.loads(row[0])["event"] for row in rows]
db.close()
assert "snapshot.rollback_requested" in events, events
assert "snapshot.rollback_completed" in events, events
print("qaqctl async snapshot rollback assertions: OK")
PY
python - "$TMP/snapshot-missing-request.json" <<'PY'
import json
import sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal"},
    "target_index_version": "missing-snapshot",
    "reason": "mTLS smoke missing snapshot negative",
}), encoding="utf-8")
PY
MISSING_STATUS="$(curl -sS -o "$TMP/snapshot-missing-submit.json" -w '%{http_code}' \
  -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/snapshot-missing-request.json" \
  http://127.0.0.1:19080/v1/admin/snapshot/rollback)"
[[ "$MISSING_STATUS" == "202" ]] || { echo "error: missing snapshot submit status=$MISSING_STATUS" >&2; exit 1; }
MISSING_JOB_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["job_id"])' "$TMP/snapshot-missing-submit.json")"
for _ in $(seq 1 100); do
  curl -fsS -H 'Authorization: Bearer dev-token' \
    "http://127.0.0.1:19080/v1/admin/jobs/$MISSING_JOB_ID?tenant=internal" >"$TMP/snapshot-missing-job.json"
  MISSING_JOB_STATE="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["status"])' "$TMP/snapshot-missing-job.json")"
  [[ "$MISSING_JOB_STATE" == "failed" || "$MISSING_JOB_STATE" == "succeeded" || "$MISSING_JOB_STATE" == "partial" || "$MISSING_JOB_STATE" == "cancelled" ]] && break
  sleep 0.1
done
[[ "$MISSING_JOB_STATE" == "failed" ]] || { echo "error: missing snapshot job status=$MISSING_JOB_STATE" >&2; exit 1; }
python - "$TMP/snapshot-missing-job.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["status"] == "failed", response
assert response["last_error"]["code"] == "not_found", response
print("admin snapshot missing-target negative assertion: OK")
PY

set +e
"$TMP/qaqctl" \
  --config "$TMP/config.toml" \
  --ca "$TMP/ca.crt" \
  --cert "$TMP/qaqd.crt" \
  --key "$TMP/qaqd.key" \
  --server-name localhost \
  job retry \
  --job-id "$JOB_ID" \
  --tenant internal \
  --reason "mTLS smoke negative identity preflight" \
  >"$TMP/rollback-forbidden.stdout" 2>"$TMP/rollback-forbidden.stderr"
FORBIDDEN_STATUS=$?
set -e
[[ "$FORBIDDEN_STATUS" -ne 0 ]] || { echo "error: qaqd certificate unexpectedly passed admin job retry" >&2; exit 1; }
python - "$TMP/rollback-forbidden.stderr" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["ok"] is False, response
error = response["error"]
assert error["code"] == "forbidden", response
assert 'require service identity "qaqctl"' in error["message"], response
assert 'got "qaqd"' in error["message"], response
print("mTLS client certificate identity preflight assertion: OK")
PY

UNAUTH_STATUS="$(curl -sS -o "$TMP/admin-unauth.json" -w '%{http_code}' \
  http://127.0.0.1:19080/v1/admin/knowledge-profile)"
FORBIDDEN_ADMIN_STATUS="$(curl -sS -o "$TMP/admin-forbidden.json" -w '%{http_code}' \
  -H 'Authorization: Bearer ordinary-token' \
  http://127.0.0.1:19080/v1/admin/knowledge-profile)"
CONFIG_FORBIDDEN_STATUS="$(curl -sS -o "$TMP/config-forbidden.json" -w '%{http_code}' \
  -H 'Authorization: Bearer dev-token' \
  http://127.0.0.1:19080/v1/admin/config)"
[[ "$UNAUTH_STATUS" == "401" && "$FORBIDDEN_ADMIN_STATUS" == "403" && "$CONFIG_FORBIDDEN_STATUS" == "403" ]] || {
  echo "error: admin auth negative statuses=$UNAUTH_STATUS/$FORBIDDEN_ADMIN_STATUS/$CONFIG_FORBIDDEN_STATUS" >&2
  exit 1
}
python - "$TMP/admin-unauth.json" "$TMP/admin-forbidden.json" <<'PY'
import json
import sys
from pathlib import Path
unauth, forbidden = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert unauth["error"]["code"] == "unauthorized", unauth
assert forbidden["error"]["code"] == "forbidden", forbidden
print("admin auth negative assertions: OK")
PY

curl -fsS -H 'Authorization: Bearer dev-token' \
  http://127.0.0.1:19080/v1/admin/knowledge-profile >"$TMP/knowledge-profiles.json"
python - "$TMP/knowledge-profiles.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["schema_version"] == "1", response
assert any(profile["profile_id"] == "engineering_v1" for profile in response["profiles"]), response
print("admin Bearer authorization assertion: OK")
PY

echo "[smoke-mtls] OK"
