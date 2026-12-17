"""Unit tests for release-gate command planning and cleanliness checks."""

from __future__ import annotations

import os
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

try:
    from scripts import release_gate
except ModuleNotFoundError:  # Allow running this file directly as well.
    import release_gate  # type: ignore[no-redef]


def gate_args(**overrides: object) -> SimpleNamespace:
    values: dict[str, object] = {
        "version": "test",
        "output": None,
        "require_clean": False,
    }
    values.update(overrides)
    return SimpleNamespace(**values)


class BashCommandTests(unittest.TestCase):
    def test_posix_bash_commands_do_not_use_a_login_shell(self) -> None:
        with mock.patch.object(release_gate, "IS_WINDOWS", False):
            self.assertEqual(
                ["bash", "scripts/smoke.sh"],
                release_gate.gate_command("smoke"),
            )
            self.assertEqual(
                ["bash", "scripts/migration-drill.sh"],
                release_gate.gate_command("migration-drill"),
            )

    def test_windows_bash_commands_use_git_bash_login_shell(self) -> None:
        bash_exe = r"C:\Program Files\Git\bin\bash.exe"
        with (
            mock.patch.object(release_gate, "IS_WINDOWS", True),
            mock.patch.object(release_gate.shutil, "which", return_value=bash_exe),
        ):
            self.assertEqual(
                [bash_exe, "-lc", "bash scripts/smoke.sh"],
                release_gate.gate_command("smoke"),
            )

    def test_windows_package_smoke_uses_the_same_login_shell_helper(self) -> None:
        bash_exe = r"C:\Program Files\Git\bin\bash.exe"
        package_path = Path("D:/QAQ Delivery/package")
        with (
            mock.patch.object(release_gate, "IS_WINDOWS", True),
            mock.patch.object(release_gate.shutil, "which", return_value=bash_exe),
        ):
            self.assertEqual(
                [bash_exe, "-lc", "bash 'D:/QAQ Delivery/package/scripts/smoke.sh'"],
                release_gate.package_smoke_command(package_path),
            )
            self.assertEqual(
                release_gate.bash_command(package_path / "scripts" / "smoke.sh"),
                release_gate.package_smoke_command(package_path),
            )


class SourceDateEpochTests(unittest.TestCase):
    def test_invalid_source_date_epoch_is_rejected(self) -> None:
        gate = release_gate.ReleaseGate(gate_args())
        invalid_values = ("", "-1", "1.5", "not-a-number", "9" * 5000)
        for value in invalid_values:
            with self.subTest(value=value[:32]):
                with mock.patch.dict(os.environ, {"SOURCE_DATE_EPOCH": value}):
                    with self.assertRaises(release_gate.GateFailure):
                        gate.resolve_package_path()

    def test_valid_source_date_epoch_controls_default_output_name(self) -> None:
        gate = release_gate.ReleaseGate(gate_args(version="v1"))
        with mock.patch.dict(os.environ, {"SOURCE_DATE_EPOCH": "1700000000"}):
            self.assertEqual(
                "qaq-delivery-v1-20231114T221320Z",
                gate.resolve_package_path().name,
            )


class RequireCleanTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.package_path = Path(temporary.name) / "package"

    def _execute_with_outputs(
        self, outputs: dict[str, str]
    ) -> tuple[release_gate.ReleaseGate, list[str]]:
        gate = release_gate.ReleaseGate(gate_args(require_clean=True))
        calls: list[str] = []

        def fake_run(name: str, argv: object, **kwargs: object) -> str:
            calls.append(name)
            return outputs[name]

        with (
            mock.patch.object(gate, "prepare_evidence"),
            mock.patch.object(gate, "resolve_package_path", return_value=self.package_path),
            mock.patch.object(gate, "run_command", side_effect=fake_run),
        ):
            with self.assertRaises(release_gate.GateFailure):
                gate.execute()
        return gate, calls

    def test_dirty_status_fails_before_tree_ls_files_or_any_gate(self) -> None:
        gate, calls = self._execute_with_outputs(
            {
                "git-commit": "a" * 40,
                "git-status": " M README.md\n",
            }
        )
        self.assertEqual(["git-commit", "git-status"], calls)
        self.assertTrue(gate.report["git_dirty"])

    def test_assume_unchanged_entry_fails_after_ls_files(self) -> None:
        gate, calls = self._execute_with_outputs(
            {
                "git-commit": "a" * 40,
                "git-status": "",
                "git-tree": "b" * 40,
                "git-ls-files": "h README.md\n",
            }
        )
        self.assertEqual(
            ["git-commit", "git-status", "git-tree", "git-ls-files"],
            calls,
        )
        self.assertTrue(gate.report["git_dirty"])
        self.assertTrue(gate.report["git_assume_unchanged"])
        self.assertFalse(gate.report["git_skip_worktree"])

    def test_skip_worktree_entry_fails_after_ls_files(self) -> None:
        gate, calls = self._execute_with_outputs(
            {
                "git-commit": "a" * 40,
                "git-status": "",
                "git-tree": "b" * 40,
                "git-ls-files": "S README.md\n",
            }
        )
        self.assertEqual(
            ["git-commit", "git-status", "git-tree", "git-ls-files"],
            calls,
        )
        self.assertTrue(gate.report["git_dirty"])
        self.assertFalse(gate.report["git_assume_unchanged"])
        self.assertTrue(gate.report["git_skip_worktree"])

    def test_index_flag_helpers_distinguish_assume_unchanged_and_skip_worktree(self) -> None:
        self.assertFalse(release_gate.has_assume_unchanged("H README.md\nS scripts/x\n"))
        self.assertTrue(release_gate.has_assume_unchanged("h README.md\n"))
        self.assertTrue(release_gate.has_assume_unchanged("s scripts/x\n"))
        self.assertFalse(release_gate.has_skip_worktree("H README.md\nh scripts/x\n"))
        self.assertTrue(release_gate.has_skip_worktree("S README.md\n"))


