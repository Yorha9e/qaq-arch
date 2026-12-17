#!/usr/bin/env python3
"""Exercise the real QAQ Plugin against an isolated three-process stack."""

from __future__ import annotations

import http.client
import json
import os
import queue
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import tomllib
from collections import deque
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable

ROOT = Path(__file__).resolve().parents[1]
VAR_DIR = ROOT / "var"
REPORT_PATH = VAR_DIR / "plugin-smoke-report.json"
PLUGIN_SERVER = ROOT / "omkc-plugins" / "qaq-query" / "server.mjs"
REQUIRED_PORTS = (18080, 18081, 18082, 19080, 19081, 19082)
MODE_ENDPOINTS = {
    "v1": "/v1/search",
    "auto": "/v1/search",
    "legacy": "/v1/retrieve",
}
EXPECTED_API_MODES = {"v1": "v1", "auto": "v1", "legacy": "legacy"}
STDIO_TIMEOUT_SECONDS = 150.0
SMOKE_TOKEN = "dev-token"
TENANT_ID = "internal"
PROJECT_ID = "project-example"
POLICY_ID = "default"
QUERY_TEXT = "Plugin smoke verification sentinel"


class SmokeError(RuntimeError):
    """A plugin smoke step failed."""


@dataclass
class ManagedProcess:
    name: str
    process: subprocess.Popen[bytes]
    log_path: Path
    log_handle: Any


def utc_now() -> str:
    return datetime.now(timezone.utc).isoformat()


