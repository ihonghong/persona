"""Regression tests for scripts/ci/changed_ratchets.py baseline parsing.

The merge-time parser for ``internal_temp_size.txt`` must read the same rows as the
Go archguard guard: ``listLine`` (server/internal/archguard/archguard_test.go) cuts
each line at its first ``#``, so an inline comment after a size row is ignored.
Without that cut the Python parser counted the comment tokens as fields and refused
a baseline the Go guard accepts (ma-review finding on PR #34382).
"""
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "ci"))

import changed_ratchets  # noqa: E402

TEMP_SIZE = changed_ratchets.INTERNAL_TEMP_SIZE


class InternalTempSizeInlineCommentTests(unittest.TestCase):
    def test_inline_comment_after_a_row_is_stripped(self):
        text = "lark internal/modules/lark 126 51466  # frozen production cap\n"
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(text),
            {"lark": {"files": 126, "lines": 51466}})

    def test_inline_comment_is_equivalent_to_the_row_without_it(self):
        row = "voice internal/modules/voice 72 32404"
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(row + " # moved out in 2026-12\n"),
            changed_ratchets.internal_temp_size_counts(row + "\n"))

    def test_comment_attached_to_the_last_field_is_cut_at_first_hash(self):
        # Go's listLine finds the first '#' anywhere, even without surrounding spaces.
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(
                "recording internal/modules/recording 70 25369#note\n"),
            {"recording": {"files": 70, "lines": 25369}})

    def test_full_line_comments_and_blank_lines_remain_ignored(self):
        text = ("# Production size caps.\n"
                "\n"
                "  # an indented full-line comment\n"
                "lark internal/modules/lark 126 51466\n")
        self.assertEqual(
            changed_ratchets.internal_temp_size_counts(text),
            {"lark": {"files": 126, "lines": 51466}})

    def test_baseline_counts_dispatch_reads_inline_comments(self):
        data = ("lark internal/modules/lark 126 51466 # cap\n"
                "voice internal/modules/voice 72 32404\n").encode("utf-8")
        self.assertEqual(
            changed_ratchets.baseline_counts(TEMP_SIZE, data),
            {"lark": {"files": 126, "lines": 51466},
             "voice": {"files": 72, "lines": 32404}})

    def test_a_malformed_row_with_a_comment_still_raises(self):
        # Stripping the comment must not hide a genuinely short row.
        with self.assertRaises(ValueError):
            changed_ratchets.internal_temp_size_counts(
                "lark internal/modules/lark 126 # missing the line count\n")


if __name__ == "__main__":
    unittest.main()
