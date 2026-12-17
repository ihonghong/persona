#!/usr/bin/env python3
"""Discovery bridge for the Apple shell-boundary guard.

The guard and its positive/negative suite live beside the Apple sources at
``apple/verify/shell_boundaries.py`` (mirroring ``harmony/scripts``). This bridge
keeps one authoritative assertion set and pulls it into the shared Python
scripts discovery (``scripts/ci/python-tests.py`` -> ``scripts/ci/scripts.sh``),
the same pattern ``test_apple_rename.py`` uses for ``apple/PersonaTests``.
The suite is pure Python and can also be run directly as
``python3 apple/verify/test_shell_boundaries.py``. It is intentionally not
invoked from ``scripts/ci/apple.sh``: ``test_apple_ci.py`` pins that script to
a fixed historical baseline, so this bridge is the supported CI entry point.
"""
import importlib.util
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
_SUITE = ROOT / "apple" / "verify" / "test_shell_boundaries.py"


def load_tests(loader, tests, pattern):
    spec = importlib.util.spec_from_file_location("apple_verify_shell_boundaries_suite", _SUITE)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    tests.addTests(loader.loadTestsFromModule(module))
    return tests


if __name__ == "__main__":
    unittest.main()
