#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$ROOT/var"

python - "$TMP/legacy.db" <<'PY'
import hashlib
import sqlite3
import sys

path = sys.argv[1]
db = sqlite3.connect(path)
db.executescript("""
CREATE TABLE entries(
  id TEXT PRIMARY KEY,
  content_hash TEXT UNIQUE,
  path TEXT NOT NULL,
  section TEXT NOT NULL DEFAULT '',
  block_idx INTEGER NOT NULL DEFAULT 0,
  quote_prefix TEXT NOT NULL DEFAULT '',
  quote_suffix TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL,
  scope TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  source_type TEXT NOT NULL DEFAULT '',
  source_file_hash TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1,
  supersedes_id TEXT NOT NULL DEFAULT '',
  created_seq INTEGER NOT NULL DEFAULT 0,
  updated_seq INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE chunks(
  chunk_id TEXT PRIMARY KEY,
  text TEXT NOT NULL,
  entry_ids TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  scope TEXT NOT NULL,
  status TEXT NOT NULL
);
CREATE TABLE vectors(chunk_id TEXT PRIMARY KEY, embedding BLOB NOT NULL, dim INTEGER NOT NULL);
CREATE TABLE relations(
  from_id TEXT NOT NULL,
  relation TEXT NOT NULL,
  to_id TEXT NOT NULL,
  created_seq INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(from_id, relation, to_id)
);
CREATE TABLE events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  wall_ts INTEGER NOT NULL,
  actor TEXT NOT NULL,
  payload TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  hash TEXT NOT NULL
);
CREATE TABLE projects(id TEXT PRIMARY KEY, name TEXT, scope TEXT);
CREATE TABLE gov_manifest(
  manifest_key TEXT PRIMARY KEY,
  project_id TEXT,
  doc_id TEXT,
  head_commit TEXT,
  schema_version TEXT,
  body TEXT,
  updated_at INTEGER
);
CREATE TABLE feedback_idempotency(
  scope TEXT NOT NULL,
  key TEXT NOT NULL,
  seq INTEGER NOT NULL,
  PRIMARY KEY(scope, key)
);
CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);
""")
db.execute("INSERT INTO meta(k,v) VALUES('ignored','yes')")
db.execute("""INSERT INTO entries(
  id,content_hash,path,section,block_idx,quote_prefix,quote_suffix,text,scope,project_id,
  status,source_type,source_file_hash,version,supersedes_id,created_seq,updated_seq)
  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)""", (
  "e_legacy", "historical-hash", "docs/legacy.md", "构建", 0,
  "legacy body", "legacy body", "legacy body", "project:project-example", "project-example",
  "active", "project_doc", "file-hash", 1, "", 1, 1,
))
db.execute("INSERT INTO chunks(chunk_id,text,entry_ids,project_id,scope,status) VALUES(?,?,?,?,?,?)",
           ("c_legacy", "legacy body", '["e_legacy"]', "project-example", "project:project-example", "active"))
db.execute("INSERT INTO vectors(chunk_id,embedding,dim) VALUES(?,?,?)", ("c_legacy", b"\x00\x00\x80\x3f", 1))
db.execute("INSERT INTO relations(from_id,relation,to_id,created_seq) VALUES(?,?,?,?)",
           ("e_legacy", "alias", "e_canonical", 1))
db.execute("INSERT INTO projects(id,name,scope) VALUES(?,?,?)", ("project-example", "Example", "project:project-example"))
db.execute("INSERT INTO gov_manifest(manifest_key,project_id,doc_id,head_commit,schema_version,body,updated_at) VALUES(?,?,?,?,?,?,?)",
           ("manifest-1", "project-example", "doc-1", "commit-1", "gov-v1", "{}", 1))
db.execute("INSERT INTO feedback_idempotency(scope,key,seq) VALUES(?,?,?)", ("project:project-example", "feedback-1", 1))
prev = ""
for seq, payload in enumerate(["payload-one", "payload-two"], start=1):
    digest = hashlib.sha256(payload.encode("utf-8") + b"\x1f" + prev.encode("ascii")).hexdigest()
    db.execute("INSERT INTO events(seq,wall_ts,actor,payload,prev_hash,hash) VALUES(?,?,?,?,?,?)",
               (seq, seq * 1000, "legacy", payload, prev, digest))
    prev = digest
db.commit()
db.close()
PY

SOURCE_BEFORE="$(sha256sum "$TMP/legacy.db" | cut -d' ' -f1)"
cp "$ROOT/deploy/config.example.toml" "$TMP/config.toml"
python - "$TMP/config.toml" "$TMP/target.db" <<'PY'
import json
import sys
from pathlib import Path
config_path, target = sys.argv[1:]
text = Path(config_path).read_text(encoding="utf-8")
text = text.replace('path = "./var/qaq.db"', "path = " + json.dumps(target))
Path(config_path).write_text(text, encoding="utf-8")
PY
export QAQ_ACTOR="migration-drill"
(
  cd "$ROOT"
  go build -o "$TMP/qaqctl" ./cmd/qaqctl
)

