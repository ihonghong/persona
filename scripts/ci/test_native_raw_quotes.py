"""Regression tests for Kotlin raw strings that end on a literal quote (#34162 PR 5A, Refs #28869).

A Kotlin raw string is delimited by `\"\"\"`. When its content ends with a quote, the content quote and the
closing delimiter join into a run of four quotes, e.g. `\"\"\"a\"\"\"\"` or
`Regex(\"\"\"(\\w+)=\"([^\"]*)\"\"\"\")`. The old lexer closed on the first three quotes and treated the last
quote as a new string opener, which raised `unterminated literal` on the production files below (and only
recovered by cascading in a few test fixtures). `literal_end` now consumes the whole quote run and closes on
its last three quotes.
"""
from pathlib import Path
import subprocess
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import discovery, native_host_guard as guard  # noqa: E402


ROOT = Path(__file__).resolve().parents[2]

# The five production Kotlin files the Phase 5 audit found failing the native guard (#34162).
QUAD_FILES = {
    "android/feature/chat/src/main/kotlin/persona/feature/chat/CompactResend.kt":
        r'Regex("""(\w+)="([^"]*)"""")',
    "android/core/hub/src/main/kotlin/persona/core/hub/HttpArtifactsApi.kt":
        r'Regex("""filename="([^"]+)""""',
    "android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantData.kt":
        r'Regex("""\bkind="forward"""")',
    "android/build-logic/convention/src/main/kotlin/persona/buildlogic/FixtureReferences.kt":
        r'Regex("""FixtureReader\.read\(\s*"($NAME)"""")',
    "android/build-logic/convention/src/main/kotlin/persona/buildlogic/NativeHost.kt":
        r'Regex("""(?m)^channel\s*=\s*"([^"]+)"""")',
}

LANG = {".kt": "kt", ".kts": "kt", ".swift": "swift", ".ets": "ets", ".ts": "ts", ".loom": "loom"}

# The two test fixtures that already parsed before the fix only because the stray quote cascaded into a later
# string. They are the complete set of previously-parseable files whose words the repair corrects.
CASCADE_FIXTURES = {
    "android/core/hub/src/test/kotlin/persona/core/hub/RecordingSyncHttpTest.kt",
    "android/core/navigation/src/test/kotlin/persona/core/navigation/HubLinksTest.kt",
}

REAL_LITERAL_END = guard.literal_end


def legacy_literal_end(text, match, language):
    """The pre-PR-5A close: end on the first triple quote, leaving any following quote to the next scan."""
    quote = match["quote"].lstrip("#")
    raw = match["quote"].removesuffix(quote)
    pattern, interpolation = guard.literal_pattern(quote, raw, language)
    offset = match.end()
    while marker := pattern.search(text, offset):
        if marker[0] == quote + raw:
            return marker.end()
        offset = marker.end()
        if marker[0] == interpolation and (language in ("swift", "loom", "kt") or quote == "`"):
            _, offset = guard.scan(text, language, offset, interpolated=True)
    raise ValueError("unterminated literal")


def parse_words(text, language):
    return guard.Source(text, language).words


