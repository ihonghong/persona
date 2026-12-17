"""Declared-and-referenced liveness evidence for explicit non-JSX binding anchors.

The TypeScript web-host guard credits JSX and DOM surfaces through
``web_ast.mjs``. A few managed bindings are plain handler/resolver functions
that never build a surface -- the linktray panel action runner and the
browser-extension hotkey resolver. Their slot binding is live only when the
same file declares the symbol and references it in a value position outside that
declaration.

The classification is explicit: :data:`NON_SURFACE_BINDING_ANCHORS` lists the
only ``(path, name)`` pairs allowed to use this evidence. A surface that is
merely missing must never reclassify an arbitrary owner as an anchor, so an
unlisted script owner keeps the guard's strict surface assertion.

The reference check is lexical and dependency-free (it reuses the CI lexer), so
the scripts lane can run it without TypeScript. It is intentionally strict:
comments, strings and regex words are blanked, property keys and parameter
bindings are not value references, and a declaration by itself is dead.
"""
from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import slots  # noqa: E402
from ui_governance.lexical import LEXEME, closing_tokens, tokens  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
PANEL_JS = ROOT / "server" / "internal" / "linktray" / "web" / "panel.js"
HOTKEYS_JS = ROOT / "browser-extension" / "lib" / "hotkeys.js"

# Audited adapter/handler anchors that have no JSX/DOM surface. Adding an entry
# requires the real-file evidence tests below to pass; it is not a blanket
# fallback for any owner that loses a surface.
NON_SURFACE_BINDING_ANCHORS = frozenset({
    ("server/internal/linktray/web/panel.js", "run"),
    ("browser-extension/lib/hotkeys.js", "resolveHotkeyAction"),
})

_KEYWORD_EXPECTING_EXPRESSION = {
    "return", "typeof", "case", "in", "of", "do", "else", "yield", "await",
    "void", "delete", "instanceof", "new",
}


def _code_without_literals(source):
    """Blank comments and quoted/template literals while keeping offsets."""
    def blank(match):
        text = match.group()
        if match.lastgroup == "comment" or text[:1] in ("'", '"', "`"):
            return " " * len(text)
        return text

    return LEXEME.sub(blank, source)


def _mask_regex_literals(code):
    """Blank the body of regex literals so words inside them cannot be references."""
    result = list(code)
    length = len(code)
    i = 0
    while i < length:
        if code[i] != "/":
            i += 1
            continue
        j = i - 1
        while j >= 0 and code[j] in " \t\r\n":
            j -= 1
        previous_char = code[j] if j >= 0 else ""
        k = j
        while k >= 0 and (code[k].isalnum() or code[k] in "_$"):
            k -= 1
        previous_word = code[k + 1:j + 1]
        expression_position = (
            previous_char == ""
            or previous_char in "=(,:[!&|?{};+-*%^~<>"
            or previous_word in _KEYWORD_EXPECTING_EXPRESSION
        )
        if not expression_position:
            i += 1  # division operator, not a regex
            continue
        p = i + 1
        in_class = False
        closed = False
        while p < length:
            char = code[p]
            if char == "\\":
                p += 2
                continue
            if char == "[":
                in_class = True
            elif char == "]":
                in_class = False
            elif char == "/" and not in_class:
                closed = True
                break
            p += 1
        if not closed:
            i += 1
            continue
        for q in range(i + 1, p):
            if result[q] != "\n":
                result[q] = " "
        p += 1
        while p < length and code[p].isalpha():  # regex flags
            result[p] = " "
            p += 1
        i = p
    return "".join(result)


def _declaration_indexes(words, name):
    """Token indexes that bind ``name`` via a function or plain variable declaration."""
    indexes = set()
    for i, word in enumerate(words):
        if word == "function":
            j = i + 1
            if j < len(words) and words[j] == "*":  # function* name
                j += 1
            if j < len(words) and words[j] == name:
                indexes.add(j)
        elif word in ("const", "let", "var") and i + 1 < len(words) and words[i + 1] == name:
            indexes.add(i + 1)
    return indexes


