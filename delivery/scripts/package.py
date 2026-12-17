#!/usr/bin/env python3
"""Build and verify the QAQ single-machine delivery package."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import re
import shutil
import stat
import subprocess
from datetime import datetime, timezone
from pathlib import Path, PurePosixPath, PureWindowsPath
from typing import Any

ROOT = Path(__file__).resolve().parents[2]
DELIVERY = ROOT / "delivery"

SCHEMA_VERSION = "qaq-delivery-manifest-v1"
MANIFEST_NAME = "MANIFEST.json"
EXPECTED_BINARIES = ("qaqd", "qaq-worker", "qaq-index", "qaqctl")
PACKAGE_STATUS = "internal_dev_verified / not_production_ready"
REQUIRED_GO_VERSION = "go1.26.12"
GO_ENV_KEYS = ("GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS")
GO_BUILD_FLAGS = ("-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=")
_SHA256_RE = re.compile(r"[0-9a-fA-F]{64}\Z")


class PackageError(Exception):
    """An expected package failure with a stable machine-readable code."""

    def __init__(self, code: str, message: str, path: str | None = None) -> None:
        super().__init__(message)
        self.code = code
        self.path = path

    def as_dict(self) -> dict[str, str]:
        result = {"code": self.code, "error": str(self)}
        if self.path is not None:
            result["path"] = self.path
        return result


def sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def run(command: list[str], env: dict[str, str] | None = None) -> None:
    print("[package]", " ".join(command), flush=True)
    if env is None:
        subprocess.run(command, cwd=ROOT, check=True)
    else:
        subprocess.run(command, cwd=ROOT, check=True, env=env)


def _validate_go_version(go_version: str) -> None:
    if go_version.split()[:3] != ["go", "version", REQUIRED_GO_VERSION]:
        raise PackageError(
            "unsupported_go_version",
            f"{REQUIRED_GO_VERSION} is required; found {go_version}",
        )


def _go_environment() -> tuple[dict[str, str], dict[str, str]]:
    """Read target Go settings and return an environment safe for builds."""
    env = os.environ.copy()
    # External GOFLAGS can silently add tags, ldflags, or other build options.
    # Query and build with it cleared, then pin the reported target settings.
    env["GOFLAGS"] = ""
    go_env: dict[str, str] = {}
    for key in GO_ENV_KEYS:
        value = subprocess.check_output(
            ["go", "env", key],
            cwd=ROOT,
            text=True,
            env=env,
        ).strip()
        go_env[key] = value
    for key in GO_ENV_KEYS[:3]:
        if not go_env[key]:
            raise PackageError("invalid_go_env", f"go env {key} returned an empty value")
    env.update(go_env)
    return go_env, env


def _is_reparse_stat(file_stat: os.stat_result) -> bool:
    """Treat Windows junctions and other reparse points like symlinks."""
    if stat.S_ISLNK(file_stat.st_mode):
        return True
    attributes = getattr(file_stat, "st_file_attributes", 0)
    return bool(attributes & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))


def _source_date_epoch() -> int | None:
    value = os.environ.get("SOURCE_DATE_EPOCH")
    if value is None:
        return None
    if not re.fullmatch(r"[0-9]+", value):
        raise PackageError(
            "invalid_source_date_epoch",
            "SOURCE_DATE_EPOCH must be a non-negative decimal integer",
        )
    try:
        epoch = int(value)
    except ValueError as exc:
        raise PackageError(
            "invalid_source_date_epoch",
            "SOURCE_DATE_EPOCH integer is too large",
        ) from exc
    try:
        datetime.fromtimestamp(epoch, timezone.utc)
    except (OverflowError, OSError, ValueError) as exc:
        raise PackageError(
            "invalid_source_date_epoch",
            "SOURCE_DATE_EPOCH is outside the supported UTC datetime range",
        ) from exc
    return epoch


def _build_time(epoch: int | None) -> datetime:
    if epoch is None:
        return datetime.now(timezone.utc)
    return datetime.fromtimestamp(epoch, timezone.utc)


def _json_object(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON key: {key}")
        result[key] = value
    return result


def _relative_parts(value: Any) -> tuple[str, ...]:
    if not isinstance(value, str) or not value or "\x00" in value:
        raise PackageError("invalid_path", "file path must be a non-empty string", str(value))
    # Manifests use POSIX separators on every platform. Rejecting backslashes
    # also prevents Windows traversal syntax from being treated as a filename
    # when a package is verified on POSIX.
    if "\\" in value:
        raise PackageError("invalid_path", "file path must use POSIX separators", value)
    # A colon can introduce a Windows alternate data stream even when the
    # path is otherwise relative, so reject it in every path segment.
    if ":" in value:
        raise PackageError("invalid_path", "file path cannot contain ':'", value)
    posix_path = PurePosixPath(value)
    windows_path = PureWindowsPath(value)
    if posix_path.is_absolute() or windows_path.is_absolute() or windows_path.drive:
        raise PackageError("invalid_path", "file path must be relative", value)
    parts = tuple(value.split("/"))
    # Trailing dots/spaces are aliases for other names on Windows and can hide
    # a traversal component such as ".. " from a naïve string comparison.
    if any(part in ("", ".", "..") or part.endswith((" ", ".")) for part in parts):
        raise PackageError("invalid_path", "file path must be canonical and cannot traverse", value)
    if value == MANIFEST_NAME:
        raise PackageError("invalid_path", "MANIFEST.json cannot list itself", value)
    return parts


def _binary_suffix(manifest: dict[str, Any]) -> str:
    platform_name = manifest.get("platform")
    if not isinstance(platform_name, str) or not platform_name.strip():
        raise PackageError("invalid_platform", "manifest platform must be a non-empty string")
    suffix = manifest.get("binary_suffix")
    if suffix is None:
        suffix = ".exe" if platform_name.casefold().startswith("windows") else ""
    if not isinstance(suffix, str) or suffix not in ("", ".exe"):
        raise PackageError("invalid_platform", "manifest binary suffix must be empty or .exe")
    return suffix


def _iter_regular_files(root: Path):
    """Yield (relative POSIX path, path) without following any symlink."""
    stack = [root]
    while stack:
        directory = stack.pop()
        with os.scandir(directory) as entries:
            for entry in entries:
                path = Path(entry.path)
                relative = path.relative_to(root).as_posix()
                if _is_reparse_stat(entry.stat(follow_symlinks=False)):
                    raise PackageError("symlink_not_allowed", "symlink is not allowed", relative)
                if entry.is_dir(follow_symlinks=False):
                    stack.append(path)
                elif entry.is_file(follow_symlinks=False):
                    yield relative, path
                else:
                    raise PackageError("not_regular_file", "package entry is not a regular file", relative)


def _verify_package(package_dir: Path) -> int:
    if not package_dir.is_dir():
        raise PackageError("package_not_found", "package directory does not exist", str(package_dir))

    manifest_path = package_dir / MANIFEST_NAME
    try:
        manifest_stat = manifest_path.lstat()
    except FileNotFoundError as exc:
        raise PackageError("manifest_missing", "MANIFEST.json is missing", MANIFEST_NAME) from exc
    if _is_reparse_stat(manifest_stat):
        raise PackageError("symlink_not_allowed", "MANIFEST.json cannot be a symlink", MANIFEST_NAME)
    if not stat.S_ISREG(manifest_stat.st_mode):
        raise PackageError("not_regular_file", "MANIFEST.json is not a regular file", MANIFEST_NAME)

    try:
        manifest = json.loads(
            manifest_path.read_text(encoding="utf-8"),
            object_pairs_hook=_json_object,
        )
    except (UnicodeDecodeError, ValueError, RecursionError) as exc:
        raise PackageError("invalid_manifest_json", f"MANIFEST.json is not valid JSON: {exc}", MANIFEST_NAME) from exc
    if not isinstance(manifest, dict):
        raise PackageError("invalid_manifest", "manifest root must be a JSON object", MANIFEST_NAME)
    if manifest.get("schema_version") != SCHEMA_VERSION:
        raise PackageError(
            "invalid_schema_version",
            f"schema_version must be {SCHEMA_VERSION}",
            MANIFEST_NAME,
        )

    suffix = _binary_suffix(manifest)
    expected_binaries = [f"bin/{name}{suffix}" for name in EXPECTED_BINARIES]
    binaries = manifest.get("binaries")
    if (
        not isinstance(binaries, list)
        or len(binaries) != len(expected_binaries)
        or any(not isinstance(item, str) for item in binaries)
        or len(set(binaries)) != len(binaries)
        or set(binaries) != set(expected_binaries)
    ):
        raise PackageError(
            "invalid_binaries",
            "binaries must list exactly qaqd, qaq-worker, qaq-index and qaqctl for the manifest platform",
        )
    for binary in binaries:
        _relative_parts(binary)

    files = manifest.get("files")
    if not isinstance(files, list):
        raise PackageError("invalid_files", "manifest files must be a list")

    expected_files: dict[str, tuple[int, str]] = {}
    root_resolved = package_dir.resolve()
    for entry in files:
        if not isinstance(entry, dict):
            raise PackageError("invalid_file_entry", "each files entry must be an object")
        relative = entry.get("path")
        parts = _relative_parts(relative)
        if relative in expected_files:
            raise PackageError("duplicate_file", "file path appears more than once", relative)
        size = entry.get("bytes")
        if isinstance(size, bool) or not isinstance(size, int) or size < 0:
            raise PackageError("invalid_file_size", "file bytes must be a non-negative integer", relative)
        expected_hash = entry.get("sha256")
        if not isinstance(expected_hash, str) or not _SHA256_RE.fullmatch(expected_hash):
            raise PackageError("invalid_file_sha256", "file sha256 must be a 64-character hex digest", relative)
        candidate = package_dir.joinpath(*parts)
        try:
            candidate_stat = candidate.lstat()
        except FileNotFoundError:
            candidate_stat = None
        if candidate_stat is not None and _is_reparse_stat(candidate_stat):
            raise PackageError("symlink_not_allowed", "file cannot be a symlink", relative)
        try:
            candidate.resolve().relative_to(root_resolved)
        except ValueError as exc:
            raise PackageError("path_traversal", "file path escapes the package directory", relative) from exc
        expected_files[relative] = (size, expected_hash.casefold())

    for binary in expected_binaries:
        if binary not in expected_files:
            raise PackageError("binary_not_listed", "binary is missing from the files manifest", binary)

    actual_files: dict[str, Path] = {}
    for relative, path in _iter_regular_files(package_dir):
        if relative == MANIFEST_NAME:
            continue
        actual_files[relative] = path

    missing = sorted(set(expected_files) - set(actual_files))
    if missing:
        raise PackageError("missing_file", "file listed in the manifest is missing", missing[0])
    extra = sorted(set(actual_files) - set(expected_files))
    if extra:
        raise PackageError("extra_file", "file is not listed in the manifest", extra[0])

    for relative, (expected_size, expected_hash) in expected_files.items():
        path = actual_files[relative]
        try:
            actual_size = path.stat().st_size
        except OSError as exc:
            raise PackageError("file_unreadable", f"cannot stat file: {exc}", relative) from exc
        if actual_size != expected_size:
            raise PackageError(
                "size_mismatch",
                f"file size mismatch: expected {expected_size}, found {actual_size}",
                relative,
            )
        try:
            actual_hash = sha256(path)
        except OSError as exc:
            raise PackageError("file_unreadable", f"cannot read file: {exc}", relative) from exc
        if actual_hash != expected_hash:
            raise PackageError("sha256_mismatch", "file SHA-256 does not match the manifest", relative)

    return len(expected_files)


def verify_package(package_dir: Path | str) -> dict[str, Any]:
    """Verify a package and return a JSON-serializable result."""
    root = Path(package_dir)
    try:
        count = _verify_package(root)
        resolved = str(root.resolve())
    except PackageError as exc:
        return {"ok": False, "package": str(root), **exc.as_dict()}
    except OSError as exc:
        error = PackageError("io_error", str(exc))
        return {"ok": False, "package": str(root), **error.as_dict()}
    except (RuntimeError, RecursionError) as exc:
        error = PackageError("verification_failed", str(exc) or type(exc).__name__)
        return {"ok": False, "package": str(root), **error.as_dict()}
    return {"ok": True, "package": resolved, "files": count}


def _collect_files(output: Path) -> list[dict[str, Any]]:
    files: list[dict[str, Any]] = []
    for relative, path in sorted(_iter_regular_files(output), key=lambda item: item[0]):
        if relative == MANIFEST_NAME:
            continue
        files.append({
            "path": relative,
            "bytes": path.stat().st_size,
            "sha256": sha256(path),
        })
    return files


def build_package(
    output: Path | str | None = None,
    version: str = "dev",
    require_clean: bool = False,
) -> dict[str, Any]:
    """Build a package and return the JSON-serializable build summary."""
    epoch = _source_date_epoch()
    git_status = subprocess.check_output(
        ["git", "status", "--porcelain", "--untracked-files=all"],
        cwd=ROOT,
        text=True,
    )
    git_tracked = subprocess.check_output(["git", "ls-files", "-v"], cwd=ROOT, text=True)
    hidden_changes = False
    for line in git_tracked.splitlines():
        tag = line[:1]
        if tag.islower() or tag == "S":
            hidden_changes = True
            break
    dirty = bool(git_status.strip()) or hidden_changes
    if require_clean and dirty:
        raise PackageError(
            "dirty_worktree",
            "git working tree is dirty; --require-clean refuses to build",
        )

    go_version = subprocess.check_output(["go", "version"], text=True).strip()
    _validate_go_version(go_version)
    go_env, build_env = _go_environment()
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    source_tree = subprocess.check_output(
        ["git", "rev-parse", "HEAD^{tree}"],
        cwd=ROOT,
        text=True,
    ).strip()
    suffix = ".exe" if go_env["GOOS"] == "windows" else ""
    generated = _build_time(epoch)
    stamp = generated.strftime("%Y%m%dT%H%M%SZ")
    output_path = (Path(output) if output is not None else ROOT / "dist" / f"qaq-delivery-{version}-{stamp}").resolve()
    if output_path.exists():
        if not output_path.is_dir():
            raise PackageError("invalid_output", "output path is not a directory", str(output_path))
        if any(output_path.iterdir()):
            raise PackageError("output_not_empty", "output directory must be empty", str(output_path))

    for directory in [
        "bin",
        "deploy/profiles",
        "deploy/knowledge-profiles",
        "deploy/certs",
        "config",
        "scripts",
        "var",
        "logs",
    ]:
        (output_path / directory).mkdir(parents=True, exist_ok=True)

    for command in EXPECTED_BINARIES:
        run([
            "go",
            "build",
            *GO_BUILD_FLAGS,
            "-o",
            str(output_path / "bin" / f"{command}{suffix}"),
            f"./cmd/{command}",
        ], env=build_env)

    shutil.copy2(ROOT / "deploy" / "config.example.toml", output_path / "deploy" / "config.example.toml")
    for directory in ["profiles", "knowledge-profiles"]:
        for path in (ROOT / "deploy" / directory).glob("*.toml"):
            shutil.copy2(path, output_path / "deploy" / directory / path.name)
    alerts = ROOT / "deploy" / "prometheus-alerts.yml"
    if alerts.exists():
        shutil.copy2(alerts, output_path / "deploy" / alerts.name)
    shutil.copy2(DELIVERY / "README.md", output_path / "README.md")
    shutil.copy2(DELIVERY / "certs" / "README.md", output_path / "deploy" / "certs" / "README.md")
    for script in ["start.sh", "stop.sh", "health.sh", "smoke.sh"]:
        target = output_path / "scripts" / script
        shutil.copy2(DELIVERY / "scripts" / script, target)
        if os.name != "nt":
            target.chmod(0o755)

    files = _collect_files(output_path)
    manifest = {
        "schema_version": SCHEMA_VERSION,
        "generated_at": generated.isoformat(),
        "version": version,
        "status": PACKAGE_STATUS,
        "go_version": go_version,
        "go_env": go_env,
        "platform": platform.platform(),
        "binary_suffix": suffix,
        "source_commit": commit,
        "source_tree": source_tree,
        "source_dirty": dirty,
        "source_date_epoch": epoch,
        "build_flags": list(GO_BUILD_FLAGS),
        "binaries": [f"bin/{name}{suffix}" for name in EXPECTED_BINARIES],
        "files": files,
        "known_boundaries": [
            "M4-4 capacity and performance record is not complete",
            "production certificate lifecycle is not implemented",
            "production release gate remains blocked by real capacity data and production certificate lifecycle",
            "backup is full-copy, not incremental",
            "not production ready",
        ],
    }
    (output_path / MANIFEST_NAME).write_text(
        json.dumps(manifest, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    return {
        "ok": True,
        "output": str(output_path),
        "files": len(files),
        "source_dirty": dirty,
        "source_date_epoch": epoch,
        "status": PACKAGE_STATUS,
    }


def _print_json(result: dict[str, Any]) -> None:
    print(json.dumps(result, ensure_ascii=False, sort_keys=True))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, help="output directory for a build")
    parser.add_argument("--version", default="dev", help="delivery version (default: dev)")
    parser.add_argument("--verify", type=Path, metavar="PACKAGE_DIR", help="verify an existing package")
    parser.add_argument(
        "--require-clean",
        action="store_true",
        help="refuse to build when git status or assume-unchanged entries mark the tree dirty",
    )
    args = parser.parse_args(argv)

    if args.verify is not None:
        result = verify_package(args.verify)
        _print_json(result)
        return 0 if result["ok"] else 1

    try:
        result = build_package(args.output, args.version, args.require_clean)
    except PackageError as exc:
        result = {"ok": False, **exc.as_dict()}
        _print_json(result)
        return 1
    except subprocess.CalledProcessError as exc:
        error = PackageError("command_failed", f"command exited with status {exc.returncode}: {exc.cmd}")
        _print_json({"ok": False, **error.as_dict()})
        return 1
    except OSError as exc:
        error = PackageError("io_error", str(exc))
        _print_json({"ok": False, **error.as_dict()})
        return 1
    _print_json(result)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
