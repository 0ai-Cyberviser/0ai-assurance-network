"""CLI and config-loader error handling tests.

Missing files, malformed JSON, and config files whose top level is not a JSON
object must produce a concise stderr message and exit code 1 instead of an
unhandled traceback.
"""

from __future__ import annotations

import io
import os
import shutil
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO_ROOT / "src"))

from assurancectl.cli import main
from assurancectl.config import ValidationError, load_config


def run_cli(*args: str) -> tuple[int, str, str]:
    out, err = io.StringIO(), io.StringIO()
    with redirect_stdout(out), redirect_stderr(err):
        code = main(list(args))
    return code, out.getvalue(), err.getvalue()


class CLIErrorHandlingTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="oan-cli-"))
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def copy_config(self) -> Path:
        root = self.tmp / "root"
        shutil.copytree(REPO_ROOT / "config", root / "config")
        return root

    def assert_clean_failure(self, code: int, err: str) -> None:
        self.assertEqual(code, 1)
        self.assertNotIn("Traceback", err)
        self.assertTrue(err.strip(), "expected an error message on stderr")

    def test_validate_still_succeeds(self) -> None:
        code, out, _ = run_cli("validate")
        self.assertEqual(code, 0)
        self.assertIn("OK", out)

    def test_missing_root_reports_config_not_found(self) -> None:
        code, _, err = run_cli("--root", str(self.tmp / "missing"), "validate")
        self.assert_clean_failure(code, err)
        self.assertIn("config validation failed", err)
        self.assertIn("not found", err)

    def test_malformed_config_json_reports_location(self) -> None:
        root = self.copy_config()
        (root / "config" / "identity" / "bootstrap.json").write_text("{bad", encoding="utf-8")
        code, _, err = run_cli("--root", str(root), "validate")
        self.assert_clean_failure(code, err)
        self.assertIn("not valid JSON", err)
        self.assertIn("bootstrap.json", err)

    def test_non_object_config_json_is_rejected(self) -> None:
        root = self.copy_config()
        (root / "config" / "network-topology.json").write_text("[]", encoding="utf-8")
        code, _, err = run_cli("--root", str(root), "validate")
        self.assert_clean_failure(code, err)
        self.assertIn("must contain a JSON object", err)
        self.assertIn("list", err)

    def test_missing_proposal_file(self) -> None:
        code, _, err = run_cli("governance-sim", "--proposal", str(self.tmp / "nope.json"))
        self.assert_clean_failure(code, err)
        self.assertIn("No such file", err)
        self.assertIn("nope.json", err)

    def test_malformed_proposal_json(self) -> None:
        bad = self.tmp / "bad.json"
        bad.write_text("{bad", encoding="utf-8")
        code, _, err = run_cli("governance-sim", "--proposal", str(bad))
        self.assert_clean_failure(code, err)
        self.assertIn("invalid JSON", err)

    def test_proposal_path_is_directory(self) -> None:
        code, _, err = run_cli("governance-sim", "--proposal", str(self.tmp))
        self.assert_clean_failure(code, err)

    def test_missing_registry_for_queue(self) -> None:
        code, _, err = run_cli("governance-queue", "--registry", str(self.tmp / "missing.json"))
        self.assert_clean_failure(code, err)

    def test_missing_status_for_replay(self) -> None:
        code, _, err = run_cli("governance-replay", "--status", str(self.tmp / "missing.json"))
        self.assert_clean_failure(code, err)

    def test_non_utf8_proposal(self) -> None:
        bad = self.tmp / "latin1.json"
        bad.write_bytes(b'{"title": "\xff\xfe"}')
        code, _, err = run_cli("governance-sim", "--proposal", str(bad))
        self.assert_clean_failure(code, err)
        self.assertIn("UTF-8", err)

    def test_valid_proposal_still_runs(self) -> None:
        proposal = REPO_ROOT / "examples" / "proposals" / "treasury-grant.json"
        code, out, err = run_cli("governance-sim", "--proposal", str(proposal), "--json")
        self.assertIn(code, (0, 2))
        self.assertEqual(err, "")
        self.assertTrue(out.strip())


class LoadConfigErrorTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="oan-cfg-"))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        shutil.copytree(REPO_ROOT / "config", self.tmp / "config")

    def test_load_config_default_root(self) -> None:
        config = load_config()
        self.assertIsInstance(config.topology, dict)

    def test_scalar_config_raises_validation_error(self) -> None:
        (self.tmp / "config" / "policy" / "release-guards.json").write_text("42", encoding="utf-8")
        with self.assertRaises(ValidationError) as ctx:
            load_config(self.tmp)
        self.assertIn("int", str(ctx.exception))

    def test_missing_config_raises_validation_error(self) -> None:
        os.remove(self.tmp / "config" / "modules" / "milestone-1.json")
        with self.assertRaises(ValidationError):
            load_config(self.tmp)


if __name__ == "__main__":
    unittest.main()