def _function_parameter_spans(words, ends):
    """Yield ``(open, close)`` for every function declaration or arrow parameter list."""
    for i, word in enumerate(words):
        if word != "(":
            continue
        close = ends.get(i)
        if close is None:
            continue
        previous = words[i - 1] if i > 0 else ""
        is_function = previous == "function"
        if i >= 2 and previous and (previous[0].isalpha() or previous[0] in "_$"):
            j = i - 2
            if j >= 0 and words[j] == "*":
                j -= 1
            if j >= 0 and words[j] == "function":
                is_function = True
        # The lexer splits "=>" into "=" and ">".
        is_arrow = close + 2 < len(words) and words[close + 1] == "=" and words[close + 2] == ">"
        if is_function or is_arrow:
            yield i, close


def _segment_bindings(words, open_index, close_index):
    """Segment-start identifier token indexes of one parameter list."""
    bindings = set()
    depth = 0
    for k in range(open_index + 1, close_index):
        if words[k] in "([{":
            depth += 1
        elif words[k] in ")]}":
            depth -= 1
        if depth == 0 and words[k] and (words[k][0].isalpha() or words[k][0] in "_$"):
            previous = words[k - 1] if k > 0 else ""
            if previous in ("(", ","):  # first token of a parameter segment
                bindings.add(k)
    return bindings


def _expression_body_indexes(words, start, name):
    """``name`` tokens in an expression-arrow body up to a depth-zero separator."""
    found = set()
    depth = 0
    k = start
    while k < len(words):
        if words[k] in "([{":
            depth += 1
        elif words[k] in ")]}":
            if depth == 0:
                break
            depth -= 1
        elif depth == 0 and words[k] in (";", ","):
            break
        elif words[k] == name:
            found.add(k)
        k += 1
    return found


def _non_reference_indexes(words, ends, name):
    """Tokens that bind or shadow ``name`` as a parameter rather than reference the anchor."""
    non_reference = set()
    for open_index, close_index in _function_parameter_spans(words, ends):
        bindings = _segment_bindings(words, open_index, close_index)
        non_reference.update(bindings)
        if not any(words[i] == name for i in bindings):
            continue
        # A same-named parameter shadows the outer anchor through its whole body.
        body = close_index + 1
        if body + 1 < len(words) and words[body] == "=" and words[body + 1] == ">":
            body += 2  # skip "=>"
        if body >= len(words):
            continue
        if words[body] == "{":
            end = ends.get(body)
            if end is not None:
                non_reference.update(k for k in range(body + 1, end) if words[k] == name)
        else:
            non_reference.update(_expression_body_indexes(words, body, name))

    # Single-identifier arrow parameter: "name => name".
    for i, word in enumerate(words):
        if word == name and i + 2 < len(words) and words[i + 1] == "=" and words[i + 2] == ">":
            non_reference.add(i)
            non_reference.update(_expression_body_indexes(words, i + 3, name))
    return non_reference


def binding_anchor_is_live(source, name):
    """Return whether ``name`` is declared in ``source`` and referenced in a value position.

    Comments and string/regex literals are removed first. The declaration token,
    parameter bindings and property keys (``name: ...``) do not count as
    references. A declaration by itself is dead.
    """
    code = _mask_regex_literals(_code_without_literals(source))
    words = [match.group() for match in tokens(code)]
    ends = closing_tokens(words)
    declared = _declaration_indexes(words, name)
    if not declared:
        return False
    non_reference = _non_reference_indexes(words, ends, name)
    for i, word in enumerate(words):
        if word != name or i in declared or i in non_reference:
            continue
        next_word = words[i + 1] if i + 1 < len(words) else ""
        # A colon directly after the name is a property key or label, not a value use.
        if next_word == ":":
            continue
        # "name(...) {" is an object/class method definition, not a call reference.
        if next_word == "(":
            close = ends.get(i + 1)
            if close is not None and close + 1 < len(words) and words[close + 1] == "{":
                continue
        return True
    return False


