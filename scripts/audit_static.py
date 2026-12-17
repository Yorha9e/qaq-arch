#!/usr/bin/env python3
"""Static audit for qaq-arch workflow assets and deploy profiles."""

from __future__ import annotations

import importlib.util
import ipaddress
import json
import re
import sys
import tomllib
from pathlib import Path
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parent.parent
ERRORS: list[str] = []


def fail(message: str) -> None:
    ERRORS.append(message)


def read(relative: str) -> str:
    path = ROOT / relative
    if not path.is_file():
        fail(f"missing required file: {relative}")
        return ""
    return path.read_text(encoding="utf-8")


def load_toml(relative: str) -> dict:
    path = ROOT / relative
    if not path.is_file():
        fail(f"missing TOML file: {relative}")
        return {}
    try:
        with path.open("rb") as handle:
            return tomllib.load(handle)
    except (OSError, tomllib.TOMLDecodeError) as exc:
        fail(f"invalid TOML {relative}: {exc}")
        return {}


def loopback_host(address: str) -> bool:
    value = address.strip()
    if value.startswith("["):
        host = value[1 : value.find("]")]
    else:
        host = value.rsplit(":", 1)[0]
    if host.lower() == "localhost":
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def audit_plugin_contract() -> None:
    openapi_path = ROOT / "api/openapi/openapi.json"
    try:
        openapi = json.loads(openapi_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        fail(f"could not read OpenAPI contract: {exc}")
    else:
        paths = openapi.get("paths", {}) if isinstance(openapi, dict) else {}
        for endpoint in ("/v1/search", "/v1/retrieve"):
            if not isinstance(paths, dict) or endpoint not in paths:
                fail(f"OpenAPI missing required endpoint: {endpoint}")

    server_path = ROOT / "omkc-plugins/qaq-query/server.mjs"
    try:
        server_text = server_path.read_text(encoding="utf-8")
    except OSError as exc:
        fail(f"could not read Plugin server: {exc}")
        server_version = None
    else:
        match = re.search(
            r"\bSERVER_VERSION\s*=\s*['\"]([^'\"]+)['\"]",
            server_text,
        )
        if match is None:
            fail("Plugin server must declare SERVER_VERSION")
            server_version = None
        else:
            server_version = match.group(1)
    if server_version != "0.2.0":
        fail("Plugin server SERVER_VERSION must be 0.2.0")

    manifest_path = ROOT / "omkc-plugins/qaq-query/kimi.plugin.json"
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        fail(f"could not read Plugin manifest: {exc}")
    else:
        version = manifest.get("version") if isinstance(manifest, dict) else None
        if version != "0.2.0":
            fail("kimi.plugin.json.version must be 0.2.0")
        if version != server_version:
            fail("kimi.plugin.json.version must match server.mjs SERVER_VERSION")

    for relative in (
        "omkc-plugins/qaq-query/README.md",
        "omkc-plugins/qaq-query/COMPATIBILITY.md",
    ):
        path = ROOT / relative
        try:
            text = path.read_text(encoding="utf-8")
        except OSError as exc:
            fail(f"could not read {relative}: {exc}")
            continue
        if "不实现 Plugin Host" not in text:
            fail(f"{relative} must state that it does not implement Plugin Host")

    if not (ROOT / "omkc-plugins/qaq-query/server.test.mjs").is_file():
        fail("missing required Plugin test: omkc-plugins/qaq-query/server.test.mjs")


def audit_release_gate_contract() -> None:
    path = ROOT / "scripts/release_gate.py"
    if not path.is_file():
        return
    try:
        spec = importlib.util.spec_from_file_location("_qaq_release_gate_static_audit", path)
        if spec is None or spec.loader is None:
            raise ImportError("could not create module spec")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
    except Exception as exc:
        fail(f"could not load scripts/release_gate.py: {exc}")
        return

    required_gate_order = (
        "tools",
        "generate-check",
        "check",
        "test",
        "parity",
        "smoke",
        "smoke-mtls",
        "plugin-test",
        "plugin-smoke",
        "migration-drill",
        "backup-restore-drill",
        "race",
        "audit",
        "package-test",
    )
    targets = tuple(getattr(module, "GATE_TARGETS", ()))
    missing = [target for target in required_gate_order if target not in targets]
    if missing:
        fail(f"release gate GATE_TARGETS missing: {', '.join(missing)}")
    else:
        positions = [targets.index(target) for target in required_gate_order]
        if positions != sorted(positions):
            fail("release gate GATE_TARGETS must run in contract-first order")

    gate = module.ReleaseGate(SimpleNamespace(version="static-audit", require_clean=False))
    gate.package_path = ROOT / "dist" / "static-audit"
    try:
        plan = gate.command_plan()
    except Exception as exc:
        fail(f"could not build release gate command plan: {exc}")
        return
    names = [name for name, _, _ in plan]
    required_plan_order = required_gate_order + (
        "package-build",
        "package-verify",
        "package-smoke",
    )
    missing = [name for name in required_plan_order if name not in names]
    if missing:
        fail(f"release gate command plan missing: {', '.join(missing)}")
    else:
        positions = [names.index(name) for name in required_plan_order]
        if positions != sorted(positions):
            fail("release gate command plan must run in contract-first order")
    plugin_test_argv = next(
        (argv for name, argv, _ in plan if name == "plugin-test"),
        None,
    )
    if plugin_test_argv != ["node", "--test", "omkc-plugins/qaq-query/server.test.mjs"]:
        fail("release gate plugin-test must run node --test on the Plugin contract test")
    smoke_run_root = module.VAR_DIR / "package-smoke-run"
    for name, argv, evidence_path in plan:
        if name != "package-smoke":
            continue
        if evidence_path != module.EVIDENCE_DIR / "package-smoke.log":
            fail("package-smoke must write var/release-evidence/package-smoke.log")
        if not any(smoke_run_root.as_posix() in part for part in argv):
            fail("package-smoke must run from a var/package-smoke-run copy")


def main() -> int:
    if sys.version_info < (3, 11):
        print("error: Python 3.11+ is required for tomllib", file=sys.stderr)
        return 1

    required = [
        "docs/ARCHITECTURE.md",
        "docs/WORKFLOW.md",
        "docs/AUDIT.md",
        "docs/GOVERNANCE-METADATA-MATRIX.md",
        "docs/M3-5-IMPLEMENTATION-REPORT.md",
        "docs/M3-6-IMPLEMENTATION-REPORT.md",
        "docs/M4-1-IMPLEMENTATION-REPORT.md",
        "docs/M4-2a-IMPLEMENTATION-REPORT.md",
        "docs/IMPLEMENTATION-PLAN.md",
        "docs/ROADMAP-M3-M5.md",
        "docs/M2-IMPLEMENTATION-REPORT.md",
        "docs/DEPENDENCY-POLICY.md",
        "Makefile",
        ".gitignore",
        ".github/workflows/ci.yml",
        "api/openapi/openapi.json",
        "scripts/tools.versions.env",
        "scripts/bootstrap-tools.ps1",
        "scripts/bootstrap-tools.sh",
        "scripts/generate.ps1",
        "scripts/generate.sh",
        "scripts/check.ps1",
        "scripts/check.sh",
        "scripts/audit_static.py",
        "scripts/release_gate.py",
        "scripts/test_release_gate.py",
        "scripts/run.ps1",
        "scripts/run.sh",
        "scripts/smoke.sh",
        "scripts/smoke-mtls.sh",
        "scripts/plugin-smoke.py",
        "scripts/migration-drill.sh",
        "scripts/backup-restore-drill.sh",
        "scripts/export-legacy-golden.sh",
        "scripts/parity.sh",
        "scripts/parity.ps1",
        "omkc-plugins/qaq-query/server.mjs",
        "omkc-plugins/qaq-query/server.test.mjs",
        "omkc-plugins/qaq-query/kimi.plugin.json",
        "omkc-plugins/qaq-query/README.md",
        "omkc-plugins/qaq-query/COMPATIBILITY.md",
        "delivery/RELEASE-GATE.md",
        "delivery/ACCEPTANCE-REPORT.template.md",
        "delivery/scripts/package.py",
        "delivery/scripts/test_package.py",
        "deploy/config.example.toml",
        "deploy/prometheus-alerts.yml",
        "deploy/profiles/default.toml",
        "deploy/profiles/internal.toml",
        "deploy/profiles/project-example.toml",
    ]
    for relative in required:
        if not (ROOT / relative).is_file():
            fail(f"missing required file: {relative}")

    audit_plugin_contract()

    architecture = read("docs/ARCHITECTURE.md")
    if len(re.findall(r"```mermaid\b", architecture)) < 5:
        fail("docs/ARCHITECTURE.md must contain at least five Mermaid diagrams")
    for token in ("三进程组件图", "搜索同步链", "上传异步链", "信任边界", "故障域"):
        if token not in architecture:
            fail(f"docs/ARCHITECTURE.md missing section: {token}")

    workflow = read("docs/WORKFLOW.md").lower()
    for token in ("contract-first", "generate-check", "go vet", "go test", "go test -race", "shadow", "canary", "回滚"):
        if token not in workflow:
            fail(f"docs/WORKFLOW.md missing workflow topic: {token}")

    audit = read("docs/AUDIT.md")
    for token in ("契约", "权限", "故障", "事件链", "snapshot", "供应链"):
        if token not in audit:
            fail(f"docs/AUDIT.md missing audit dimension: {token}")

    governance_matrix = read("docs/GOVERNANCE-METADATA-MATRIX.md")
    for token in ("canonical_id", "alias", "folded_into", "conflict", "conflict_with", "anchor_state", "status", "version", "date", "source_type"):
        if token not in governance_matrix:
            fail(f"docs/GOVERNANCE-METADATA-MATRIX.md missing field: {token}")

    plan = read("docs/IMPLEMENTATION-PLAN.md")
    for token in ("M1", "M2", "M3", "M4", "M5"):
        if token not in plan:
            fail(f"docs/IMPLEMENTATION-PLAN.md missing milestone: {token}")

    ci = read(".github/workflows/ci.yml")
    if not re.search(r"go-version:\s*['\"]?1\.26\.11['\"]?", ci):
        fail("CI must pin Go 1.26.11")
    if not re.search(r"\bmake\s+release-check\b", ci):
        fail("CI must run the unified make release-check gate")
    action_refs = re.findall(r"^\s*uses:\s*([^\s#]+)", ci, re.MULTILINE)
    if not action_refs:
        fail("CI must declare pinned actions")
    for action_ref in action_refs:
        if not re.fullmatch(r"actions/[A-Za-z0-9_.-]+@[0-9a-f]{40}", action_ref):
            fail(f"CI action must use a full 40-character SHA: {action_ref}")

    makefile = read("Makefile")
    for target in (
        "bootstrap",
        "tools",
        "generate",
        "generate-check",
        "golden",
        "parity",
        "check",
        "test",
        "race",
        "audit",
        "smoke",
        "smoke-mtls",
        "plugin-test",
        "plugin-smoke",
        "migration-drill",
        "backup-restore-drill",
        "package-test",
        "package",
        "package-verify",
        "release-check",
        "run",
        "clean",
    ):
        if not re.search(rf"^{re.escape(target)}\s*:", makefile, re.MULTILINE):
            fail(f"Makefile missing target: {target}")

    audit_release_gate_contract()

    gitignore = read(".gitignore")
    if ".tools/" not in gitignore:
        fail(".gitignore must ignore .tools/")

    versions = {}
    for line in read("scripts/tools.versions.env").splitlines():
        if line.strip() and not line.lstrip().startswith("#"):
            if "=" not in line:
                fail(f"invalid tools version line: {line}")
                continue
            key, value = line.split("=", 1)
            versions[key.strip()] = value.strip()
    if versions.get("GO_VERSION") != "1.26.11":
        fail("scripts/tools.versions.env must pin GO_VERSION=1.26.11")
    node_version = versions.get("NODE_VERSION")
    if node_version != "24.18.0":
        fail("scripts/tools.versions.env must pin NODE_VERSION=24.18.0")
    if "actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020" not in ci:
        fail("CI must pin actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020")
    if node_version and not re.search(
        rf"node-version:\s*['\"]?{re.escape(node_version)}['\"]?",
        ci,
    ):
        fail(f"CI must pin node-version to {node_version}")
    for key in ("BUF_VERSION", "PROTOC_GEN_GO_VERSION", "PROTOC_GEN_GO_GRPC_VERSION", "GOVULNCHECK_VERSION"):
        if not versions.get(key):
            fail(f"scripts/tools.versions.env missing {key}")

    config = load_toml("deploy/config.example.toml")
    if config:
        if config.get("schema_version") != "1":
            fail("deploy/config.example.toml must use schema_version = '1'")
        deployment = config.get("deployment", {})
        auth = config.get("auth", {})
        environment = deployment.get("environment")
        mode = auth.get("mode")
        if environment not in {"dev", "staging", "production"}:
            fail("deployment.environment must be dev, staging, or production")
        if mode not in {"insecure_dev", "local_cert", "mtls"}:
            fail("auth.mode must be insecure_dev, local_cert, or mtls")
        for name, service in config.get("services", {}).items():
            admin_listen = service.get("admin_listen", "")
            if not loopback_host(admin_listen):
                fail(f"services.{name}.admin_listen must use a loopback address: {admin_listen}")
        if config.get("observability", {}).get("pprof_enabled") is not False:
            fail("observability.pprof_enabled must be disabled by default")
        if mode == "insecure_dev":
            if environment != "dev":
                fail("insecure_dev is allowed only when deployment.environment = 'dev'")
            if auth.get("warning_acknowledged") is not True:
                fail("insecure_dev requires auth.warning_acknowledged = true")
            for name, service in config.get("services", {}).items():
                listen = service.get("listen", "")
                if not loopback_host(listen):
                    fail(f"insecure_dev requires loopback listen address for {name}: {listen}")
        if environment in {"staging", "production"} and mode != "mtls":
            fail("staging and production require auth.mode = 'mtls'")

        legacy = config.get("legacy_sync", {})
        if legacy.get("compatibility_releases") != 1:
            fail("legacy_sync.compatibility_releases must remain 1")

        policy = config.get("policy", {})
        if policy.get("merge_order") != ["default", "tenant", "project"]:
            fail("policy.merge_order must be ['default', 'tenant', 'project']")
        default_profile = policy.get("default_profile")
        if default_profile != "default":
            fail("policy.default_profile must be 'default'")
        project_profiles = policy.get("project_profiles", {})
        if "internal/project-example" not in project_profiles:
            fail("policy.project_profiles must include internal/project-example")

        profile_ids = {default_profile}
        profile_ids.update(policy.get("tenant_profiles", {}).values())
        profile_ids.update(project_profiles.values())
        for profile_id in sorted(profile_ids):
            if not (ROOT / "deploy/profiles" / f"{profile_id}.toml").is_file():
                fail(f"policy references missing profile: {profile_id}")

    for path in sorted((ROOT / "deploy/profiles").glob("*.toml")):
        relative = path.relative_to(ROOT).as_posix()
        profile = load_toml(relative)
        if not profile:
            continue
        if profile.get("schema_version") != "1":
            fail(f"{relative} must use schema_version = '1'")
        if profile.get("policy_id") != path.stem:
            fail(f"{relative} policy_id must match filename stem '{path.stem}'")
        for field in (
            "search_inline_text_max_chars",
            "fetch_evidence_text_max_chars",
            "fetch_document_text_max_chars",
            "fetch_document_page_size",
        ):
            value = profile.get(field)
            if isinstance(value, bool) or not isinstance(value, int) or value < 0:
                fail(f"{relative} {field} must be a non-negative integer")
        if path.stem == "default" and profile.get("search_inline_text_max_chars") != 0:
            fail("default profile must keep search_inline_text_max_chars = 0")

    if ERRORS:
        for error in ERRORS:
            print(f"[static-audit] FAIL: {error}", file=sys.stderr)
        print(f"[static-audit] {len(ERRORS)} error(s)", file=sys.stderr)
        return 1

    print("[static-audit] workflow assets: OK")
    print("[static-audit] TOML/profile safety defaults: OK")
    print("[static-audit] CI pins and release-gate contract: OK")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
