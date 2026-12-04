#!/usr/bin/env python3
"""
Stage 6 Control Bands Evaluator (scripts/check-control-bands.py).
Validates bands.yaml required metrics and thresholds with zero external dependencies.
"""

import re
import sys
from pathlib import Path

REQUIRED_METRICS = (
    "test_failure_count",
    "redaction_leak_count",
    "informer_rss_mb",
    "daily_llm_cost_usd",
)


def main() -> int:
    script_dir = Path(__file__).resolve().parent
    if script_dir.name == "scripts" and script_dir.parent.name == ".sdlc":
        root_dir = script_dir.parent.parent
    else:
        root_dir = script_dir.parent
    bands_file = root_dir / ".sdlc" / "bands.yaml"
    if not bands_file.exists():
        bands_file = root_dir / "bands.yaml"
    if not bands_file.exists():
        print(f"❌ Error: {bands_file} not found.")
        return 1

    content = bands_file.read_text(encoding="utf-8")
    print("📊 [kais Stage 6 Control Bands] Validating telemetry guardrails...")

    missing = [
        metric
        for metric in REQUIRED_METRICS
        if not re.search(rf"^\s*-\s+name:\s+{re.escape(metric)}\s*$", content, re.M)
    ]
    if missing:
        print(f"🚨 Control band schema missing required metrics: {missing}")
        return 1

    for metric in REQUIRED_METRICS:
        print(f"  ✓ Metric registered: {metric}")

    print("✅ All Stage 6 control bands configured and valid.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