def write_report(report: dict[str, Any]) -> None:
    REPORT_PATH.parent.mkdir(parents=True, exist_ok=True)
    temporary = REPORT_PATH.with_name(f"{REPORT_PATH.name}.tmp")
    temporary.write_text(
        json.dumps(report, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    temporary.replace(REPORT_PATH)


def require_command(name: str) -> str:
    path = shutil.which(name)
    if path is None:
        raise SmokeError(f"required command not found: {name}")
    return path


def port_available(port: int) -> bool:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        try:
            probe.bind(("127.0.0.1", port))
        except OSError:
            return False
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.settimeout(0.25)
        try:
            if probe.connect_ex(("127.0.0.1", port)) == 0:
                return False
        except OSError:
            return False
    return True


def ensure_ports_available() -> None:
    occupied = [port for port in REQUIRED_PORTS if not port_available(port)]
    if occupied:
        ports = ", ".join(str(port) for port in occupied)
        raise SmokeError(f"required smoke ports are unavailable: {ports}")


def replace_once(text: str, old: str, new: str, label: str) -> str:
    count = text.count(old)
    if count != 1:
        raise SmokeError(
            f"config template {label} expected exactly one {old!r}, found {count}"
        )
    return text.replace(old, new, 1)


def write_config(temporary: Path) -> Path:
    template = ROOT / "deploy" / "config.example.toml"
    if not template.is_file():
        raise SmokeError(f"missing config template: {template}")
    text = template.read_text(encoding="utf-8")
    paths = {
        '"./var/qaq.db"': temporary / "qaq.db",
        '"./var/snapshots"': temporary / "snapshots",
        '"./var/uploads"': temporary / "uploads",
        '"./var/traces.jsonl"': temporary / "traces.jsonl",
    }
    for old, path in paths.items():
        text = replace_once(
            text,
            old,
            json.dumps(str(path.resolve()), ensure_ascii=False),
            f"path {old}",
        )
    config_path = temporary / "config.toml"
    config_path.write_text(text, encoding="utf-8")

    try:
        config = tomllib.loads(text)
    except tomllib.TOMLDecodeError as exc:
        raise SmokeError(f"generated invalid TOML config: {exc}") from exc

    expected_services = {
        "qaqd": ("127.0.0.1:18080", "127.0.0.1:19080"),
        "qaq_worker": ("127.0.0.1:18081", "127.0.0.1:19081"),
        "qaq_index": ("127.0.0.1:18082", "127.0.0.1:19082"),
    }
    for service, (listen, admin_listen) in expected_services.items():
        actual = config.get("services", {}).get(service, {})
        if actual.get("listen") != listen or actual.get("admin_listen") != admin_listen:
            raise SmokeError(
                f"generated config must pin {service} to {listen} and {admin_listen}"
            )
    qaqd = config.get("services", {}).get("qaqd", {})
    if qaqd.get("worker_target") != "127.0.0.1:18081":
        raise SmokeError("generated config must pin qaqd.worker_target to 127.0.0.1:18081")
    if qaqd.get("index_target") != "127.0.0.1:18082":
        raise SmokeError("generated config must pin qaqd.index_target to 127.0.0.1:18082")

    expected_paths = (
        (config.get("storage", {}).get("path"), temporary / "qaq.db"),
        (config.get("snapshot", {}).get("root"), temporary / "snapshots"),
        (config.get("upload", {}).get("root"), temporary / "uploads"),
        (
            config.get("observability", {}).get("trace_jsonl"),
            temporary / "traces.jsonl",
        ),
    )
    for actual, expected in expected_paths:
        if not isinstance(actual, str) or Path(actual).resolve() != expected.resolve():
            raise SmokeError(f"generated config path must point to {expected}")
    if config.get("deployment", {}).get("environment") != "dev":
        raise SmokeError("plugin smoke requires deployment.environment = 'dev'")
    if config.get("auth", {}).get("mode") != "insecure_dev":
        raise SmokeError("plugin smoke requires auth.mode = 'insecure_dev'")
    return config_path


def run_command(argv: list[str], env: dict[str, str]) -> None:
    print(f"[plugin-smoke] $ {subprocess.list2cmdline(argv)}", flush=True)
    try:
        process = subprocess.Popen(
            argv,
            cwd=ROOT,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            encoding="utf-8",
            errors="replace",
        )
    except OSError as exc:
        raise SmokeError(f"could not start {argv[0]}: {exc}") from exc
    try:
        output, _ = process.communicate()
    except KeyboardInterrupt:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)
        raise
    if process.returncode != 0:
        tail = "\n".join((output or "").splitlines()[-80:])
        raise SmokeError(
            f"command failed with exit code {process.returncode}: "
            f"{subprocess.list2cmdline(argv)}\n{tail}"
        )


def build_binaries(temporary: Path, go: str) -> dict[str, Path]:
    env = os.environ.copy()
    env["CGO_ENABLED"] = "0"
    goflags = env.get("GOFLAGS", "").strip()
    env["GOFLAGS"] = f"{goflags} -mod=readonly".strip()
    suffix = ".exe" if os.name == "nt" else ""
    binaries: dict[str, Path] = {}
    for command in ("qaqd", "qaq-worker", "qaq-index", "qaqctl"):
        binary = temporary / f"{command}{suffix}"
        run_command(
            [go, "build", "-trimpath", "-o", str(binary), f"./cmd/{command}"],
            env,
        )
        binaries[command] = binary
    return binaries


def service_environment() -> dict[str, str]:
    env = os.environ.copy()
    env["QAQ_TOKENS_JSON"] = json.dumps(
        [
            {
                "token": SMOKE_TOKEN,
                "claims": {
                    "subject": "plugin-smoke-user",
                    "tenant_id": TENANT_ID,
                    "projects": [PROJECT_ID],
                    "orgs": [],
                    "scopes": [],
                    "global_write": True,
                    "all_access": False,
                },
            }
        ],
        separators=(",", ":"),
    )
    return env


def start_service(name: str, binary: Path, config: Path, temporary: Path) -> ManagedProcess:
    log_path = temporary / f"{name}.log"
    log_handle = log_path.open("wb")
    try:
        process = subprocess.Popen(
            [str(binary), "--config", str(config)],
            cwd=ROOT,
            env=service_environment(),
            stdout=log_handle,
            stderr=subprocess.STDOUT,
        )
    except OSError as exc:
        log_handle.close()
        raise SmokeError(f"could not start {name}: {exc}") from exc
    return ManagedProcess(name, process, log_path, log_handle)


def stop_processes(processes: list[ManagedProcess]) -> None:
    for managed in reversed(processes):
        if managed.process.poll() is None:
            try:
                managed.process.terminate()
            except OSError:
                pass
    for managed in reversed(processes):
        try:
            managed.process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            try:
                managed.process.kill()
            except OSError:
                pass
            try:
                managed.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                pass
        finally:
            managed.log_handle.close()


def logs_tail(processes: list[ManagedProcess], lines: int = 80) -> str:
    sections: list[str] = []
    for managed in processes:
        try:
            content = managed.log_path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        tail = "\n".join(content.splitlines()[-lines:])
        if tail:
            sections.append(f"--- {managed.name} ---\n{tail}")
    return "\n".join(sections)


def wait_for(
    description: str,
    predicate: Callable[[], bool],
    processes: list[ManagedProcess],
    timeout: float = 20.0,
) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        for managed in processes:
            return_code = managed.process.poll()
            if return_code is not None:
                tail = logs_tail(processes)
                raise SmokeError(
                    f"{description}: {managed.name} exited with code {return_code}"
                    + (f"\n{tail}" if tail else "")
                )
        if predicate():
            return
        time.sleep(0.1)
    tail = logs_tail(processes)
    raise SmokeError(
        f"timed out waiting for {description}" + (f"\n{tail}" if tail else "")
    )


def http_request(
    method: str,
    port: int,
    path: str,
    payload: dict[str, Any] | None = None,
    timeout: float = 5.0,
) -> tuple[int, Any]:
    headers: dict[str, str] = {}
    body: bytes | None = None
    if payload is not None:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        headers["Content-Type"] = "application/json"
        headers["Authorization"] = f"Bearer {SMOKE_TOKEN}"
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    try:
        connection.request(method, path, body=body, headers=headers)
        response = connection.getresponse()
        raw = response.read()
        status = response.status
    finally:
        connection.close()
    text = raw.decode("utf-8", errors="replace")
    if not text:
        return status, None
    try:
        return status, json.loads(text)
    except json.JSONDecodeError:
        return status, text


def wait_for_health(port: int, processes: list[ManagedProcess]) -> None:
    url = f"http://127.0.0.1:{port}/healthz"

    def healthy() -> bool:
        try:
            status, _ = http_request("GET", port, "/healthz", timeout=1.0)
        except (OSError, http.client.HTTPException):
            return False
        return status == 200

    wait_for(url, healthy, processes)


def ingest_document(temporary: Path) -> None:
    markdown = (
        "# QAQ Plugin smoke\n\n"
        "This document is entirely fictional and exists only for the Plugin smoke test.\n\n"
        "## Retrieval evidence\n\n"
        "Plugin smoke verification sentinel: cedar-nimbus-47.\n"
    )
    request_path = temporary / "ingest-request.json"
    request_path.write_text(
        json.dumps(
            {
                "schema_version": "1",
                "path": "docs/plugin-smoke.md",
                "format": "md",
                "content": markdown,
                "scope": f"project:{PROJECT_ID}",
                "project_id": PROJECT_ID,
                "source_type": "project_doc",
            },
            ensure_ascii=False,
        )
        + "\n",
        encoding="utf-8",
    )
    payload = json.loads(request_path.read_text(encoding="utf-8"))
    try:
        status, response = http_request("POST", 18080, "/v1/ingest", payload)
    except (OSError, http.client.HTTPException) as exc:
        raise SmokeError(f"POST /v1/ingest failed: {exc}") from exc
    if status != 200:
        raise SmokeError(f"POST /v1/ingest returned HTTP {status}: {response}")
    if not isinstance(response, dict):
        raise SmokeError(f"POST /v1/ingest returned a non-object response: {response}")
    if response.get("chunk_count", 0) < 1 or not response.get("entry_ids"):
        raise SmokeError(f"POST /v1/ingest did not publish evidence: {response}")
    print("[plugin-smoke] ingest published fictional evidence", flush=True)


class StdioPlugin:
    def __init__(self, node: str, mode: str) -> None:
        self.mode = mode
        self.messages: queue.Queue[str | None] = queue.Queue()
        self.stderr_lines: deque[str] = deque(maxlen=80)
        env = os.environ.copy()
        env.update(
            {
                "QAQ_BASE_URL": "http://127.0.0.1:18080",
                "QAQ_TOKEN": SMOKE_TOKEN,
                "QAQ_API_MODE": mode,
                "QAQ_TENANT_ID": TENANT_ID,
                "QAQ_POLICY_ID": POLICY_ID,
            }
        )
        try:
            self.process = subprocess.Popen(
                [node, str(PLUGIN_SERVER)],
                cwd=ROOT,
                env=env,
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                encoding="utf-8",
                errors="replace",
                bufsize=1,
            )
        except OSError as exc:
            raise SmokeError(f"could not start Plugin in {mode} mode: {exc}") from exc
        self.stdout_thread = threading.Thread(
            target=self._read_stdout, name=f"qaq-plugin-{mode}-stdout", daemon=True
        )
        self.stderr_thread = threading.Thread(
            target=self._read_stderr, name=f"qaq-plugin-{mode}-stderr", daemon=True
        )
        self.stdout_thread.start()
        self.stderr_thread.start()
        self.next_id = 0

    def _read_stdout(self) -> None:
        assert self.process.stdout is not None
        try:
            for line in self.process.stdout:
                self.messages.put(line.rstrip("\r\n"))
        finally:
            self.messages.put(None)

    def _read_stderr(self) -> None:
        assert self.process.stderr is not None
        try:
            for line in self.process.stderr:
                self.stderr_lines.append(line.rstrip("\r\n"))
        except (OSError, ValueError):
            pass

    def stderr_tail(self) -> str:
        return "\n".join(self.stderr_lines)

    def send(self, message: dict[str, Any]) -> None:
        if self.process.poll() is not None:
            raise SmokeError(
                f"Plugin in {self.mode} mode exited with code {self.process.returncode}"
                + (f"\n{self.stderr_tail()}" if self.stderr_tail() else "")
            )
        assert self.process.stdin is not None
        try:
            self.process.stdin.write(json.dumps(message, separators=(",", ":")) + "\n")
            self.process.stdin.flush()
        except (BrokenPipeError, OSError, ValueError) as exc:
            raise SmokeError(f"could not write to Plugin: {exc}") from exc

    def notify(self, method: str, params: dict[str, Any] | None = None) -> None:
        message: dict[str, Any] = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            message["params"] = params
        self.send(message)

    def request(
        self,
        method: str,
        params: dict[str, Any] | None = None,
        timeout: float = STDIO_TIMEOUT_SECONDS,
    ) -> Any:
        self.next_id += 1
        request_id = self.next_id
        message: dict[str, Any] = {"jsonrpc": "2.0", "id": request_id, "method": method}
        if params is not None:
            message["params"] = params
        self.send(message)
        deadline = time.monotonic() + timeout
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise SmokeError(f"Plugin timed out waiting for {method}")
            try:
                line = self.messages.get(timeout=remaining)
            except queue.Empty as exc:
                raise SmokeError(f"Plugin timed out waiting for {method}") from exc
            if line is None:
                tail = self.stderr_tail()
                raise SmokeError(
                    f"Plugin closed stdout while waiting for {method}"
                    + (f"\n{tail}" if tail else "")
                )
            try:
                response = json.loads(line)
            except json.JSONDecodeError as exc:
                raise SmokeError(f"Plugin wrote invalid JSON-RPC: {line!r}") from exc
            if not isinstance(response, dict) or response.get("id") != request_id:
                continue
            if "error" in response:
                raise SmokeError(f"Plugin {method} failed: {response['error']}")
            return response.get("result")

    def close(self) -> None:
        if self.process.stdin is not None:
            try:
                self.process.stdin.close()
            except (OSError, ValueError):
                pass
        if self.process.poll() is None:
            try:
                self.process.terminate()
            except OSError:
                pass
        try:
            self.process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            try:
                self.process.kill()
            except OSError:
                pass
            try:
                self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                pass
        self.stdout_thread.join(timeout=1)
        self.stderr_thread.join(timeout=1)
        if self.process.stdout is not None:
            self.process.stdout.close()
        if self.process.stderr is not None:
            self.process.stderr.close()


def hit_source_ref(hit: Any) -> str | None:
    if not isinstance(hit, dict):
        return None
    value = hit.get("source_ref")
    if not isinstance(value, str) or not value:
        meta = hit.get("meta")
        if isinstance(meta, dict):
            value = meta.get("source_ref")
    return value if isinstance(value, str) and value else None


def source_refs(hits: list[Any]) -> list[str]:
    refs: list[str] = []
    for hit in hits:
        value = hit_source_ref(hit)
        if value is not None and value not in refs:
            refs.append(value)
    return refs


def run_plugin_mode(node: str, mode: str) -> dict[str, Any]:
    expected_api_mode = EXPECTED_API_MODES[mode]
    expected_endpoint = MODE_ENDPOINTS[mode]
    session = StdioPlugin(node, mode)
    try:
        initialized = session.request(
            "initialize",
            {
                "protocolVersion": "2024-11-05",
                "capabilities": {},
                "clientInfo": {"name": "qaq-plugin-smoke", "version": "1.0.0"},
            },
        )
        if not isinstance(initialized, dict):
            raise SmokeError(f"{mode}: initialize returned a non-object result")
        session.notify("notifications/initialized")
        listed = session.request("tools/list", {})
        tools = listed.get("tools") if isinstance(listed, dict) else None
        if not isinstance(tools, list) or not any(
            isinstance(tool, dict) and tool.get("name") == "query" for tool in tools
        ):
            raise SmokeError(f"{mode}: tools/list did not advertise the query tool")
        called = session.request(
            "tools/call",
            {
                "name": "query",
                "arguments": {
                    "query": QUERY_TEXT,
                    "project_id": PROJECT_ID,
                    "k": 6,
                },
            },
        )
        content = called.get("content") if isinstance(called, dict) else None
        if (
            not isinstance(content, list)
            or not content
            or not isinstance(content[0], dict)
            or content[0].get("type") != "text"
            or not isinstance(content[0].get("text"), str)
        ):
            raise SmokeError(f"{mode}: tools/call did not return result.content[0].text")
        try:
            payload = json.loads(content[0]["text"])
        except json.JSONDecodeError as exc:
            raise SmokeError(f"{mode}: Plugin result text is not valid JSON: {exc}") from exc
        if not isinstance(payload, dict):
            raise SmokeError(f"{mode}: Plugin result JSON must be an object")
        if payload.get("api_mode") != expected_api_mode:
            raise SmokeError(
                f"{mode}: expected api_mode={expected_api_mode!r}, "
                f"got {payload.get('api_mode')!r}"
            )
        if payload.get("endpoint") != expected_endpoint:
            raise SmokeError(
                f"{mode}: expected endpoint={expected_endpoint!r}, "
                f"got {payload.get('endpoint')!r}"
            )
        status = payload.get("http_status")
        if status != 200:
            raise SmokeError(f"{mode}: expected HTTP 200, got {status!r}: {payload}")
        response = payload.get("response")
        if not isinstance(response, dict):
            raise SmokeError(f"{mode}: Plugin response must be an object")
        hits = response.get("hits")
        if not isinstance(hits, list) or not hits:
            raise SmokeError(f"{mode}: expected at least one compact hit: {response}")
        if not all(isinstance(hit, dict) for hit in hits):
            raise SmokeError(f"{mode}: compact hits must be objects: {response}")
        total_hits = response.get("total_hits")
        if (
            isinstance(total_hits, bool)
            or not isinstance(total_hits, int)
            or total_hits < len(hits)
        ):
            raise SmokeError(
                f"{mode}: total_hits must be an integer >= returned hits: {response}"
            )
        missing_refs = [
            index for index, hit in enumerate(hits) if hit_source_ref(hit) is None
        ]
        if missing_refs:
            raise SmokeError(
                f"{mode}: compact hits have empty source_ref at indexes {missing_refs}: "
                f"{response}"
            )
        refs = source_refs(hits)
        if expected_api_mode == "v1":
            missing_evidence = [
                index
                for index, hit in enumerate(hits)
                if not isinstance(hit.get("evidence_id"), str)
                or not hit["evidence_id"].strip()
            ]
            if missing_evidence:
                raise SmokeError(
                    f"{mode}: native hits have empty evidence_id at indexes "
                    f"{missing_evidence}: {response}"
                )
            context = response.get("context")
            if not isinstance(context, dict):
                raise SmokeError(f"{mode}: native response.context must be an object")
            expected_context = {
                "tenant_id": TENANT_ID,
                "project_id": PROJECT_ID,
                "policy_id": POLICY_ID,
            }
            for key, value in expected_context.items():
                if context.get(key) != value:
                    raise SmokeError(
                        f"{mode}: response.context.{key} must be {value!r}, "
                        f"got {context.get(key)!r}"
                    )
        return {
            "mode": mode,
            "endpoint": payload["endpoint"],
            "status": status,
            "http_status": status,
            "hits": len(hits),
            "source_refs": refs,
            "error": None,
        }
    finally:
        session.close()


def initial_report() -> dict[str, Any]:
    return {
        "schema_version": "qaq-plugin-smoke-report-v1",
        "generated_at": utc_now(),
        "status": "running",
        "modes": [
            {
                "mode": mode,
                "endpoint": endpoint,
                "status": None,
                "http_status": None,
                "hits": 0,
                "source_refs": [],
                "error": None,
            }
            for mode, endpoint in MODE_ENDPOINTS.items()
        ],
        "errors": [],
    }


def main() -> int:
    VAR_DIR.mkdir(parents=True, exist_ok=True)
    report = initial_report()
    exit_code = 1
    try:
        go = require_command("go")
        node = require_command("node")
        if not PLUGIN_SERVER.is_file():
            raise SmokeError(f"missing Plugin server: {PLUGIN_SERVER}")
        ensure_ports_available()

        with tempfile.TemporaryDirectory(prefix="plugin-smoke-", dir=VAR_DIR) as name:
            temporary = Path(name)
            config_path = write_config(temporary)
            binaries = build_binaries(temporary, go)
            processes: list[ManagedProcess] = []
            failure: Exception | None = None
            try:
                print("[plugin-smoke] starting qaq-worker", flush=True)
                worker = start_service(
                    "qaq-worker", binaries["qaq-worker"], config_path, temporary
                )
                processes.append(worker)
                database = temporary / "qaq.db"
                wait_for(
                    f"SQLite database {database}",
                    database.is_file,
                    processes,
                    timeout=15.0,
                )
                wait_for_health(19081, processes)

                print("[plugin-smoke] starting qaq-index", flush=True)
                processes.append(
                    start_service("qaq-index", binaries["qaq-index"], config_path, temporary)
                )
                print("[plugin-smoke] starting qaqd", flush=True)
                processes.append(
                    start_service("qaqd", binaries["qaqd"], config_path, temporary)
                )
                wait_for_health(19082, processes)
                wait_for_health(18080, processes)
                wait_for_health(19080, processes)

                ingest_document(temporary)
                for entry in report["modes"]:
                    mode = entry["mode"]
                    try:
                        summary = run_plugin_mode(node, mode)
                    except Exception as exc:
                        message = str(exc)
                        entry["error"] = message
                        report["errors"].append(f"{mode}: {message}")
                        print(
                            f"[plugin-smoke] {mode}: FAILED: {message}",
                            file=sys.stderr,
                            flush=True,
                        )
                    else:
                        entry.update(summary)
                        print(
                            f"[plugin-smoke] {mode}: HTTP {summary['status']} "
                            f"{summary['endpoint']} hits={summary['hits']} "
                            f"source_refs={len(summary['source_refs'])}",
                            flush=True,
                        )
            except Exception as exc:
                failure = exc
                tail = logs_tail(processes)
                print(
                    f"[plugin-smoke] stack failed: {exc}",
                    file=sys.stderr,
                    flush=True,
                )
                if tail:
                    print(tail, file=sys.stderr, flush=True)
            finally:
                stop_processes(processes)
            if failure is not None:
                raise failure

        if report["errors"]:
            report["status"] = "failed"
            exit_code = 1
        else:
            report["status"] = "passed"
            exit_code = 0
    except KeyboardInterrupt:
        report["status"] = "failed"
        report["errors"].append("interrupted")
        exit_code = 130
        print("[plugin-smoke] interrupted", file=sys.stderr, flush=True)
    except Exception as exc:
        report["status"] = "failed"
        message = str(exc)
        if message not in report["errors"]:
            report["errors"].append(message)
        for entry in report["modes"]:
            if entry["error"] is None and entry["status"] is None:
                entry["error"] = f"not run: {message}"
        print(f"[plugin-smoke] FAILED: {message}", file=sys.stderr, flush=True)
    finally:
        report["generated_at"] = utc_now()
        try:
            write_report(report)
        except OSError as exc:
            print(
                f"[plugin-smoke] could not write {REPORT_PATH}: {exc}",
                file=sys.stderr,
                flush=True,
            )
            exit_code = 1

    if exit_code == 0:
        print(f"[plugin-smoke] passed ({REPORT_PATH})", flush=True)
    else:
        print(f"[plugin-smoke] failed ({REPORT_PATH})", file=sys.stderr, flush=True)
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
