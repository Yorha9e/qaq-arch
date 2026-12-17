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

mkdir -p var
TMP="$(mktemp -d "$ROOT/var/smoke.XXXXXX")"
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
from pathlib import Path
import sys
src, dst, tmp = sys.argv[1:]
text = Path(src).read_text(encoding="utf-8")
text = text.replace('"./var/qaq.db"', repr(str(Path(tmp) / "qaq.db")).replace("'", '"'))
text = text.replace('"./var/snapshots"', repr(str(Path(tmp) / "snapshots")).replace("'", '"'))
text = text.replace('"./var/uploads"', repr(str(Path(tmp) / "uploads")).replace("'", '"'))
text = text.replace('"./var/traces.jsonl"', repr(str(Path(tmp) / "traces.jsonl")).replace("'", '"'))
Path(dst).write_text(text, encoding="utf-8")
PY

export QAQ_TOKENS_JSON='[{"token":"dev-token","claims":{"subject":"smoke-user","tenant_id":"internal","projects":["project-example"],"orgs":[],"scopes":[],"global_write":true,"all_access":false}}]'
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

for url in http://127.0.0.1:19080/healthz http://127.0.0.1:19081/healthz http://127.0.0.1:19082/healthz http://127.0.0.1:18080/healthz; do
  ready=0
  for _ in $(seq 1 100); do
    if curl -fsS "$url" >/dev/null 2>&1; then ready=1; break; fi
    sleep 0.1
  done
  [[ "$ready" -eq 1 ]] || { echo "error: health check failed: $url" >&2; cat "$TMP"/*.log >&2; exit 1; }
done

for port in 19080 19081 19082; do
  curl -fsS "http://127.0.0.1:$port/metrics" >"$TMP/metrics-$port.txt"
  status="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/debug/pprof/")"
  [[ "$status" == "404" ]] || { echo "error: pprof status on admin port $port is $status, want 404" >&2; exit 1; }
done
python - "$TMP" <<'PY'
import sys
from pathlib import Path
tmp = Path(sys.argv[1])
core_metrics = {
    "qaq_up",
    "qaq_build_info",
    "qaq_trace_spans_total",
    "qaq_trace_export_errors_total",
    "qaq_jobs_backlog",
    "qaq_jobs_claimable",
    "qaq_sqlite_wal_bytes",
    "qaq_recall_engine_cache_hits_total",
    "qaq_recall_engine_cache_misses_total",
    "qaq_embedding_tokens_total",
    "qaq_process_cpu_seconds_total",
    "qaq_process_resident_memory_bytes",
}
for port in (19080, 19081, 19082):
    metrics = (tmp / f"metrics-{port}.txt").read_text(encoding="utf-8")
    names = {
        line.split("{", 1)[0].split()[0]
        for line in metrics.splitlines()
        if line.strip() and not line.startswith("#")
    }
    missing = core_metrics - names
    assert not missing, f"admin port {port} missing metrics: {sorted(missing)}"
print("admin metrics and pprof smoke assertions: OK")
PY

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","path":"docs/smoke.md","format":"md","content":"# Smoke\n\nQAQ architecture smoke test document.\n\n## 检索\n\nSearch should find this evidence.","scope":"project:project-example","project_id":"project-example","source_type":"project_doc"}' \
  http://127.0.0.1:18080/v1/ingest >"$TMP/ingest.json"

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","context":{"tenant_id":"internal","project_id":"project-example","policy_id":"default"},"query_text":"Search evidence","k":6,"include_raw_candidates":true}' \
  http://127.0.0.1:18080/v1/search >"$TMP/search.json"

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","context":{"tenant_id":"internal","project_id":"project-example","policy_id":"default","knowledge_profile_id":"product_ops_v1"},"query_text":"Search evidence","k":6}' \
  http://127.0.0.1:18080/v1/search >"$TMP/profile-search.json"

python - "$TMP/search.json" "$TMP" <<'PY'
import json
import sys
from pathlib import Path
search = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = Path(sys.argv[2])
context = {key: search["context"].get(key, "") for key in ("tenant_id", "project_id", "org_id", "policy_id", "knowledge_profile_id", "request_id", "trace_id")}
evidence_id = search["representatives"][0]["evidence_id"]
(tmp / "fetch-request.json").write_text(json.dumps({
    "schema_version": "1",
    "context": context,
    "evidence_id": evidence_id,
}), encoding="utf-8")
(tmp / "resolve-request.json").write_text(json.dumps({
    "schema_version": "1",
    "context": context,
    "evidence_id": evidence_id,
}), encoding="utf-8")
(tmp / "job-request.json").write_text(json.dumps({
    "schema_version": "1",
    "context": context,
    "job_type": "ingest",
    "idempotency_key": "smoke-async-1",
    "payload": {
        "path": "docs/async.md",
        "format": "md",
        "content": "# Async\n\nAsync job evidence.",
        "scope": "project:project-example",
        "project_id": "project-example",
        "source_type": "project_doc",
    },
}), encoding="utf-8")
PY

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/fetch-request.json" http://127.0.0.1:18080/v1/fetch/evidence >"$TMP/fetch.json"
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/resolve-request.json" http://127.0.0.1:18080/v1/resolve >"$TMP/resolve.json"
python - "$TMP/fetch.json" "$TMP" <<'PY'
import json
import sys
from pathlib import Path
fetch = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
tmp = Path(sys.argv[2])
evidence = fetch["evidence"]
quote = evidence["text"][:16]
base = {
    "schema_version": "1",
    "context": {key: fetch["context"].get(key, "") for key in ("tenant_id", "project_id", "org_id", "policy_id", "request_id", "trace_id")},
    "source_ref": evidence["source_ref"],
}
(tmp / "resolve-quote-request.json").write_text(json.dumps({**base, "quote": quote}), encoding="utf-8")
(tmp / "resolve-drift-request.json").write_text(json.dumps({**base, "quote": quote + "__missing__"}), encoding="utf-8")
(tmp / "resolve-unresolved-request.json").write_text(json.dumps({**base, "source_ref": "missing.md#~0", "quote": ""}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/resolve-quote-request.json" http://127.0.0.1:18080/v1/resolve >"$TMP/resolve-quote.json"
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/resolve-drift-request.json" http://127.0.0.1:18080/v1/resolve >"$TMP/resolve-drift.json"
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/resolve-unresolved-request.json" http://127.0.0.1:18080/v1/resolve >"$TMP/resolve-unresolved.json"
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/job-request.json" http://127.0.0.1:18080/v1/jobs >"$TMP/job.json"
JOB_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["job_id"])' "$TMP/job.json")"
for _ in $(seq 1 100); do
  curl -fsS -H 'Authorization: Bearer dev-token' "http://127.0.0.1:18080/v1/jobs/$JOB_ID" >"$TMP/job-status.json"
  STATUS="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["status"])' "$TMP/job-status.json")"
  [[ "$STATUS" == "succeeded" || "$STATUS" == "failed" || "$STATUS" == "partial" || "$STATUS" == "cancelled" ]] && break
  sleep 0.1
done
[[ "$STATUS" == "succeeded" ]] || { echo "error: async job status=$STATUS" >&2; cat "$TMP/job-status.json" >&2; exit 1; }

python - "$TMP" <<'PY'
import hashlib
import json
import sys
from pathlib import Path
tmp = Path(sys.argv[1])
content = b"# Uploaded Smoke\n\nUploaded smoke evidence is published through the two-stage upload path.\n"
(tmp / "upload-content.md").write_bytes(content)
(tmp / "upload-create.json").write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal", "project_id": "project-example", "policy_id": "default"},
    "package_format": "markdown_metadata_v1",
    "files": [{
        "file_id": "file-smoke-1",
        "path": "docs/uploaded-smoke.md",
        "format": "md",
        "size_bytes": len(content),
        "sha256": hashlib.sha256(content).hexdigest(),
    }],
}), encoding="utf-8")
PY

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: smoke-upload-create-1' --data-binary @"$TMP/upload-create.json" \
  http://127.0.0.1:18080/v1/uploads >"$TMP/upload-session.json"
UPLOAD_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["upload_id"])' "$TMP/upload-session.json")"
UPLOAD_JOB_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["job_id"])' "$TMP/upload-session.json")"
MANIFEST_SHA256="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["manifest_sha256"])' "$TMP/upload-session.json")"
curl -fsS -X PUT -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/octet-stream' \
  --data-binary @"$TMP/upload-content.md" \
  "http://127.0.0.1:18080/v1/uploads/$UPLOAD_ID/files/file-smoke-1" >"$TMP/upload-receipt.json"
python - "$TMP/upload-commit.json" "$MANIFEST_SHA256" <<'PY'
import json
import sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal", "project_id": "project-example", "policy_id": "default"},
    "manifest_sha256": sys.argv[2],
}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: smoke-upload-commit-1' --data-binary @"$TMP/upload-commit.json" \
  "http://127.0.0.1:18080/v1/uploads/$UPLOAD_ID/commit" >"$TMP/upload-commit-response.json"
for _ in $(seq 1 100); do
  curl -fsS -H 'Authorization: Bearer dev-token' "http://127.0.0.1:18080/v1/jobs/$UPLOAD_JOB_ID" >"$TMP/upload-job-status.json"
  STATUS="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["status"])' "$TMP/upload-job-status.json")"
  [[ "$STATUS" == "succeeded" || "$STATUS" == "failed" || "$STATUS" == "partial" || "$STATUS" == "cancelled" ]] && break
  sleep 0.1
done
[[ "$STATUS" == "succeeded" ]] || { echo "error: upload job status=$STATUS" >&2; cat "$TMP/upload-job-status.json" >&2; exit 1; }
curl -fsS -H 'Authorization: Bearer dev-token' "http://127.0.0.1:18080/v1/uploads/$UPLOAD_ID" >"$TMP/upload-session-final.json"

curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","trace_id":"smoke-feedback-1","type":"gap","content":"Missing operational knowledge","feedback_scope":"project:project-example","idempotency_key":"smoke-feedback-1"}' \
  http://127.0.0.1:18080/v1/feedback >"$TMP/feedback.json"
python - "$TMP/entry-job-request.json" <<'PY'
import json
import sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({
    "schema_version": "1",
    "context": {"tenant_id": "internal", "project_id": "project-example", "policy_id": "default"},
    "job_type": "entry_upsert",
    "idempotency_key": "smoke-entry-upsert-1",
    "payload": {"entry": {
        "path": "docs/governance-entry.md",
        "section": "Governance",
        "block_idx": 0,
        "text": "# Governance\n\nGovernance entry evidence is published by an async entry job.",
        "scope": "project:project-example",
        "project_id": "project-example",
        "status": "active",
        "source_type": "project_doc",
        "version": 1,
    }},
}), encoding="utf-8")
PY
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  --data-binary @"$TMP/entry-job-request.json" http://127.0.0.1:18080/v1/jobs >"$TMP/entry-job.json"
ENTRY_JOB_ID="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["job_id"])' "$TMP/entry-job.json")"
for _ in $(seq 1 100); do
  curl -fsS -H 'Authorization: Bearer dev-token' "http://127.0.0.1:18080/v1/jobs/$ENTRY_JOB_ID" >"$TMP/entry-job-status.json"
  STATUS="$(python -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8"))["status"])' "$TMP/entry-job-status.json")"
  [[ "$STATUS" == "succeeded" || "$STATUS" == "failed" || "$STATUS" == "partial" || "$STATUS" == "cancelled" ]] && break
  sleep 0.1
done
[[ "$STATUS" == "succeeded" ]] || { echo "error: entry job status=$STATUS" >&2; cat "$TMP/entry-job-status.json" >&2; exit 1; }
curl -fsS -H 'Authorization: Bearer dev-token' -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","context":{"tenant_id":"internal","project_id":"project-example","policy_id":"default"},"query_text":"Governance entry evidence","k":6}' \
  http://127.0.0.1:18080/v1/search >"$TMP/governance-search.json"
python - "$TMP/feedback.json" "$TMP/entry-job-status.json" "$TMP/governance-search.json" <<'PY'
import json
import sys
from pathlib import Path
feedback, entry, search = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert feedback["state_version"] >= 1, feedback
assert entry["status"] == "succeeded", entry
assert any("Governance entry evidence" in item["text"] for item in search["representatives"]), search
print("governance smoke assertions: OK")
PY

python - "$TMP/ingest.json" "$TMP/search.json" "$TMP/profile-search.json" "$TMP/fetch.json" "$TMP/resolve.json" "$TMP/resolve-quote.json" "$TMP/resolve-drift.json" "$TMP/resolve-unresolved.json" "$TMP/job-status.json" "$TMP/upload-receipt.json" "$TMP/upload-job-status.json" "$TMP/upload-session-final.json" <<'PY'
import json
import sys
from pathlib import Path
ingest, search, profile_search, fetch, resolve, resolve_quote, resolve_drift, resolve_unresolved, job, upload_receipt, upload_job, upload_session = [json.loads(Path(path).read_text(encoding="utf-8")) for path in sys.argv[1:]]
assert ingest["chunk_count"] >= 1, ingest
assert ingest["entry_ids"], ingest
assert search["representatives"], search
assert search["context"]["knowledge_profile_id"] == "engineering_v1", search
assert search["context"]["knowledge_profile_version"] and search["context"]["knowledge_config_hash"], search
assert profile_search["context"]["knowledge_profile_id"] == "product_ops_v1", profile_search
assert profile_search["representatives"], profile_search
assert any("Search should find" in item["text"] for item in search["representatives"]), search
assert all("text" not in item for item in search["raw_candidates"]), search
governance_keys = {"canonical_id", "alias", "folded_into", "conflict", "conflict_with", "anchor_state", "status", "version", "date", "source_type"}
assert all(governance_keys <= set(item) for item in search["raw_candidates"] + search["representatives"]), search
assert all(item["folded_into"] is None for item in search["representatives"]), search
assert "supersedes_id" in search["representatives"][0], search
assert fetch["evidence"]["text"], fetch
assert "supersedes_id" in fetch["evidence"], fetch
assert resolve["state"] == "resolved", resolve
assert "supersedes_id" in resolve["entry"], resolve
assert resolve_quote["state"] == "resolved", resolve_quote
assert resolve_drift["state"] == "drifted", resolve_drift
assert resolve_unresolved["state"] == "unresolved", resolve_unresolved
assert resolve_unresolved["citation"] is None and resolve_unresolved["entry"] is None, resolve_unresolved
assert job["status"] == "succeeded", job
assert upload_receipt["status"] == "verified", upload_receipt
assert upload_job["status"] == "succeeded", upload_job
assert upload_session["status"] == "succeeded", upload_session
assert upload_session["job_id"] == upload_job["job_id"], upload_session
print("smoke assertions: OK")
PY

python - "$TMP/traces.jsonl" <<'PY'
import json
import sys
from pathlib import Path
path = Path(sys.argv[1])
assert path.is_file() and path.stat().st_size > 0, "qaqd trace file is empty"
records = [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
kinds = {record["kind"] for record in records}
assert {"search", "fetch_evidence", "resolve", "job_submit", "upload_create", "index_search", "job_stage"} <= kinds, kinds
assert all(record.get("trace_id") for record in records), records

def positive_duration(record):
    value = record["fields"].get("duration_ms")
    return isinstance(value, (int, float)) and not isinstance(value, bool) and value > 0

qaqd_records = [record for record in records if record["service"] == "qaqd"]
assert qaqd_records, records
assert all(positive_duration(record) for record in qaqd_records), qaqd_records
stages = {"created", "uploading", "uploaded", "committed", "validating", "ingesting", "indexing", "succeeded", "failed", "partial", "cancelled", "dead_letter", "running"}
job_stage_records = [record for record in records if record["kind"] == "job_stage"]
assert job_stage_records, records
assert all(record["fields"].get("stage") in stages and positive_duration(record) for record in job_stage_records), job_stage_records
assert any(record["fields"].get("knowledge_profile_id") == "engineering_v1" for record in records), records
assert any(record["fields"].get("knowledge_profile_id") == "product_ops_v1" for record in records), records
text = path.read_text(encoding="utf-8")
assert "Search evidence" not in text and "dev-token" not in text, "sensitive request data leaked into trace"
print("trace smoke assertions: OK")
PY

python - "$TMP/qaq.db" <<'PY'
import json
import sqlite3
import sys
db = sqlite3.connect(sys.argv[1])
rows = db.execute("SELECT payload FROM events WHERE tenant_id='qaq-ops' ORDER BY seq").fetchall()
events = [json.loads(row[0])["event"] for row in rows]
assert "snapshot.activation_requested" in events, events
assert "snapshot.activation_completed" in events, events
db.close()
print("snapshot audit smoke assertions: OK")
PY

"$TMP/qaqctl" --config "$TMP/config.toml" verify-chain --tenant internal
"$TMP/qaqctl" contract audit --root "$ROOT"
echo "[smoke] OK"
