#!/usr/bin/env python3
"""Flag Launch Control CSV files that still contain known template addresses.

Template CSVs may include leading ``#`` warning comments. Those lines are ignored
so the checker can inspect the sample rows underneath.
"""
from __future__ import annotations

import csv
import sys
from pathlib import Path

KNOWN_TEST_ADDRESSES = {
    "0x1111111111111111111111111111111111111111",
    "0x2222222222222222222222222222222222222222",
    "0x3333333333333333333333333333333333333333",
    "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
    "0xcccccccccccccccccccccccccccccccccccccccc",
}

ADDRESS_COLUMNS = ("wallet_address", "beneficiary_address")


def _data_lines(path: Path) -> list[str]:
    lines = path.read_text(encoding="utf-8").splitlines()
    return [line for line in lines if line.strip() and not line.lstrip().startswith("#")]


def validate_csv_not_using_test_data(csv_path: Path) -> list[str]:
    """Return warnings when a CSV still contains known template addresses."""
    warnings: list[str] = []
    reader = csv.DictReader(_data_lines(csv_path))
    for index, row in enumerate(reader, start=1):
        for column in ADDRESS_COLUMNS:
            value = (row.get(column) or "").strip().lower()
            if value in KNOWN_TEST_ADDRESSES:
                warnings.append(
                    f"{csv_path}: row {index} column {column} uses template address {value}"
                )
    return warnings


def main(argv: list[str]) -> int:
    if not argv:
        print("usage: check_launch_control_sample_addresses.py <csv> [...]")
        return 2
    warnings: list[str] = []
    for arg in argv:
        warnings.extend(validate_csv_not_using_test_data(Path(arg)))
    if warnings:
        print("Launch Control CSV sample-address check found template addresses:")
        for warning in warnings:
            print(f"- {warning}")
        return 1
    print(f"Checked {len(argv)} CSV file(s); no known template addresses found.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