"$TMP/qaqctl" --config "$TMP/config.toml" migration expand --target "$TMP/target.db" >"$TMP/expand.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration backfill \
  --source "$TMP/legacy.db" --target "$TMP/target.db" --tenant internal --batch-size 1 >"$TMP/backfill.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration verify \
  --source "$TMP/legacy.db" --target "$TMP/target.db" --tenant internal >"$TMP/verify.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration status \
  --target "$TMP/target.db" --tenant internal >"$TMP/status.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration switch \
  --tenant internal --project project-example --mode new >"$TMP/switch.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration rollback \
  --tenant internal --project project-example --mode dual >"$TMP/rollback.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration clear \
  --tenant internal --project project-example >"$TMP/clear.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration switch \
  --tenant internal --project project-example --mode new >"$TMP/switch-final.json"
"$TMP/qaqctl" --config "$TMP/config.toml" migration contract-plan \
  --tenant internal --project project-example >"$TMP/contract-plan.json"
"$TMP/qaqctl" --config "$TMP/config.toml" config validate >"$TMP/config-validate.json"

SOURCE_AFTER="$(sha256sum "$TMP/legacy.db" | cut -d' ' -f1)"
python - "$TMP" "$SOURCE_BEFORE" "$SOURCE_AFTER" "$ROOT/var/migration-drill-report.json" <<'PY'
import hashlib
import json
import sqlite3
import sys
import tomllib
from pathlib import Path

tmp = Path(sys.argv[1])
source_before, source_after, output = sys.argv[2:]
load = lambda name: json.loads((tmp / name).read_text(encoding="utf-8"))
expand = load("expand.json")
backfill = load("backfill.json")
verify = load("verify.json")
status = load("status.json")
switch = load("switch.json")
rollback = load("rollback.json")
clear = load("clear.json")
switch_final = load("switch-final.json")
contract = load("contract-plan.json")
config_validate = load("config-validate.json")
assert source_before == source_after, "source database changed during migration"
assert expand["ok"] and expand["target_schema_version"] == 8, expand
assert backfill["ok"] and len(backfill["tables"]) == 8, backfill
assert all(table["matched"] for table in backfill["tables"]), backfill
assert verify["ok"] and verify["event_chain"]["verified"], verify
assert status["ok"] and status["states"], status
assert switch["ok"] and switch["mode"] == "new", switch
assert rollback["ok"] and rollback["mode"] == "dual", rollback
assert clear["ok"] and clear["action"] == "clear", clear
assert switch_final["ok"] and switch_final["mode"] == "new", switch_final
assert contract["ok"] and contract["requires_approval"], contract
assert config_validate["ok"], config_validate
config = tomllib.loads((tmp / "config.toml").read_text(encoding="utf-8"))
assert config["migration"]["project_modes"]["internal/project-example"] == "new", config

source_db = sqlite3.connect(tmp / "legacy.db")
target_db = sqlite3.connect(tmp / "target.db")
source_events = source_db.execute("SELECT seq, wall_ts, actor, payload, prev_hash, hash FROM events ORDER BY seq").fetchall()
internal_events = target_db.execute("SELECT seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id='internal' ORDER BY seq").fetchall()
assert source_events == internal_events, "migration audit modified the internal event chain"
ops_events = target_db.execute("SELECT seq, wall_ts, actor, payload, prev_hash, hash FROM events WHERE tenant_id='qaq-ops' ORDER BY seq").fetchall()
assert len(ops_events) >= 14, f"ops audit event count = {len(ops_events)}, want at least 14"
previous_hash = ""
audit_events = []
for expected_seq, (seq, wall_ts, actor, payload, prev_hash, event_hash) in enumerate(ops_events, start=1):
    assert seq == expected_seq, f"ops audit seq gap at {seq}"
    assert prev_hash == previous_hash, f"ops audit prev_hash mismatch at {seq}"
    payload_bytes = payload.encode("utf-8") if isinstance(payload, str) else payload
    digest = hashlib.sha256(payload_bytes + b"\x1f" + prev_hash.encode("ascii")).hexdigest()
    assert event_hash == digest, f"ops audit hash mismatch at {seq}"
    previous_hash = event_hash
    body = json.loads(payload_bytes)
    assert body["schema_version"] == "1" and body["actor"] == "migration-drill", body
    audit_events.append({"seq": seq, "event": body["event"], "actor": body["actor"], "details": body.get("details", {})})
event_names = {item["event"] for item in audit_events}
expected_names = {
    "migration.expand_started", "migration.expand_completed",
    "migration.backfill_started", "migration.backfill_completed",
    "migration.verify_started", "migration.verify_completed",
    "config.migration_change_requested", "config.migration_change_applied",
}
assert expected_names <= event_names, event_names
source_db.close()
target_db.close()

report = {
    "schema_version": "1",
    "ok": True,
    "source_checksum_before": source_before,
    "source_checksum_after": source_after,
    "target_schema_version": expand["target_schema_version"],
    "tables": backfill["tables"],
    "event_chain": verify["event_chain"],
    "audit": {
        "ops_tenant": "qaq-ops",
        "internal_chain_unchanged": True,
        "ops_event_count": len(audit_events),
        "events": audit_events,
    },
    "switch": switch,
    "rollback": rollback,
    "clear": clear,
    "contract_plan": contract,
}
Path(output).write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
print("migration drill assertions: OK")
PY

echo "[migration-drill] report: $ROOT/var/migration-drill-report.json"
