from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from scripts.validate_peachtree_recursive_learning import main, validate_record


FIXTURE_DIR = Path("tests/fixtures/peachtree-recursive-learning")
INVALID_DIR = FIXTURE_DIR / "invalid"

VALID_FIXTURES = (
    "governance-proposal-cycle.json",
    "allowed-dry-run.json",
    "blocked-proposal.json",
    "dataset-retain.json",
    "dataset-hash-only.json",
)

INVALID_EXPECTATIONS = {
    "missing-fields.json": "missing required fields",
    "bad-schema-version.json": "schema_version must be peachtree.recursive_learning.v1",
    "invalid-sha-format.json": "artifact_sha256 must start with sha256:",
    "empty-validation-commands.json": "validation_commands must be a non-empty list",
    "sandbox-not-required.json": "sandbox_required must be true",
    "invalid-policy-decision.json": "policy_decision is not allowed",
    "invalid-dataset-action.json": "dataset_candidate.dataset_action is not allowed",
}


def _base_record() -> dict:
    return {
        "schema_version": "peachtree.recursive_learning.v1",
        "cycle_id": "cycle-001",
        "artifact_type": "governance_proposal",
        "artifact_path": "examples/proposals/emergency-pause.json",
        "artifact_sha256": "sha256:abc",
        "validation_commands": ["make validate"],
        "sandbox_required": True,
        "policy_decision": "human_review_required",
        "findings": [],
        "dataset_candidate": {
            "dataset_action": "human_review",
            "notes": "reviewed locally",
        },
        "self_improvement": {
            "recommendation": "review",
            "next_cycle_seed_candidate": True,
            "requires_human_approval": True,
        },
    }


class PeachtreeRecursiveLearningValidatorTests(unittest.TestCase):
    def test_fixture_record_is_valid(self) -> None:
        fixture = FIXTURE_DIR / "governance-proposal-cycle.json"
        errors = validate_record(fixture)
        self.assertEqual(errors, [])

    def test_valid_edge_case_fixtures_are_accepted(self) -> None:
        for name in VALID_FIXTURES:
            fixture = FIXTURE_DIR / name
            with self.subTest(fixture=name):
                self.assertTrue(fixture.is_file(), f"missing valid fixture: {name}")
                self.assertEqual(validate_record(fixture), [])

    def test_valid_fixtures_cover_policy_and_dataset_variants(self) -> None:
        decisions = set()
        actions = set()
        for name in VALID_FIXTURES:
            record = json.loads((FIXTURE_DIR / name).read_text(encoding="utf-8"))
            decisions.add(record["policy_decision"])
            actions.add(record["dataset_candidate"]["dataset_action"])
        self.assertIn("allow_dry_run", decisions)
        self.assertIn("blocked", decisions)
        self.assertIn("retain", actions)
        self.assertIn("hash_only", actions)

    def test_invalid_fixtures_are_rejected(self) -> None:
        fixtures = sorted(INVALID_DIR.glob("*.json"))
        self.assertGreaterEqual(len(fixtures), 4)
        self.assertEqual({path.name for path in fixtures}, set(INVALID_EXPECTATIONS))
        for fixture in fixtures:
            with self.subTest(fixture=fixture.name):
                errors = validate_record(fixture)
                self.assertTrue(errors, f"{fixture.name} should have validation errors")
                joined = "\n".join(errors)
                self.assertIn(INVALID_EXPECTATIONS[fixture.name], joined)

    def test_secret_marker_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            record_path = Path(tmp) / "record.json"
            record = _base_record()
            record["dataset_candidate"]["notes"] = "contains token=should-not-be-here"
            record_path.write_text(json.dumps(record), encoding="utf-8")
            errors = validate_record(record_path)

        self.assertTrue(errors)
        self.assertIn("blocked secret/token marker", errors[0])

    def test_secret_detection_ignores_field_names_and_descriptions(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            record_path = Path(tmp) / "record.json"
            record = _base_record()
            record["dataset_candidate"]["token_count"] = 12
            record["dataset_candidate"]["notes"] = "authorization flow reviewed by maintainer"
            record_path.write_text(json.dumps(record), encoding="utf-8")
            errors = validate_record(record_path)

        self.assertEqual(errors, [])

    def test_authorization_header_marker_is_rejected(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            record_path = Path(tmp) / "record.json"
            record = _base_record()
            record["findings"] = [{"summary": "Authorization: Bearer example"}]
            record_path.write_text(json.dumps(record), encoding="utf-8")
            errors = validate_record(record_path)

        self.assertTrue(any("blocked secret/token marker" in error for error in errors))

    def test_directory_main_reports_success(self) -> None:
        exit_code = main([str(FIXTURE_DIR)])
        self.assertEqual(exit_code, 0)

    def test_directory_main_does_not_scan_invalid_subdirectory(self) -> None:
        self.assertTrue(INVALID_DIR.is_dir())
        self.assertEqual(main([str(FIXTURE_DIR)]), 0)
        self.assertEqual(main([str(INVALID_DIR)]), 1)


if __name__ == "__main__":
    unittest.main()
