#!/usr/bin/env python3
"""Run the unified QAQ release gate and archive its evidence."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import shlex
import shutil
import subprocess
import sys
import time
import traceback
from contextlib import ExitStack
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Sequence

ROOT = Path(__file__).resolve().parents[1]
VAR_DIR = ROOT / "var"
EVIDENCE_DIR = VAR_DIR / "release-evidence"
REPORT_PATH = VAR_DIR / "release-gate-report.json"
PACKAGE_SCRIPT = ROOT / "delivery" / "scripts" / "package.py"
GATE_TARGETS = (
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
IS_WINDOWS = os.name == "nt" or os.environ.get("OS") == "Windows_NT"
POWERSHELL = os.environ.get("POWERSHELL") or "powershell"


class GateFailure(RuntimeError):
    """A release-gate step failed."""


def utc_now() -> str:
    return datetime.now(timezone.utc).isoformat()


def display_path(path: Path) -> str:
    try:
        return path.relative_to(ROOT).as_posix()
    except ValueError:
        return path.as_posix()


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def has_assume_unchanged(output: str) -> bool:
    return any(line[:1].islower() for line in output.splitlines())


def has_skip_worktree(output: str) -> bool:
    return any(line.startswith("S") for line in output.splitlines())


def bash_command(script: str | Path) -> list[str]:
    script_path = Path(script).as_posix()
    if IS_WINDOWS:
        bash_exe = shutil.which("bash") or "bash"
        return [bash_exe, "-lc", f"bash {shlex.quote(script_path)}"]
    return ["bash", script_path]


def package_smoke_command(package_path: Path) -> list[str]:
    return bash_command(package_path / "scripts" / "smoke.sh")


def gate_command(target: str) -> list[str]:
    if target == "package-test":
        return [
            sys.executable,
            "-m",
            "unittest",
            "scripts/test_release_gate.py",
            "delivery/scripts/test_package.py",
        ]
    if target == "plugin-test":
        return ["node", "--test", "omkc-plugins/qaq-query/server.test.mjs"]
    if target == "plugin-smoke":
        return [sys.executable, "scripts/plugin-smoke.py"]
    if target in {"smoke", "smoke-mtls", "migration-drill", "backup-restore-drill"}:
        return bash_command(f"scripts/{target}.sh")

    if IS_WINDOWS:
        powershell = [POWERSHELL, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"]
        if target == "tools":
            return powershell + ["scripts/bootstrap-tools.ps1"]
        if target == "generate-check":
            return powershell + ["scripts/generate.ps1", "-Check"]
        if target in {"check", "test", "race", "audit"}:
            return powershell + ["scripts/check.ps1", "-Mode", target]
        if target == "parity":
            return powershell + ["scripts/parity.ps1"]
    else:
        if target == "tools":
            return ["bash", "scripts/bootstrap-tools.sh"]
        if target == "generate-check":
            return ["bash", "scripts/generate.sh", "--check"]
        if target in {"check", "test", "race", "audit"}:
            return ["bash", "scripts/check.sh", target]
        if target == "parity":
            return ["bash", "scripts/parity.sh"]

    raise GateFailure(f"unknown release gate target: {target}")


class ReleaseGate:
    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.commands: list[dict[str, Any]] = []
        self.package_path: Path | None = None
        self.report: dict[str, Any] = {
            "schema_version": "qaq-release-gate-report-v1",
            "generated_at": utc_now(),
            "status": "running",
            "python_version": platform.python_version(),
            "host_platform": platform.platform(),
            "git_commit": None,
            "git_tree": None,
            "git_dirty": None,
            "git_assume_unchanged": None,
            "git_skip_worktree": None,
            "go_version": None,
            "package_path": None,
            "manifest_sha256": None,
            "version": args.version,
            "require_clean": args.require_clean,
            "commands": self.commands,
            "error": None,
        }

    def prepare_evidence(self) -> None:
        REPORT_PATH.unlink(missing_ok=True)
        if EVIDENCE_DIR.is_dir():
            shutil.rmtree(EVIDENCE_DIR)
        elif EVIDENCE_DIR.exists():
            EVIDENCE_DIR.unlink()
        (EVIDENCE_DIR / "commands").mkdir(parents=True, exist_ok=True)

    def resolve_package_path(self) -> Path:
        if self.args.output:
            output = Path(self.args.output).expanduser()
            if not output.is_absolute():
                output = ROOT / output
            return output.resolve()

        epoch = os.environ.get("SOURCE_DATE_EPOCH")
        if epoch is not None:
            if not epoch.isascii() or not epoch.isdigit():
                raise GateFailure(f"invalid SOURCE_DATE_EPOCH: {epoch!r}")
            try:
                built_at = datetime.fromtimestamp(int(epoch), tz=timezone.utc)
            except (ValueError, OverflowError, OSError) as exc:
                raise GateFailure(f"invalid SOURCE_DATE_EPOCH: {epoch!r}") from exc
        else:
            built_at = datetime.now(timezone.utc)
        stamp = built_at.strftime("%Y%m%dT%H%M%SZ")
        return (ROOT / "dist" / f"qaq-delivery-{self.args.version}-{stamp}").resolve()

    def run_command(
        self,
        name: str,
        argv: Sequence[str],
        *,
        evidence_path: Path | None = None,
        env: dict[str, str] | None = None,
    ) -> str:
        command = [str(part) for part in argv]
        log_path = EVIDENCE_DIR / "commands" / f"{len(self.commands) + 1:03d}-{name}.log"
        log_path.parent.mkdir(parents=True, exist_ok=True)
        print(f"\n[{name}] $ {shlex.join(command)}", flush=True)
        started = time.monotonic()
        output_chunks: list[str] = []

        try:
            with log_path.open("w", encoding="utf-8", newline="\n") as log, ExitStack() as stack:
                evidence = None
                if evidence_path is not None:
                    evidence_path.parent.mkdir(parents=True, exist_ok=True)
                    evidence = stack.enter_context(
                        evidence_path.open("w", encoding="utf-8", newline="\n")
                    )
                try:
                    process = subprocess.Popen(
                        command,
                        cwd=ROOT,
                        env=env,
                        stdout=subprocess.PIPE,
                        stderr=subprocess.STDOUT,
                        text=True,
                        encoding="utf-8",
                        errors="replace",
                    )
                except OSError as exc:
                    message = f"{type(exc).__name__}: {exc}\n"
                    sys.stdout.write(message)
                    sys.stdout.flush()
                    log.write(message)
                    if evidence is not None:
                        evidence.write(message)
                    output_chunks.append(message)
                    return_code = 127
                else:
                    assert process.stdout is not None
                    for line in process.stdout:
                        sys.stdout.write(line)
                        sys.stdout.flush()
                        log.write(line)
                        log.flush()
                        if evidence is not None:
                            evidence.write(line)
                            evidence.flush()
                        output_chunks.append(line)
                    process.stdout.close()
                    return_code = process.wait()
        except OSError as exc:
            duration = round(time.monotonic() - started, 3)
            self.commands.append(
                {
                    "name": name,
                    "argv": command,
                    "exit_code": 1,
                    "duration": duration,
                    "log": display_path(log_path),
                }
            )
            raise GateFailure(f"could not write log for {name}: {exc}") from exc

        duration = round(time.monotonic() - started, 3)
        self.commands.append(
            {
                "name": name,
                "argv": command,
                "exit_code": return_code,
                "duration": duration,
                "log": display_path(log_path),
            }
        )
        print(f"[{name}] exit_code={return_code} duration={duration:.3f}s", flush=True)
        if return_code != 0:
            raise GateFailure(
                f"{name} failed with exit code {return_code}; see {display_path(log_path)}"
            )
        return "".join(output_chunks)

    def package_argv(self) -> list[str]:
        assert self.package_path is not None
        argv = [
            sys.executable,
            str(PACKAGE_SCRIPT),
            "--version",
            self.args.version,
            "--output",
            str(self.package_path),
        ]
        if self.args.require_clean:
            argv.append("--require-clean")
        return argv

    def go_modules_env(self) -> dict[str, str]:
        env = os.environ.copy()
        existing_goflags = env.get("GOFLAGS", "").strip()
        env["GOFLAGS"] = f"{existing_goflags} -mod=readonly".strip()
        return env

    def package_smoke_run_root(self) -> Path:
        return VAR_DIR / "package-smoke-run"

    def package_smoke_copy_path(self) -> Path:
        assert self.package_path is not None
        return self.package_smoke_run_root() / (self.package_path.name or "package")

    def command_plan(self) -> list[tuple[str, list[str], Path | None]]:
        assert self.package_path is not None
        plan: list[tuple[str, list[str], Path | None]] = [
            ("git-commit", ["git", "rev-parse", "HEAD"], None),
            (
                "git-status",
                ["git", "status", "--porcelain", "--untracked-files=all"],
                None,
            ),
            ("git-tree", ["git", "rev-parse", "HEAD^{tree}"], None),
            ("git-ls-files", ["git", "ls-files", "-v"], None),
        ]
        for target in GATE_TARGETS:
            evidence_path = EVIDENCE_DIR / "audit.log" if target == "audit" else None
            plan.append((target, gate_command(target), evidence_path))
            if target == "tools":
                plan.append(
                    ("go-version", ["go", "version"], EVIDENCE_DIR / "go-version.txt")
                )
                plan.append(
                    (
                        "go-modules",
                        ["go", "list", "-m", "-json", "all"],
                        EVIDENCE_DIR / "go-modules.json",
                    )
                )
        plan.extend(
            [
                ("package-build", self.package_argv(), None),
                (
                    "package-verify",
                    [sys.executable, str(PACKAGE_SCRIPT), "--verify", str(self.package_path)],
                    None,
                ),
                (
                    "package-smoke",
                    package_smoke_command(self.package_smoke_copy_path()),
                    EVIDENCE_DIR / "package-smoke.log",
                ),
            ]
        )
        return plan

    def run_package_smoke(self, evidence_path: Path | None = None) -> None:
        assert self.package_path is not None
        run_root = self.package_smoke_run_root()
        if run_root.is_dir():
            shutil.rmtree(run_root)
        elif run_root.exists():
            run_root.unlink()
        run_root.mkdir(parents=True, exist_ok=True)
        smoke_package = self.package_smoke_copy_path()
        try:
            shutil.copytree(self.package_path, smoke_package)
            self.run_command(
                "package-smoke",
                package_smoke_command(smoke_package),
                evidence_path=evidence_path,
            )
        finally:
            shutil.rmtree(run_root, ignore_errors=True)
            if run_root.exists():
                raise GateFailure(f"could not clean package smoke copy: {run_root}")

    def dry_run(self) -> None:
        self.package_path = self.resolve_package_path()
        print(
            "release-gate dry-run: no commands will be executed; "
            "no report or evidence will be written."
        )
        for name, argv, _ in self.command_plan():
            print(f"[{name}] $ {shlex.join(argv)}")

    def copy_tool_evidence(self) -> None:
        sources = (
            (ROOT / "scripts" / "tools.versions.env", EVIDENCE_DIR / "tools.versions.env"),
            (ROOT / ".tools" / "tools.lock", EVIDENCE_DIR / "tools.lock"),
        )
        for source, destination in sources:
            if not source.is_file():
                raise GateFailure(f"required tool evidence is missing: {display_path(source)}")
            shutil.copyfile(source, destination)

    def execute(self) -> None:
        self.prepare_evidence()
        self.package_path = self.resolve_package_path()
        self.report["package_path"] = str(self.package_path)

        for name, argv, evidence_path in self.command_plan():
            if name == "package-smoke":
                self.run_package_smoke(evidence_path)
                continue
            env = self.go_modules_env() if name == "go-modules" else None
            output = self.run_command(name, argv, evidence_path=evidence_path, env=env)
            if name == "git-commit":
                self.report["git_commit"] = output.strip() or None
            elif name == "git-status":
                self.report["git_dirty"] = bool(output.strip())
                if self.args.require_clean and self.report["git_dirty"]:
                    raise GateFailure(
                        "git working tree is dirty; --require-clean refuses release gate"
                    )
            elif name == "git-tree":
                self.report["git_tree"] = output.strip() or None
            elif name == "git-ls-files":
                assume_unchanged = has_assume_unchanged(output)
                skip_worktree = has_skip_worktree(output)
                self.report["git_assume_unchanged"] = assume_unchanged
                self.report["git_skip_worktree"] = skip_worktree
                if assume_unchanged or skip_worktree:
                    self.report["git_dirty"] = True
                    if self.args.require_clean:
                        raise GateFailure(
                            "git assume-unchanged or skip-worktree entries detected; "
                            "--require-clean refuses release gate"
                        )
            elif name == "go-version":
                self.report["go_version"] = output.strip() or None
            elif name == "tools":
                self.copy_tool_evidence()

        assert self.package_path is not None
        manifest = self.package_path / "MANIFEST.json"
        if not manifest.is_file():
            raise GateFailure(f"package manifest is missing: {manifest}")
        self.report["manifest_sha256"] = sha256_file(manifest)
        self.report["status"] = "passed"

    def write_report(self) -> None:
        REPORT_PATH.parent.mkdir(parents=True, exist_ok=True)
        temporary = REPORT_PATH.with_name(f"{REPORT_PATH.name}.tmp")
        temporary.write_text(
            json.dumps(self.report, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )
        temporary.replace(REPORT_PATH)


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--require-clean", action="store_true")
    parser.add_argument("--version", default="dev")
    parser.add_argument("--output", type=Path)
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="print the command plan without executing it or writing reports",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    gate = ReleaseGate(args)
    if args.dry_run:
        try:
            gate.dry_run()
        except GateFailure as exc:
            print(f"release-gate dry-run: FAILED: {exc}", file=sys.stderr, flush=True)
            return 1
        except Exception as exc:
            print(
                f"release-gate dry-run: FAILED: {type(exc).__name__}: {exc}",
                file=sys.stderr,
                flush=True,
            )
            return 1
        return 0

    exit_code = 1
    try:
        gate.execute()
        exit_code = 0
    except GateFailure as exc:
        gate.report["status"] = "failed"
        gate.report["error"] = str(exc)
        print(f"\nrelease-gate: FAILED: {exc}", file=sys.stderr, flush=True)
    except KeyboardInterrupt:
        gate.report["status"] = "failed"
        gate.report["error"] = "interrupted"
        exit_code = 130
        print("\nrelease-gate: interrupted", file=sys.stderr, flush=True)
    except Exception as exc:  # Keep a report for unexpected failures as well.
        gate.report["status"] = "failed"
        gate.report["error"] = f"{type(exc).__name__}: {exc}"
        traceback.print_exc()
        exit_code = 1
    finally:
        gate.report["generated_at"] = utc_now()
        try:
            gate.write_report()
        except Exception as exc:
            gate.report["status"] = "failed"
            gate.report["error"] = f"could not write report: {exc}"
            print(f"release-gate: could not write report: {exc}", file=sys.stderr, flush=True)
            exit_code = 1

    print(f"release-gate: {gate.report['status']} ({display_path(REPORT_PATH)})", flush=True)
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
