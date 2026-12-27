from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from scripts.check_launch_control_sample_addresses import (
    main,
    validate_csv_not_using_test_data,
)


TEMPLATES = Path("docs/launch-control/templates")


class LaunchControlSampleAddressTests(unittest.TestCase):
    def test_template_allowlist_flags_known_sample_addresses(self) -> None:
        warnings = validate_csv_not_using_test_data(TEMPLATES / "allowlist.csv")
        self.assertTrue(warnings)
        self.assertTrue(any("0x1111111111111111111111111111111111111111" in item for item in warnings))

    def test_template_vesting_flags_known_sample_addresses(self) -> None:
        warnings = validate_csv_not_using_test_data(TEMPLATES / "vesting_beneficiaries.csv")
        self.assertTrue(warnings)

    def test_replaced_addresses_are_not_flagged(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "allowlist.csv"
            path.write_text(
                "# WARNING: Replace all sample addresses before production use\n"
                "wallet_address,max_mint,tier,notes\n"
                "0x1234567890abcdef1234567890abcdef12345678,2,gold,partner\n",
                encoding="utf-8",
            )
            self.assertEqual(validate_csv_not_using_test_data(path), [])
            self.assertEqual(main([str(path)]), 0)

    def test_main_returns_nonzero_for_template_addresses(self) -> None:
        self.assertEqual(main([str(TEMPLATES / "allowlist.csv")]), 1)


if __name__ == "__main__":
    unittest.main()
