"""Unit tests for delivery package construction and verification."""

from __future__ import annotations

import contextlib
import copy
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

try:
    from delivery.scripts import package
except ModuleNotFoundError:  # Allow running this file directly as well.
    import package  # type: ignore[no-redef]


class PackageVerificationTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.temporary_path = Path(temporary.name)
        self.root = self.temporary_path / "package"
        (self.root / "bin").mkdir(parents=True)
        self.payloads = {
            "bin/qaqd": b"qaqd-binary\x00",
            "bin/qaq-worker": b"worker-binary\x00",
            "bin/qaq-index": b"index-binary\x00",
            "bin/qaqctl": b"qaqctl-binary\x00",
            "README.md": b"delivery readme\n",
        }
        for relative, content in self.payloads.items():
            (self.root / relative).write_bytes(content)
        self.manifest = {
            "schema_version": package.SCHEMA_VERSION,
            "generated_at": "2023-11-14T22:13:20+00:00",
            "version": "test",
            "status": package.PACKAGE_STATUS,
            "platform": "Linux-Test",
            "binary_suffix": "",
            "source_commit": "a" * 40,
            "source_dirty": False,
            "binaries": list(self.payloads)[:-1],
            "files": [
                {
                    "path": relative,
                    "bytes": len(content),
                    "sha256": package.sha256(self.root / relative),
                }
                for relative, content in sorted(self.payloads.items())
            ],
        }
        self._write_manifest()

    def _write_manifest(self) -> None:
        (self.root / package.MANIFEST_NAME).write_text(
            json.dumps(self.manifest, indent=2) + "\n",
            encoding="utf-8",
        )

    def _entry(self, relative: str) -> dict[str, object]:
        return next(entry for entry in self.manifest["files"] if entry["path"] == relative)

    def _assert_failure(self, code: str) -> dict[str, object]:
        result = package.verify_package(self.root)
        self.assertFalse(result["ok"], result)
        self.assertEqual(code, result["code"], result)
        return result

    def test_legal_package_verifies_without_git_or_go(self) -> None:
        with mock.patch.object(
            package.subprocess,
            "check_output",
            side_effect=AssertionError("verification must not invoke git or go"),
        ):
            result = package.verify_package(self.root)
        self.assertEqual(
            {"ok": True, "package": str(self.root.resolve()), "files": len(self.payloads)},
            result,
        )

    def test_verify_cli_prints_json_and_returns_zero(self) -> None:
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            code = package.main(["--verify", str(self.root)])
        self.assertEqual(0, code)
        result = json.loads(stdout.getvalue().splitlines()[-1])
        self.assertTrue(result["ok"])
        self.assertEqual(len(self.payloads), result["files"])

    def test_verify_process_exit_codes_and_json(self) -> None:
        command = [sys.executable, "-B", str(Path(package.__file__)), "--verify", str(self.root)]
        success = subprocess.run(command, capture_output=True, text=True, check=False)
        self.assertEqual(0, success.returncode, success.stderr)
        self.assertTrue(json.loads(success.stdout)["ok"])

        (self.root / "README.md").unlink()
        failure = subprocess.run(command, capture_output=True, text=True, check=False)
        self.assertEqual(1, failure.returncode, failure.stderr)
        result = json.loads(failure.stdout)
        self.assertFalse(result["ok"])
        self.assertEqual("missing_file", result["code"])

    def test_missing_file_is_rejected(self) -> None:
        (self.root / "README.md").unlink()
        result = self._assert_failure("missing_file")
        self.assertEqual("README.md", result["path"])

    def test_missing_binary_is_rejected(self) -> None:
        (self.root / "bin/qaqd").unlink()
        self._assert_failure("missing_file")

    def test_extra_file_is_rejected(self) -> None:
        (self.root / "unlisted.txt").write_text("extra", encoding="utf-8")
        result = self._assert_failure("extra_file")
        self.assertEqual("unlisted.txt", result["path"])

    def test_nested_manifest_is_an_extra_file(self) -> None:
        (self.root / "docs").mkdir()
        (self.root / "docs" / package.MANIFEST_NAME).write_text("{}", encoding="utf-8")
        result = self._assert_failure("extra_file")
        self.assertEqual("docs/MANIFEST.json", result["path"])

    def test_size_mismatch_is_rejected(self) -> None:
        self._entry("README.md")["bytes"] += 1
        self._write_manifest()
        result = self._assert_failure("size_mismatch")
        self.assertEqual("README.md", result["path"])

    def test_sha256_mismatch_is_rejected(self) -> None:
        self._entry("README.md")["sha256"] = "0" * 64
        self._write_manifest()
        result = self._assert_failure("sha256_mismatch")
        self.assertEqual("README.md", result["path"])

    def test_path_traversal_is_rejected(self) -> None:
        outside = self.temporary_path / "outside.txt"
        outside.write_text("outside", encoding="utf-8")
        self._entry("README.md")["path"] = "../outside.txt"
        self._write_manifest()
        result = self._assert_failure("invalid_path")
        self.assertEqual("../outside.txt", result["path"])

    def test_absolute_and_backslash_paths_are_rejected(self) -> None:
        original = copy.deepcopy(self.manifest)
        invalid_paths = (
            "/tmp/outside.txt",
            "..\\outside.txt",
            "C:\\outside.txt",
            "./README.md",
            "dir/../README.md",
            "dir//README.md",
            "dir/.. /README.md",
            "README.md/",
            "bin/qaqd:stream",
            "dir/file:stream",
        )
        for invalid in invalid_paths:
            with self.subTest(path=invalid):
                self.manifest = copy.deepcopy(original)
                self._entry("README.md")["path"] = invalid
                self._write_manifest()
                self._assert_failure("invalid_path")

    def test_duplicate_file_entry_is_rejected(self) -> None:
        self.manifest["files"].append(copy.deepcopy(self._entry("README.md")))
        self._write_manifest()
        self._assert_failure("duplicate_file")

    def test_symlink_file_is_rejected(self) -> None:
        target = self.temporary_path / "outside.txt"
        target.write_text("outside", encoding="utf-8")
        path = self.root / "README.md"
        path.unlink()
        try:
            path.symlink_to(target)
        except (OSError, NotImplementedError) as exc:
            self.skipTest(f"symlinks are unavailable: {exc}")
        result = self._assert_failure("symlink_not_allowed")
        self.assertEqual("README.md", result["path"])

    def test_symlink_binary_is_rejected(self) -> None:
        target = self.temporary_path / "outside-binary"
        target.write_bytes(b"outside")
        path = self.root / "bin/qaqd"
        path.unlink()
        try:
            path.symlink_to(target)
        except (OSError, NotImplementedError) as exc:
            self.skipTest(f"symlinks are unavailable: {exc}")
        self._assert_failure("symlink_not_allowed")

    def test_symlink_directory_is_rejected(self) -> None:
        outside = self.temporary_path / "outside-directory"
        outside.mkdir()
        try:
            (self.root / "linked-directory").symlink_to(outside, target_is_directory=True)
        except (OSError, NotImplementedError) as exc:
            self.skipTest(f"symlinks are unavailable: {exc}")
        self._assert_failure("symlink_not_allowed")

    def test_symlink_branch_is_covered_without_os_privileges(self) -> None:
        real_scandir = os.scandir

        class SimulatedEntry:
            def __init__(self, entry: os.DirEntry[str]) -> None:
                self.entry = entry
                self.path = entry.path

            def stat(self, *, follow_symlinks: bool = True) -> os.stat_result:
                if self.entry.name == "README.md":
                    return mock.Mock(st_mode=package.stat.S_IFLNK, st_file_attributes=0)
                return self.entry.stat(follow_symlinks=follow_symlinks)

            def is_dir(self, *, follow_symlinks: bool = True) -> bool:
                return self.entry.is_dir(follow_symlinks=follow_symlinks)

            def is_file(self, *, follow_symlinks: bool = True) -> bool:
                return self.entry.is_file(follow_symlinks=follow_symlinks)

        @contextlib.contextmanager
        def simulated_scandir(path: str | os.PathLike[str]):
            with real_scandir(path) as entries:
                yield [SimulatedEntry(entry) for entry in entries]

        with mock.patch.object(package.os, "scandir", side_effect=simulated_scandir):
            result = self._assert_failure("symlink_not_allowed")
        self.assertEqual("README.md", result["path"])

    def test_missing_manifest_is_rejected(self) -> None:
        (self.root / package.MANIFEST_NAME).unlink()
        self._assert_failure("manifest_missing")

    def test_malformed_manifest_is_rejected(self) -> None:
        (self.root / package.MANIFEST_NAME).write_text("{not json", encoding="utf-8")
        self._assert_failure("invalid_manifest_json")

    def test_wrong_schema_is_rejected(self) -> None:
        self.manifest["schema_version"] = "qaq-delivery-manifest-v2"
        self._write_manifest()
        self._assert_failure("invalid_schema_version")

    def test_incomplete_binaries_list_is_rejected(self) -> None:
        self.manifest["binaries"].pop()
        self._write_manifest()
        self._assert_failure("invalid_binaries")

    def test_binary_must_be_in_files_manifest(self) -> None:
        self.manifest["files"] = [
            entry for entry in self.manifest["files"] if entry["path"] != "bin/qaqd"
        ]
        self._write_manifest()
        self._assert_failure("binary_not_listed")

    def test_boolean_file_size_is_rejected(self) -> None:
        self._entry("README.md")["bytes"] = True
        self._write_manifest()
        self._assert_failure("invalid_file_size")

    def test_uppercase_sha256_is_accepted(self) -> None:
        entry = self._entry("README.md")
        entry["sha256"] = str(entry["sha256"]).upper()
        self._write_manifest()
        self.assertTrue(package.verify_package(self.root)["ok"])

    def test_verify_cli_failure_returns_nonzero_json(self) -> None:
        (self.root / "README.md").unlink()
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            code = package.main(["--verify", str(self.root)])
        self.assertEqual(1, code)
        result = json.loads(stdout.getvalue().splitlines()[-1])
        self.assertFalse(result["ok"])
        self.assertEqual("missing_file", result["code"])

    def test_verify_runtime_errors_return_json_without_traceback(self) -> None:
        cases = (
            (RuntimeError("runtime failure"), "runtime failure"),
            (RecursionError("recursive failure"), "recursive failure"),
        )
        for error, message in cases:
            with self.subTest(error=type(error).__name__):
                stdout = io.StringIO()
                with mock.patch.object(package, "_verify_package", side_effect=error):
                    with contextlib.redirect_stdout(stdout):
                        code = package.main(["--verify", str(self.root)])
                self.assertEqual(1, code)
                result = json.loads(stdout.getvalue())
                self.assertFalse(result["ok"])
                self.assertEqual("verification_failed", result["code"])
                self.assertEqual(message, result["error"])


