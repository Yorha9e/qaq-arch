#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
# shellcheck source=scripts/tools.versions.env
source "$ROOT/scripts/tools.versions.env"

command -v go >/dev/null 2>&1 || { echo "error: Go is required" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "error: curl is required" >&2; exit 1; }
command -v python >/dev/null 2>&1 || { echo "error: Python 3.11+ is required" >&2; exit 1; }
GO_VERSION_TEXT="$(go version | awk '{print $3}')"
[[ "$GO_VERSION_TEXT" == "go$GO_VERSION" ]] || { echo "error: Go $GO_VERSION is required; found $GO_VERSION_TEXT" >&2; exit 1; }

umask 077
mkdir -p var
TMP="$(mktemp -d "$ROOT/var/backup-restore-drill.XXXXXX")"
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

python - "$ROOT/deploy/config.example.toml" "$TMP/config.toml" "$TMP" <<'PY'
import json
from pathlib import Path
import sys

src, dst, tmp = sys.argv[1:]
root = Path(tmp)
text = Path(src).read_text(encoding="utf-8")
for old, name in (
    ('"./var/qaq.db"', "qaq.db"),
    ('"./var/snapshots"', "snapshots"),
    ('"./var/uploads"', "uploads"),
    ('"./var/traces.jsonl"', "traces.jsonl"),
):
    if old not in text:
        raise SystemExit(f"config template is missing {old}")
    text = text.replace(old, json.dumps(str(root / name)), 1)
Path(dst).write_text(text, encoding="utf-8")
PY

export QAQ_TOKENS_JSON='[{"token":"drill-token","claims":{"subject":"backup-drill","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":["admin:read","admin:write"],"global_write":true,"all_access":false}}]'
export GOFLAGS="-mod=readonly"
export GOTOOLCHAIN=auto
export GOENV=off
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

for cmd in qaqd qaq-worker qaq-index qaqctl; do
  go build -o "$TMP/$cmd" "./cmd/$cmd"
done