class CommandPlanTests(unittest.TestCase):
    def test_package_smoke_follows_package_verify_and_has_evidence(self) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            gate = release_gate.ReleaseGate(gate_args(require_clean=True))
            gate.package_path = Path(temporary) / "package"
            plan = gate.command_plan()
            names = [name for name, _, _ in plan]

            self.assertGreater(names.index("package-smoke"), names.index("package-verify"))
            self.assertEqual("package-smoke", names[-1])
            self.assertEqual(
                release_gate.EVIDENCE_DIR / "package-smoke.log",
                plan[-1][2],
            )
            self.assertTrue(
                any(
                    gate.package_smoke_copy_path().as_posix() in part
                    for part in plan[-1][1]
                )
            )
            build_argv = plan[names.index("package-build")][1]
            self.assertIn("--require-clean", build_argv)

    def test_cleanliness_commands_and_package_tests_are_in_the_plan(self) -> None:
        with tempfile.TemporaryDirectory() as temporary:
            gate = release_gate.ReleaseGate(gate_args())
            gate.package_path = Path(temporary) / "package"
            commands = {name: argv for name, argv, _ in gate.command_plan()}

            self.assertEqual(
                ["git", "status", "--porcelain", "--untracked-files=all"],
                commands["git-status"],
            )
            self.assertEqual(
                ["git", "rev-parse", "HEAD^{tree}"],
                commands["git-tree"],
            )
            self.assertEqual(["git", "ls-files", "-v"], commands["git-ls-files"])
            self.assertEqual(
                [
                    release_gate.sys.executable,
                    "-m",
                    "unittest",
                    "scripts/test_release_gate.py",
                    "delivery/scripts/test_package.py",
                ],
                commands["package-test"],
            )


class PackageSmokeIsolationTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.var_dir = self.root / "var"
        self.evidence_dir = self.var_dir / "release-evidence"
        self.package_path = self.root / "dist" / "package"
        (self.package_path / "scripts").mkdir(parents=True)
        (self.package_path / "scripts" / "smoke.sh").write_text(
            "#!/usr/bin/env bash\n",
            encoding="utf-8",
        )
        (self.package_path / "MANIFEST.json").write_text("{}\n", encoding="utf-8")
        (self.package_path / "README.md").write_text("original\n", encoding="utf-8")
        self.original_snapshot = self._snapshot(self.package_path)
        self.gate = release_gate.ReleaseGate(gate_args())
        self.gate.package_path = self.package_path

    def _snapshot(self, root: Path) -> dict[str, bytes]:
        return {
            path.relative_to(root).as_posix(): path.read_bytes()
            for path in root.rglob("*")
            if path.is_file()
        }

    def _smoke_entry(self) -> tuple[str, list[str], Path | None]:
        plan = self.gate.command_plan()
        return next(entry for entry in plan if entry[0] == "package-smoke")

    def test_smoke_copy_pollution_does_not_touch_original_package(self) -> None:
        seen: dict[str, Path] = {}

        def fake_run(name: str, argv: object, **kwargs: object) -> str:
            self.assertEqual("package-smoke", name)
            script = Path(argv[1])  # type: ignore[index]
            copy_root = script.parents[1]
            seen["copy_root"] = copy_root
            (copy_root / "var").mkdir()
            (copy_root / "var" / "qaq.db").write_bytes(b"smoke-db")
            (copy_root / "logs").mkdir()
            (copy_root / "logs" / "qaqd.log").write_text("smoke-log", encoding="utf-8")
            (copy_root / "README.md").write_text("mutated by smoke\n", encoding="utf-8")
            return "delivery smoke passed\n"

        with (
            mock.patch.object(release_gate, "VAR_DIR", self.var_dir),
            mock.patch.object(release_gate, "EVIDENCE_DIR", self.evidence_dir),
            mock.patch.object(release_gate, "IS_WINDOWS", False),
        ):
            _, argv, evidence_path = self._smoke_entry()
            with mock.patch.object(self.gate, "run_command", side_effect=fake_run):
                self.gate.run_package_smoke(evidence_path)

        expected_copy = self.var_dir / "package-smoke-run" / self.package_path.name
        self.assertEqual(expected_copy, seen["copy_root"])
        self.assertNotEqual(self.package_path, seen["copy_root"])
        self.assertEqual(self.original_snapshot, self._snapshot(self.package_path))
        self.assertFalse((self.var_dir / "package-smoke-run").exists())

    def test_smoke_copy_is_cleaned_when_smoke_fails(self) -> None:
        def fake_run(name: str, argv: object, **kwargs: object) -> str:
            script = Path(argv[1])  # type: ignore[index]
            copy_root = script.parents[1]
            (copy_root / "var").mkdir()
            (copy_root / "var" / "qaq.db").write_bytes(b"partial-db")
            raise release_gate.GateFailure("smoke failed")

        with (
            mock.patch.object(release_gate, "VAR_DIR", self.var_dir),
            mock.patch.object(release_gate, "EVIDENCE_DIR", self.evidence_dir),
            mock.patch.object(release_gate, "IS_WINDOWS", False),
        ):
            _, _, evidence_path = self._smoke_entry()
            with mock.patch.object(self.gate, "run_command", side_effect=fake_run):
                with self.assertRaisesRegex(release_gate.GateFailure, "smoke failed"):
                    self.gate.run_package_smoke(evidence_path)

        self.assertEqual(self.original_snapshot, self._snapshot(self.package_path))
        self.assertFalse((self.var_dir / "package-smoke-run").exists())


if __name__ == "__main__":
    unittest.main()