class RealBindingAnchorsTests(unittest.TestCase):
    """The production owners behind the masked whole-catalog failures."""

    def test_linktray_panel_render_and_run_are_live_anchors(self):
        source = PANEL_JS.read_text(encoding="utf-8")
        for name in ("render", "run"):
            with self.subTest(name=name):
                self.assertTrue(binding_anchor_is_live(source, name),
                                f"{PANEL_JS.relative_to(ROOT)}::{name} must be declared and referenced")

    def test_hotkey_resolver_is_declared_and_exported(self):
        source = HOTKEYS_JS.read_text(encoding="utf-8")
        self.assertTrue(binding_anchor_is_live(source, "resolveHotkeyAction"),
                        "hotkeys.js::resolveHotkeyAction must be declared and referenced by the export")

    def test_explicit_registry_matches_the_audited_anchors(self):
        self.assertEqual(NON_SURFACE_BINDING_ANCHORS, frozenset({
            ("server/internal/linktray/web/panel.js", "run"),
            ("browser-extension/lib/hotkeys.js", "resolveHotkeyAction"),
        }))

    def test_registry_entries_are_real_managed_bindings_and_files(self):
        catalog = slots.local()
        for path, name in NON_SURFACE_BINDING_ANCHORS:
            with self.subTest(path=path, name=name):
                self.assertTrue((ROOT / path).is_file(), f"missing source {path}")
                self.assertIn(path, catalog.roles)
                all_names = set().union(*catalog.roles[path].values())
                self.assertIn(name, all_names)

    def test_unlisted_owner_is_not_reclassified_as_an_anchor(self):
        # Finding 1 regression: renderResults keeps its strict surface check even
        # if its option-click surface disappears; it is deliberately not listed.
        self.assertNotIn(("browser-extension/lib/destination-picker.js", "renderResults"),
                         NON_SURFACE_BINDING_ANCHORS)


class BindingAnchorMutationTests(unittest.TestCase):
    """Renaming or dropping the reference must make the registered name dead."""

    def test_renamed_declaration_with_call_sites_fails(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        renamed_declaration = panel.replace("function run(a)", "function runAction(a)", 1)
        self.assertFalse(binding_anchor_is_live(renamed_declaration, "run"))

    def test_consistent_rename_leaves_registered_name_absent(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        renamed = panel.replace("run", "runAction")
        self.assertFalse(binding_anchor_is_live(renamed, "run"))
        self.assertTrue(binding_anchor_is_live(renamed, "runAction"))

    def test_declaration_without_call_reference_fails(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        without_calls = panel.replace("() => run(a)", "() => sendAction(a)")
        self.assertNotIn("() => run(a)", without_calls)
        self.assertFalse(binding_anchor_is_live(without_calls, "run"))

    def test_hotkey_rename_and_removed_export_fail(self):
        hotkeys = HOTKEYS_JS.read_text(encoding="utf-8")
        renamed = hotkeys.replace("resolveHotkeyAction", "resolveHotkeyActionV2")
        self.assertFalse(binding_anchor_is_live(renamed, "resolveHotkeyAction"))
        without_export = hotkeys.replace("commandBindings, resolveHotkeyAction,", "commandBindings,")
        self.assertNotIn("resolveHotkeyAction,", without_export)
        self.assertFalse(binding_anchor_is_live(without_export, "resolveHotkeyAction"))


class BindingAnchorReferencePositionTests(unittest.TestCase):
    """Non-reference positions must not prove liveness (ma-review P2)."""

    def test_property_key_is_not_a_reference(self):
        source = "function run() {}\nconst handlers = { run: otherHandler };\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))

    def test_object_method_definition_is_not_a_reference(self):
        source = "function run() {}\nconst handlers = { run() { return 1; } };\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))
        # A real call whose argument list closes before the block still counts.
        called = "function run() {}\nif (ready) run();\n"
        self.assertTrue(binding_anchor_is_live(called, "run"))

    def test_parameter_binding_is_not_a_reference_to_the_outer_function(self):
        source = "function run() { send(); }\nfunction other(run) {}\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))
        arrow = "function run() {}\nconst handle = (run) => run;\n"
        self.assertFalse(binding_anchor_is_live(arrow, "run"))

    def test_regex_literal_word_is_not_a_reference(self):
        source = "function run() {}\nconst pattern = /run/;\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))

    def test_call_and_shorthand_export_are_references(self):
        self.assertTrue(binding_anchor_is_live("function run(a) {}\nrun(1);", "run"))
        self.assertTrue(binding_anchor_is_live(
            "function resolveHotkeyAction() {}\nroot.PersonaHotkeys = { resolveHotkeyAction };",
            "resolveHotkeyAction"))

    def test_comment_and_string_mentions_do_not_count(self):
        self.assertFalse(binding_anchor_is_live("// run is documented here\n", "run"))
        source = 'function run() {}\nconst label = "run";\n'
        self.assertFalse(binding_anchor_is_live(source, "run"))

    def test_member_access_does_not_reference_the_bare_binding(self):
        source = "const run = () => {};\nbutton.onClick = () => actions.run();\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))


if __name__ == "__main__":
    unittest.main()