class KotlinQuadQuote(unittest.TestCase):
    def test_minimal_four_quote_endings(self):
        cases = {
            '"""a""""': ['"""a""""'],
            r'Regex("""(\w+)="([^"]*)"""")': ["Regex", "(", r'"""(\w+)="([^"]*)""""', ")"],
            # A longer run (two content quotes plus the closing triple) is one literal.
            '"""a"""""': ['"""a"""""'],
        }
        for source, expected in cases.items():
            with self.subTest(source=source):
                self.assertEqual(parse_words(source, "kt"), expected)

    def test_quad_close_does_not_swallow_following_code(self):
        self.assertEqual(parse_words('"""a"""" + "b"', "kt"), ['"""a""""', "+", '"b"'])
        self.assertEqual(parse_words('f("""a""")', "kt"), ["f", "(", '"""a"""', ")"])
        self.assertEqual(parse_words('"""a""" + "b"', "kt"), ['"""a"""', "+", '"b"'])

    def test_five_real_production_files_parse(self):
        for path, anchor in QUAD_FILES.items():
            with self.subTest(path=path):
                text = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(anchor, text, f"{path}: expected the four-quote anchor")
                source = guard.Source(text, "kt")  # raises if the lexer cannot parse the file
                self.assertTrue(any(word.startswith('"""') and word.endswith('""""') for word in source.words),
                                f"{path}: the four-quote raw literal was not kept as one token")
                # The full governance snapshot path must also accept the file unchanged.
                self.assertEqual(guard.compare({path: text}, {path: text}), [])

    def test_cascade_fixtures_are_repaired_to_one_literal(self):
        path = "android/core/hub/src/test/kotlin/persona/core/hub/RecordingSyncHttpTest.kt"
        text = (ROOT / path).read_text(encoding="utf-8")
        words = parse_words(text, "kt")
        self.assertIn('""""kind":"meeting""""', words)
        self.assertIn('""""transcription":"hub""""', words)
        path = "android/core/navigation/src/test/kotlin/persona/core/navigation/HubLinksTest.kt"
        words = parse_words((ROOT / path).read_text(encoding="utf-8"), "kt")
        self.assertTrue(any(word.startswith('"""android:scheme=') and word.endswith('""""') for word in words))

    def test_plain_triple_interpolation_and_kdoc_are_unchanged(self):
        # Ordinary triple-quoted strings stay a single opaque token.
        self.assertEqual(parse_words('"""abc"""', "kt"), ['"""abc"""'])
        self.assertEqual(parse_words('"""x${y}z"""', "kt"), ['"""x${y}z"""'])
        self.assertEqual(parse_words('"""a ${foo("x")} b"""', "kt"), ['"""a ${foo("x")} b"""'])
        # Triple quotes inside KDoc / block comments are comment content, never string delimiters.
        self.assertEqual(parse_words('/** KDoc with """ quotes */ val x = 1', "kt"), ["val", "x", "=", "1"])
        # Kotlin block comments nest, so this balanced nested comment is skipped as a whole.
        self.assertEqual(parse_words("/* a /* b */ */ val y = 2", "kt"), ["val", "y", "=", "2"])
        # Escaped quotes and ordinary strings are untouched.
        self.assertEqual(parse_words('val s = "a\\"b"', "kt"), ["val", "s", "=", '"a\\"b"'])
        # Hashed Swift raw strings use the hashed branch, which the Kotlin fix does not touch.
        self.assertEqual(parse_words('#""""#', "swift"), ['#""""#'])
        self.assertEqual(parse_words('#"x"#', "swift"), ['#"x"#'])
        self.assertEqual(parse_words('"""\nhello\n"""', "swift"), ['"""\nhello\n"""'])

    def test_whole_tree_before_after_words_zero_drift_off_quad_sites(self):
        """Compare the fixed lexer with the legacy close over every tracked native source.

        Only files containing `\"\"\"` can reach the changed branch, so the other tracked sources are not
        double-parsed. The fix must never turn a previously parsing file into a failure, and words must stay
        identical unless the file contains the four-quote construct the fix targets.
        """
        try:
            listed = subprocess.run(["git", "-C", str(ROOT), "ls-files"], check=True, capture_output=True,
                                    text=True, timeout=60).stdout.splitlines()
        except (OSError, subprocess.CalledProcessError) as error:  # pragma: no cover - non-git checkout
            self.skipTest(f"git metadata unavailable for the whole-tree drift scan: {error}")

        triple_files = []
        for rel in listed:
            language = LANG.get(Path(rel).suffix)
            if language is None:
                continue
            text = (ROOT / rel).read_text(encoding="utf-8", errors="replace")
            if '"""' in text:
                triple_files.append((rel, language, text))
        self.assertGreater(len(triple_files), 500, "the whole-tree scan did not find the expected corpus")

        regressions, drifts, production_drifts = [], [], []
        repaired = set()
        for rel, language, text in triple_files:
            try:
                new_words = parse_words(text, language)
                new_error = None
            except ValueError as error:
                new_words, new_error = None, error
            guard.literal_end = legacy_literal_end
            try:
                old_words = parse_words(text, language)
                old_error = None
            except ValueError as error:
                old_words, old_error = None, error
            finally:
                guard.literal_end = REAL_LITERAL_END

            if old_error is None and new_error is not None:
                regressions.append((rel, str(new_error)))
            if old_error is not None and new_error is None:
                repaired.add(rel)
            if old_error is None and new_error is None and old_words != new_words:
                drifts.append((rel, text))
                if discovery.production(rel):
                    production_drifts.append(rel)

        self.assertEqual(regressions, [], f"previously parsing files now fail: {regressions[:5]}")
        self.assertEqual(production_drifts, [],
                         f"production words changed outside the intended repair: {production_drifts}")
        # The complete tree-wide set of already-parseable files whose words move is the two cascade fixtures;
        # every other drift would mean the fix leaked beyond the four-quote close branch.
        self.assertEqual({rel for rel, _ in drifts}, CASCADE_FIXTURES)
        for rel, text in drifts:
            self.assertIn('""""', text)
        # Every named production target used to fail and now parses.
        self.assertTrue(set(QUAD_FILES) <= repaired,
                        f"not all target files repaired: {set(QUAD_FILES) - repaired}")


if __name__ == "__main__":
    unittest.main()
