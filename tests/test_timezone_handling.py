from __future__ import annotations

import unittest
from datetime import datetime, timedelta, timezone

from assurancectl.config import ValidationError, _parse_utc_timestamp
from assurancectl.inference import _parse_timestamp
from assurancectl.model_registry import ModelRegistry


class _HealthyModel:
    def infer(self, config, proposal):
        return {}

    def get_metadata(self):
        return None

    def health_check(self) -> bool:
        return True


class TimezoneHandlingTests(unittest.TestCase):
    def test_parse_timestamp_returns_aware_datetime(self) -> None:
        result = _parse_utc_timestamp("2026-04-25T12:00:00Z", "reference_time")
        self.assertIsNotNone(result.tzinfo)
        self.assertEqual(result.utcoffset(), timedelta(0))
        self.assertEqual(result, datetime(2026, 4, 25, 12, 0, tzinfo=timezone.utc))

    def test_parse_timestamp_naive_becomes_aware_utc(self) -> None:
        result = _parse_utc_timestamp("2026-04-25T12:00:00", "reference_time")
        self.assertIsNotNone(result.tzinfo)
        self.assertEqual(result.utcoffset(), timedelta(0))
        self.assertEqual(result.hour, 12)
        self.assertEqual(result, datetime(2026, 4, 25, 12, 0, tzinfo=timezone.utc))

    def test_parse_timestamp_converts_offset_to_utc(self) -> None:
        result = _parse_utc_timestamp("2026-04-25T05:00:00-07:00", "reference_time")
        self.assertEqual(result, datetime(2026, 4, 25, 12, 0, tzinfo=timezone.utc))
        self.assertEqual(result.utcoffset(), timedelta(0))

    def test_parse_timestamp_rejects_invalid_value(self) -> None:
        with self.assertRaises(ValidationError):
            _parse_utc_timestamp("not-a-timestamp", "reference_time")

    def test_model_registry_now_returns_aware_datetime(self) -> None:
        registry = ModelRegistry()
        registry.register_model("healthy", _HealthyModel())
        result = registry.health_status["healthy"].last_check
        self.assertIsNotNone(result.tzinfo)
        self.assertEqual(result.utcoffset(), timedelta(0))

    def test_model_registry_health_check_records_aware_utc(self) -> None:
        registry = ModelRegistry()
        registry.register_model("healthy", _HealthyModel())
        self.assertTrue(registry.check_model_health("healthy"))
        status = registry.health_status["healthy"]
        self.assertIsNotNone(status.last_check.tzinfo)
        self.assertEqual(status.last_check.utcoffset(), timedelta(0))
        self.assertIsNotNone(status.last_success)
        self.assertEqual(status.last_success.utcoffset(), timedelta(0))

    def test_iso_format_includes_timezone(self) -> None:
        dt = _parse_utc_timestamp("2026-04-25T12:00:00Z", "reference_time")
        iso_str = dt.isoformat()
        self.assertTrue(iso_str.endswith("+00:00") or iso_str.endswith("Z"))

    def test_inference_naive_timestamp_is_interpreted_as_utc(self) -> None:
        result = _parse_timestamp("2026-04-25T12:00:00")
        self.assertIsNotNone(result)
        self.assertEqual(result, datetime(2026, 4, 25, 12, 0, tzinfo=timezone.utc))
        self.assertEqual(result.utcoffset(), timedelta(0))

    def test_inference_zulu_timestamp_stays_utc(self) -> None:
        result = _parse_timestamp("2026-04-25T12:00:00Z")
        self.assertEqual(result, datetime(2026, 4, 25, 12, 0, tzinfo=timezone.utc))


if __name__ == "__main__":
    unittest.main()