start_worker() {
  local config="$1"
  "$TMP/qaq-worker" --config "$config" >"$TMP/worker.log" 2>&1 &
  WORKER_PID=$!
  PIDS+=("$WORKER_PID")
}
start_index() {
  local config="$1"
  "$TMP/qaq-index" --config "$config" >"$TMP/index.log" 2>&1 &
  INDEX_PID=$!
  PIDS+=("$INDEX_PID")
}
start_qaqd() {
  local config="$1"
  "$TMP/qaqd" --config "$config" >"$TMP/qaqd.log" 2>&1 &
  QAQD_PID=$!
  PIDS+=("$QAQD_PID")
}
stop_process() {
  local pid="$1"
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
}
wait_health() {
  local url="$1"
  for _ in $(seq 1 150); do
    if curl -fsS "$url" >/dev/null 2>&1; then return 0; fi
    sleep 0.1
  done
  echo "error: health check failed: $url" >&2
  cat "$TMP"/*.log >&2
  return 1
}

start_worker "$TMP/config.toml"
for _ in $(seq 1 100); do [[ -f "$TMP/qaq.db" ]] && break; sleep 0.1; done
[[ -f "$TMP/qaq.db" ]] || { echo "error: worker did not create SQLite database" >&2; exit 1; }
start_index "$TMP/config.toml"
start_qaqd "$TMP/config.toml"
wait_health http://127.0.0.1:19081/healthz
wait_health http://127.0.0.1:19082/healthz
wait_health http://127.0.0.1:19080/healthz
wait_health http://127.0.0.1:18080/healthz

for index in 1 2 3; do
  curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
    -d "{\"schema_version\":\"1\",\"path\":\"docs/drill-$index.md\",\"format\":\"md\",\"content\":\"# Drill $index\\n\\nBackup restore drill evidence $index.\",\"scope\":\"project:project-example\",\"project_id\":\"project-example\",\"source_type\":\"project_doc\"}" \
    http://127.0.0.1:18080/v1/ingest >"$TMP/ingest-$index.json"
done

SEARCH_REQUEST='{"schema_version":"1","context":{"tenant_id":"internal","project_id":"project-example","policy_id":"default"},"query_text":"Backup restore drill evidence","k":6,"include_raw_candidates":true}'
curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
  -d "$SEARCH_REQUEST" http://127.0.0.1:18080/v1/search >"$TMP/search-before.json"
python - "$TMP/search-before.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["representatives"], response
print("pre-backup search assertion: OK")
PY

BEFORE_SEQ="$(python - "$TMP/qaq.db" <<'PY'
import sqlite3
import sys
db = sqlite3.connect(sys.argv[1])
print(db.execute("SELECT COALESCE(MAX(seq),0) FROM events WHERE tenant_id='internal'").fetchone()[0])
db.close()
PY
)"
ACTIVE_VERSION="$(python - "$TMP/qaq.db" <<'PY'
import sqlite3
import sys
db = sqlite3.connect(sys.argv[1])
row = db.execute("SELECT index_version FROM active_snapshots WHERE tenant_id='internal'").fetchone()
assert row, "active snapshot pointer is missing"
print(row[0])
db.close()
PY
)"

BACKUP_DIR="$TMP/backup"
"$TMP/qaqctl" --config "$TMP/config.toml" backup create \
  --output "$BACKUP_DIR" --mode online >"$TMP/backup-create.json"
"$TMP/qaqctl" backup verify --backup "$BACKUP_DIR" >"$TMP/backup-verify.json"
python - "$TMP/backup-create.json" "$TMP/backup-verify.json" <<'PY'
import json
import sys
from pathlib import Path
created, verified = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert created["mode"] == "online" and created["database_sha256"], created
assert verified["file_count"] >= 3 and verified["active_snapshots"] == 1, verified
print("online backup and verify assertions: OK")
PY

stop_process "$INDEX_PID"
INDEX_PID=""
start_index "$TMP/config.toml"
wait_health http://127.0.0.1:19082/healthz
curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
  -d "$SEARCH_REQUEST" http://127.0.0.1:18080/v1/search >"$TMP/search-after-index-restart.json"
python - "$TMP/search-after-index-restart.json" <<'PY'
import json
import sys
from pathlib import Path
response = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert response["representatives"], response
print("index restart active snapshot recovery assertion: OK")
PY

stop_process "$QAQD_PID"
stop_process "$INDEX_PID"
stop_process "$WORKER_PID"
QAQD_PID=""
INDEX_PID=""
WORKER_PID=""
PIDS=()

RESTORE_ROOT="$TMP/restored"
mkdir -p "$RESTORE_ROOT"
RESTORE_STARTED_MS="$(date +%s%3N)"
"$TMP/qaqctl" backup restore \
  --backup "$BACKUP_DIR" \
  --database "$RESTORE_ROOT/qaq.db" \
  --snapshot-root "$RESTORE_ROOT/snapshots" \
  --upload-root "$RESTORE_ROOT/uploads" >"$TMP/backup-restore.json"
python - "$ROOT/deploy/config.example.toml" "$RESTORE_ROOT/config.toml" "$RESTORE_ROOT" <<'PY'
import json
from pathlib import Path
import sys
src, dst, root = sys.argv[1:]
root = Path(root)
text = Path(src).read_text(encoding="utf-8")
for old, name in (
    ('"./var/qaq.db"', "qaq.db"),
    ('"./var/snapshots"', "snapshots"),
    ('"./var/uploads"', "uploads"),
    ('"./var/traces.jsonl"', "traces.jsonl"),
):
    text = text.replace(old, json.dumps(str(root / name)), 1)
Path(dst).write_text(text, encoding="utf-8")
PY
start_worker "$RESTORE_ROOT/config.toml"
start_index "$RESTORE_ROOT/config.toml"
start_qaqd "$RESTORE_ROOT/config.toml"
wait_health http://127.0.0.1:19081/healthz
wait_health http://127.0.0.1:19082/healthz
wait_health http://127.0.0.1:19080/healthz
wait_health http://127.0.0.1:18080/healthz
curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
  -d "$SEARCH_REQUEST" http://127.0.0.1:18080/v1/search >"$TMP/search-restored.json"
RESTORE_FINISHED_MS="$(date +%s%3N)"

python - "$TMP/search-restored.json" "$TMP/fetch-request.json" "$TMP/resolve-request.json" <<'PY'
import json
import sys
from pathlib import Path
search = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
assert search["representatives"], search
evidence = search["representatives"][0]
context = {key: search["context"].get(key, "") for key in ("tenant_id", "project_id", "org_id", "policy_id", "request_id", "trace_id")}
Path(sys.argv[2]).write_text(json.dumps({"schema_version": "1", "context": context, "evidence_id": evidence["evidence_id"]}), encoding="utf-8")
Path(sys.argv[3]).write_text(json.dumps({"schema_version": "1", "context": context, "source_ref": evidence["source_ref"], "quote": evidence["text"][:16]}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/fetch-request.json" http://127.0.0.1:18080/v1/fetch/evidence >"$TMP/fetch-restored.json"
curl -fsS -H 'Authorization: Bearer drill-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/resolve-request.json" http://127.0.0.1:18080/v1/resolve >"$TMP/resolve-restored.json"
"$TMP/qaqctl" --config "$RESTORE_ROOT/config.toml" verify-chain --tenant internal >"$TMP/chain-internal.json"
"$TMP/qaqctl" --config "$RESTORE_ROOT/config.toml" verify-chain --tenant qaq-ops >"$TMP/chain-ops.json"

CORRUPT_DIR="$TMP/corrupt-backup"
cp -R "$BACKUP_DIR" "$CORRUPT_DIR"
CORRUPT_FILE="$(python - "$CORRUPT_DIR" <<'PY'
import sys
from pathlib import Path
root = Path(sys.argv[1])
for path in sorted((root / "snapshots").rglob("*")):
    if path.is_file():
        print(path)
        break
PY
)"
[[ -n "$CORRUPT_FILE" ]] || { echo "error: no snapshot artifact found for corruption test" >&2; exit 1; }
python - "$CORRUPT_FILE" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
data = bytearray(path.read_bytes())
data[0] ^= 0xFF
path.write_bytes(data)
PY
set +e
"$TMP/qaqctl" backup verify --backup "$CORRUPT_DIR" >"$TMP/corrupt-verify.stdout" 2>"$TMP/corrupt-verify.stderr"
CORRUPT_STATUS=$?
set -e
[[ "$CORRUPT_STATUS" -ne 0 ]] || { echo "error: corrupted backup passed verify" >&2; exit 1; }
python - "$TMP/corrupt-verify.stderr" <<'PY'
import sys
from pathlib import Path
message = Path(sys.argv[1]).read_text(encoding="utf-8").lower()
assert "checksum" in message, message
PY
CORRUPT_DB_DIR="$TMP/corrupt-db-backup"
cp -R "$BACKUP_DIR" "$CORRUPT_DB_DIR"
python - "$CORRUPT_DB_DIR/qaq.db" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
data = bytearray(path.read_bytes())
data[0] ^= 0xFF
path.write_bytes(data)
PY
set +e
"$TMP/qaqctl" backup verify --backup "$CORRUPT_DB_DIR" >"$TMP/corrupt-db-verify.stdout" 2>"$TMP/corrupt-db-verify.stderr"
CORRUPT_DB_STATUS=$?
set -e
[[ "$CORRUPT_DB_STATUS" -ne 0 ]] || { echo "error: corrupted database backup passed verify" >&2; exit 1; }
python - "$TMP/corrupt-db-verify.stderr" <<'PY'
import sys
from pathlib import Path
message = Path(sys.argv[1]).read_text(encoding="utf-8").lower()
assert "checksum" in message, message
PY

stop_process "$QAQD_PID"
stop_process "$INDEX_PID"
stop_process "$WORKER_PID"
QAQD_PID=""
INDEX_PID=""
WORKER_PID=""
PIDS=()

set +e
"$TMP/qaqctl" backup restore \
  --backup "$BACKUP_DIR" \
  --database "$RESTORE_ROOT/qaq.db" \
  --snapshot-root "$RESTORE_ROOT/snapshots" \
  --upload-root "$RESTORE_ROOT/uploads" \
  >"$TMP/restore-overwrite.stdout" 2>"$TMP/restore-overwrite.stderr"
OVERWRITE_STATUS=$?
set -e
[[ "$OVERWRITE_STATUS" -ne 0 ]] || { echo "error: restore overwrote existing target without --force" >&2; exit 1; }
"$TMP/qaqctl" backup restore \
  --backup "$BACKUP_DIR" \
  --database "$RESTORE_ROOT/qaq.db" \
  --snapshot-root "$RESTORE_ROOT/snapshots" \
  --upload-root "$RESTORE_ROOT/uploads" \
  --force --confirm-stopped >"$TMP/restore-force.json"

set +e
"$TMP/qaqctl" --config "$RESTORE_ROOT/config.toml" backup create \
  --output "$TMP/offline-without-confirm" --mode offline \
  >"$TMP/offline-without-confirm.stdout" 2>"$TMP/offline-without-confirm.stderr"
OFFLINE_STATUS=$?
set -e
[[ "$OFFLINE_STATUS" -ne 0 ]] || { echo "error: offline backup succeeded without --confirm-stopped" >&2; exit 1; }

FAILCLOSED_ROOT="$TMP/failclosed"
cp -R "$RESTORE_ROOT" "$FAILCLOSED_ROOT"
python - "$ROOT/deploy/config.example.toml" "$FAILCLOSED_ROOT/config.toml" "$FAILCLOSED_ROOT" <<'PY'
import json
from pathlib import Path
import sys
src, dst, root = sys.argv[1:]
root = Path(root)
text = Path(src).read_text(encoding="utf-8")
for old, name in (
    ('"./var/qaq.db"', "qaq.db"),
    ('"./var/snapshots"', "snapshots"),
    ('"./var/uploads"', "uploads"),
    ('"./var/traces.jsonl"', "traces.jsonl"),
):
    text = text.replace(old, json.dumps(str(root / name)), 1)
Path(dst).write_text(text, encoding="utf-8")
PY
FAILCLOSED_ARTIFACT="$(python - "$FAILCLOSED_ROOT" <<'PY'
import sqlite3
import sys
from pathlib import Path
root = Path(sys.argv[1])
db = sqlite3.connect(root / "qaq.db")
row = db.execute("""SELECT m.artifact_uri FROM active_snapshots a
JOIN snapshot_manifests m ON m.tenant_id=a.tenant_id AND m.index_version=a.index_version
WHERE a.tenant_id='internal'""").fetchone()
db.close()
assert row, "active snapshot pointer is missing"
artifact = Path(row[0])
print(artifact if artifact.is_absolute() else root / "snapshots" / artifact)
PY
)"
[[ -n "$FAILCLOSED_ARTIFACT" ]] || { echo "error: no artifact found for fail-closed test" >&2; exit 1; }
python - "$FAILCLOSED_ARTIFACT" <<'PY'
import sys
from pathlib import Path
path = Path(sys.argv[1])
data = bytearray(path.read_bytes())
data[0] ^= 0xFF
path.write_bytes(data)
PY
set +e
"$TMP/qaq-index" --config "$FAILCLOSED_ROOT/config.toml" >"$TMP/failclosed-index.log" 2>&1
FAILCLOSED_STATUS=$?
set -e
[[ "$FAILCLOSED_STATUS" -ne 0 ]] || { echo "error: qaq-index started with a corrupt active artifact" >&2; exit 1; }

RESTORE_MS=$((RESTORE_FINISHED_MS - RESTORE_STARTED_MS))
python - "$TMP" "$ROOT/var/backup-restore-drill-report.json" "$BEFORE_SEQ" "$ACTIVE_VERSION" "$RESTORE_MS" <<'PY'
import hashlib
import json
import sqlite3
import sys
from pathlib import Path

tmp = Path(sys.argv[1])
output = Path(sys.argv[2])
before_seq = int(sys.argv[3])
active_version = sys.argv[4]
rto_ms = int(sys.argv[5])
rto_seconds = round(rto_ms / 1000, 3)
load = lambda name: json.loads((tmp / name).read_text(encoding="utf-8"))
created = load("backup-create.json")
verified = load("backup-verify.json")
restored = load("backup-restore.json")
search = load("search-restored.json")
fetch = load("fetch-restored.json")
resolve = load("resolve-restored.json")
internal_chain = load("chain-internal.json")
ops_chain = load("chain-ops.json")
assert search["representatives"], search
assert fetch["evidence"]["entry_id"], fetch
assert resolve["citation"]["source_ref"], resolve
assert internal_chain["verified"] is True and ops_chain["verified"] is True, (internal_chain, ops_chain)
db = sqlite3.connect(tmp / "restored" / "qaq.db")
after_seq = db.execute("SELECT COALESCE(MAX(seq),0) FROM events WHERE tenant_id='internal'").fetchone()[0]
restored_active = db.execute("SELECT index_version FROM active_snapshots WHERE tenant_id='internal'").fetchone()[0]
integrity = db.execute("PRAGMA integrity_check").fetchone()[0]
db.close()
assert integrity == "ok", integrity
assert after_seq == before_seq, (before_seq, after_seq)
assert restored_active == active_version, (active_version, restored_active)
report = {
    "schema_version": "1",
    "ok": True,
    "mode": "online",
    "rpo_events": after_seq - before_seq,
    "rto_ms": rto_ms,
    "rto_seconds": rto_seconds,
    "recovery_point_event_seq": after_seq,
    "active_index_version": restored_active,
    "integrity_check": integrity,
    "backup": created,
    "verify": verified,
    "restore": restored,
    "internal_chain": internal_chain,
    "ops_chain": ops_chain,
    "corrupt_backup_rejected": True,
    "corrupt_database_rejected": True,
    "overwrite_without_force_rejected": True,
    "force_restore_with_confirmation": True,
    "offline_without_confirmation_rejected": True,
    "index_fail_closed_on_corrupt_artifact": True,
}
output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
print(f"backup restore drill assertions: OK (RPO={report['rpo_events']} events, RTO={rto_ms}ms)")
PY

echo "[backup-restore-drill] report: $ROOT/var/backup-restore-drill-report.json"