class FakeRepository:
    """Minimal repository fixture; Git and Go are replaced with deterministic fakes."""

    def __init__(self, root: Path) -> None:
        self.root = root
        self.git_status = ""
        self.git_tracked = "H README.md\n"
        self.source_commit = "b" * 40
        self.source_tree = "c" * 40
        self.go_version = "go version go1.26.11 test/os"
        self.go_env_values = {
            "GOOS": "linux",
            "GOARCH": "amd64",
            "CGO_ENABLED": "0",
            "GOFLAGS": "",
        }
        self.go_env_commands: list[str] = []
        self.system = "Linux"
        self.platform_name = "Linux-Test"
        self.build_commands: list[list[str]] = []
        self.build_environments: list[dict[str, str]] = []
        sources = {
            "deploy/config.example.toml": b"config = true\n",
            "deploy/profiles/policy.toml": b"policy = true\n",
            "deploy/knowledge-profiles/profile.toml": b"profile = true\n",
            "deploy/prometheus-alerts.yml": b"groups: []\n",
            "delivery/README.md": b"delivery\n",
            "delivery/certs/README.md": b"certificates\n",
            "delivery/scripts/start.sh": b"#!/bin/sh\n",
            "delivery/scripts/stop.sh": b"#!/bin/sh\n",
            "delivery/scripts/health.sh": b"#!/bin/sh\n",
            "delivery/scripts/smoke.sh": b"#!/bin/sh\n",
        }
        for relative, content in sources.items():
            path = root / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)

    def check_output(self, command: list[str], **kwargs: object) -> str:
        if command == ["go", "version"]:
            return self.go_version
        if command == ["git", "status", "--porcelain", "--untracked-files=all"]:
            if kwargs.get("cwd") != self.root:
                raise AssertionError(f"unexpected cwd: {kwargs.get('cwd')}")
            return self.git_status
        if command == ["git", "ls-files", "-v"]:
            if kwargs.get("cwd") != self.root:
                raise AssertionError(f"unexpected cwd: {kwargs.get('cwd')}")
            return self.git_tracked
        if command == ["git", "rev-parse", "HEAD"]:
            if kwargs.get("cwd") != self.root:
                raise AssertionError(f"unexpected cwd: {kwargs.get('cwd')}")
            return self.source_commit + "\n"
        if command == ["git", "rev-parse", "HEAD^{tree}"]:
            if kwargs.get("cwd") != self.root:
                raise AssertionError(f"unexpected cwd: {kwargs.get('cwd')}")
            return self.source_tree + "\n"
        if len(command) == 3 and command[:2] == ["go", "env"] and command[2] in self.go_env_values:
            if kwargs.get("cwd") != self.root:
                raise AssertionError(f"unexpected cwd: {kwargs.get('cwd')}")
            env = kwargs.get("env")
            if not isinstance(env, dict) or env.get("GOFLAGS") != "":
                raise AssertionError("go env must run with GOFLAGS cleared")
            self.go_env_commands.append(command[2])
            return self.go_env_values[command[2]] + "\n"
        raise AssertionError(f"unexpected command: {command}")

    def run(self, command: list[str], **kwargs: object) -> None:
        if command[:2] != ["go", "build"]:
            raise AssertionError(f"unexpected command: {command}")
        flag_end = 2 + len(package.GO_BUILD_FLAGS)
        if command[2:flag_end] != list(package.GO_BUILD_FLAGS):
            raise AssertionError(f"unexpected Go flags: {command[2:flag_end]}")
        if command[flag_end] != "-o":
            raise AssertionError(f"unexpected Go output flag: {command[flag_end]}")
        if set(kwargs) != {"cwd", "check", "env"}:
            raise AssertionError(f"unexpected subprocess options: {kwargs}")
        if kwargs.get("cwd") != self.root or kwargs.get("check") is not True:
            raise AssertionError(f"unexpected subprocess options: {kwargs}")
        env = kwargs.get("env")
        if not isinstance(env, dict):
            raise AssertionError("go build must receive an explicit environment")
        for key, value in self.go_env_values.items():
            if env.get(key) != value:
                raise AssertionError(f"unexpected build environment {key}: {env.get(key)!r}")
        self.build_environments.append(env.copy())
        output = Path(command[command.index("-o") + 1])
        output.write_bytes(b"fake-go-binary:" + command[-1].encode("utf-8"))
        self.build_commands.append(command)


class PackageBuildTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.temporary_path = Path(temporary.name)
        self.repository_root = self.temporary_path / "repository"
        self.repository_root.mkdir()
        self.repository = FakeRepository(self.repository_root)
        self.output = self.temporary_path / "output"
        for name, value in (
            ("ROOT", self.repository_root),
            ("DELIVERY", self.repository_root / "delivery"),
        ):
            patcher = mock.patch.object(package, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        for target, name, replacement in (
            (package.subprocess, "check_output", self.repository.check_output),
            (package.subprocess, "run", self.repository.run),
            (package.platform, "system", lambda: self.repository.system),
            (package.platform, "platform", lambda: self.repository.platform_name),
        ):
            patcher = mock.patch.object(target, name, side_effect=replacement)
            patcher.start()
            self.addCleanup(patcher.stop)

    def _invoke(self, *extra: str, epoch: str | None = "1700000000") -> tuple[int, dict[str, object]]:
        stdout = io.StringIO()
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("SOURCE_DATE_EPOCH", None)
            if epoch is not None:
                os.environ["SOURCE_DATE_EPOCH"] = epoch
            with contextlib.redirect_stdout(stdout):
                code = package.main(["--version", "v1", "--output", str(self.output), *extra])
        return code, json.loads(stdout.getvalue().splitlines()[-1])

    def test_build_is_verifiable_and_records_reproducible_metadata(self) -> None:
        code, result = self._invoke(epoch="1700000000")
        self.assertEqual(0, code, result)
        self.assertTrue(result["ok"])
        self.assertFalse(result["source_dirty"])
        self.assertEqual(1700000000, result["source_date_epoch"])
        self.assertEqual(package.PACKAGE_STATUS, result["status"])
        self.assertEqual(4, len(self.repository.build_commands))
        self.assertEqual(list(package.GO_ENV_KEYS), self.repository.go_env_commands)
        self.assertEqual(4, len(self.repository.build_environments))
        expected_build_flags = [
            "-trimpath",
            "-buildvcs=false",
            "-ldflags=-s -w -buildid=",
        ]
        self.assertEqual(expected_build_flags, list(package.GO_BUILD_FLAGS))

        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertEqual(package.SCHEMA_VERSION, manifest["schema_version"])
        self.assertEqual("2023-11-14T22:13:20+00:00", manifest["generated_at"])
        self.assertEqual(1700000000, manifest["source_date_epoch"])
        self.assertEqual(expected_build_flags, manifest["build_flags"])
        self.assertEqual(self.repository.source_commit, manifest["source_commit"])
        self.assertEqual(self.repository.source_tree, manifest["source_tree"])
        self.assertEqual(self.repository.go_env_values, manifest["go_env"])
        self.assertEqual(package.PACKAGE_STATUS, manifest["status"])
        self.assertFalse(manifest["source_dirty"])
        self.assertEqual(["bin/qaqd", "bin/qaq-worker", "bin/qaq-index", "bin/qaqctl"], manifest["binaries"])
        verification = package.verify_package(self.output)
        self.assertTrue(verification["ok"], verification)

    def test_external_goflags_are_cleared_for_go_env_and_build(self) -> None:
        with mock.patch.dict(os.environ, {"GOFLAGS": "-tags=hidden -ldflags=-s"}):
            code, result = self._invoke()
        self.assertEqual(0, code, result)
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertEqual("", manifest["go_env"]["GOFLAGS"])
        self.assertEqual(list(package.GO_BUILD_FLAGS), manifest["build_flags"])
        self.assertEqual(4, len(self.repository.build_environments))
        for env in self.repository.build_environments:
            self.assertEqual("", env["GOFLAGS"])

    def test_source_date_epoch_controls_default_output_timestamp(self) -> None:
        stdout = io.StringIO()
        with mock.patch.dict(os.environ, {"SOURCE_DATE_EPOCH": "1700000000"}):
            with contextlib.redirect_stdout(stdout):
                code = package.main(["--version", "v1"])
        self.assertEqual(0, code)
        result = json.loads(stdout.getvalue().splitlines()[-1])
        self.assertEqual(
            str(self.repository_root / "dist" / "qaq-delivery-v1-20231114T221320Z"),
            result["output"],
        )

    def test_unset_source_date_epoch_uses_current_utc(self) -> None:
        before = datetime.now(timezone.utc)
        code, result = self._invoke(epoch=None)
        after = datetime.now(timezone.utc)
        self.assertEqual(0, code, result)
        self.assertIsNone(result["source_date_epoch"])
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        generated = datetime.fromisoformat(manifest["generated_at"])
        self.assertIsNotNone(generated.tzinfo)
        self.assertGreaterEqual(generated, before)
        self.assertLessEqual(generated, after)

    def test_dirty_build_is_allowed_and_recorded(self) -> None:
        self.repository.git_status = " M README.md\n"
        code, result = self._invoke()
        self.assertEqual(0, code, result)
        self.assertTrue(result["source_dirty"])
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertTrue(manifest["source_dirty"])
        self.assertTrue(package.verify_package(self.output)["ok"])

    def test_assume_unchanged_marks_ordinary_build_dirty(self) -> None:
        self.repository.git_tracked = "h README.md\n"
        code, result = self._invoke()
        self.assertEqual(0, code, result)
        self.assertTrue(result["source_dirty"])
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertTrue(manifest["source_dirty"])

    def test_skip_worktree_marks_ordinary_build_dirty(self) -> None:
        self.repository.git_tracked = "S README.md\n"
        code, result = self._invoke()
        self.assertEqual(0, code, result)
        self.assertTrue(result["source_dirty"])
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertTrue(manifest["source_dirty"])

    def test_require_clean_accepts_clean_tree(self) -> None:
        code, result = self._invoke("--require-clean")
        self.assertEqual(0, code, result)
        self.assertFalse(result["source_dirty"])

    def test_require_clean_rejects_dirty_tree_before_building(self) -> None:
        self.repository.git_status = "?? untracked.txt\n"
        code, result = self._invoke("--require-clean")
        self.assertEqual(1, code)
        self.assertFalse(result["ok"])
        self.assertEqual("dirty_worktree", result["code"])
        self.assertFalse(self.output.exists())
        self.assertEqual([], self.repository.build_commands)

    def test_require_clean_rejects_assume_unchanged_entries(self) -> None:
        self.repository.git_tracked = "h README.md\n"
        code, result = self._invoke("--require-clean")
        self.assertEqual(1, code)
        self.assertFalse(result["ok"])
        self.assertEqual("dirty_worktree", result["code"])
        self.assertFalse(self.output.exists())
        self.assertEqual([], self.repository.build_commands)

    def test_require_clean_rejects_skip_worktree_entries(self) -> None:
        self.repository.git_tracked = "S README.md\n"
        code, result = self._invoke("--require-clean")
        self.assertEqual(1, code)
        self.assertFalse(result["ok"])
        self.assertEqual("dirty_worktree", result["code"])
        self.assertFalse(self.output.exists())
        self.assertEqual([], self.repository.build_commands)

    def test_windows_goos_uses_exe_suffix_on_non_windows_host(self) -> None:
        self.repository.system = "Linux"
        self.repository.platform_name = "Linux-Test"
        self.repository.go_env_values["GOOS"] = "windows"
        code, result = self._invoke()
        self.assertEqual(0, code, result)
        manifest = json.loads((self.output / package.MANIFEST_NAME).read_text(encoding="utf-8"))
        self.assertEqual("Linux-Test", manifest["platform"])
        self.assertEqual("windows", manifest["go_env"]["GOOS"])
        self.assertEqual(".exe", manifest["binary_suffix"])
        self.assertEqual(
            ["bin/qaqd.exe", "bin/qaq-worker.exe", "bin/qaq-index.exe", "bin/qaqctl.exe"],
            manifest["binaries"],
        )
        self.assertTrue(package.verify_package(self.output)["ok"])

    def test_go_version_requires_exact_match(self) -> None:
        self.repository.go_version = "go version go1.26.110 test/os"
        code, result = self._invoke()
        self.assertEqual(1, code)
        self.assertFalse(result["ok"])
        self.assertEqual("unsupported_go_version", result["code"])
        self.assertFalse(self.output.exists())
        self.assertEqual([], self.repository.build_commands)

    def test_invalid_source_date_epoch_is_rejected(self) -> None:
        cases = (
            ("empty", ""),
            ("negative", "-1"),
            ("fractional", "1.5"),
            ("text", "not-a-number"),
            ("out_of_range", "253402300800"),
            ("too_many_digits", "9" * 5000),
        )
        for label, invalid in cases:
            with self.subTest(case=label):
                code, result = self._invoke(epoch=invalid)
                self.assertEqual(1, code)
                self.assertEqual("invalid_source_date_epoch", result["code"])
                self.assertFalse(self.output.exists())
                self.assertEqual([], self.repository.build_commands)

    def test_nonempty_output_directory_is_rejected(self) -> None:
        self.output.mkdir()
        (self.output / "existing.txt").write_text("keep", encoding="utf-8")
        code, result = self._invoke()
        self.assertEqual(1, code)
        self.assertEqual("output_not_empty", result["code"])
        self.assertEqual("keep", (self.output / "existing.txt").read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
