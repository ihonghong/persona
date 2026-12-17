"""Direct pins for the shared atomic-action allowlist (#34162, Refs #28869).

The UI governance guards accept a handler name as an atomic single operation only
when its final ``.``/``:`` segment fully matches ``discovery.REQUIRED``. These
tests pin the verb families, the ``on``/``handle`` prefixes, the ``Button`` suffix
and qualified final segments, while keeping compound handlers, near-synonyms,
generic setters and malformed targets rejected.
"""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import discovery


# Every single-operation verb family in discovery.REQUIRED, in canonical spelling.
VERBS = (
    "confirm", "cancel", "close", "dismiss", "expand", "collapse", "toggleExpanded",
    "copy", "copyText", "copyToClipboard", "copyMessage", "copyLink", "writeText",
    "back", "goBack", "navigateBack", "retry", "send", "sendMessage", "stop",
    "stopGeneration", "approve", "approveRequest", "pair", "pairDevice", "recover",
    "restore", "openSettings", "showSettings",
)

# Qualified targets whose last segment is an atomic verb. The owner prefix may use
# dots or double colons (Kotlin/C++ style namespaces).
QUALIFIED = (
    "navigator.clipboard.writeText",
    "navigator::back",
    "this.cancel",
    "viewModel.goBack",
    "Actions.handleRetry",
    "com.example.Foo.openSettings",
    "a.b.c.copyLink",
    "ns::PairDevice",
)

# Compound handlers, near-synonyms, generic state setters and targets outside the
# allowed character class. None of these may be treated as one atomic operation.
NON_ATOMIC = (
    "launch+writeText",  # compound dispatch joined by '+'
    "onCopyReport",      # copy plus a report noun is a different action
    "copyReport",
    "setDeliveryMode",   # generic state setter
    "sendToMain",
    "openTerminal",
    "export",
    "space name",
    "has space",
    "with(paren)",
    "foo(bar)",
    "a+b",
    "plus+sign",
    "a/b",
    "",
    "   ",
)


class AtomicRules(unittest.TestCase):
    def test_every_verb_family_is_atomic(self):
        for verb in VERBS:
            with self.subTest(verb=verb):
                self.assertTrue(discovery.atomic(verb))

    def test_on_and_handle_prefixes(self):
        for verb in VERBS:
            stem = verb[:1].upper() + verb[1:]
            for prefix in ("on", "handle"):
                with self.subTest(target=prefix + stem):
                    self.assertTrue(discovery.atomic(prefix + stem))

    def test_button_suffix(self):
        for verb in VERBS:
            target = verb[:1].upper() + verb[1:] + "Button"
            with self.subTest(target=target):
                self.assertTrue(discovery.atomic(target))
        for target in ("onConfirmButton", "handleRetryButton"):
            with self.subTest(target=target):
                self.assertTrue(discovery.atomic(target))

    def test_qualified_final_segment(self):
        for target in QUALIFIED:
            with self.subTest(target=target):
                self.assertTrue(discovery.atomic(target))

    def test_compound_and_non_atomic_handlers_rejected(self):
        for target in NON_ATOMIC:
            with self.subTest(target=target):
                self.assertFalse(discovery.atomic(target))

    def test_only_the_final_segment_is_matched(self):
        # An atomic-looking verb after a non-atomic owner is not enough: the last
        # segment itself must be a single whitelisted operation.
        self.assertFalse(discovery.atomic("navigator.clipboard.launchWriteText"))
        self.assertTrue(discovery.atomic("any.owner.confirm"))


# Managed shell hosts keep only the dismiss-only operations. The broad verb family is still
# accepted by discovery.atomic for standalone pages and markup, but shell callbacks shaped like
# the other verbs are rename-washable and must be treated as real actions there.
SHELL_VERBS = ("close", "dismiss")
SHELL_REJECTED = (
    "confirm", "onConfirm", "handleConfirm", "stop", "onStop", "stopGeneration",
    "expand", "onExpand", "collapse", "toggleExpanded", "cancel", "onCancel",
    "retry", "onRetry", "send", "sendMessage", "onSend", "approve", "onApprove",
    "pair", "pairDevice", "recover", "restore", "copy", "copyText", "writeText",
    "back", "goBack", "openSettings", "showSettings",
    # The exact alias-wash shapes from the slice brief.
    "val.expand", "onOpen",
)


class ShellAtomicRules(unittest.TestCase):
    def test_dismiss_only_verbs_remain_shell_atomic(self):
        for verb in SHELL_VERBS:
            for target in (verb, "on" + verb[:1].upper() + verb[1:],
                           "handle" + verb[:1].upper() + verb[1:],
                           verb + "Button", "sheet." + verb, "this." + verb):
                with self.subTest(target=target):
                    self.assertTrue(discovery.shell_atomic(target))

    def test_broad_verbs_are_not_shell_atomic(self):
        for target in SHELL_REJECTED:
            with self.subTest(target=target):
                self.assertFalse(discovery.shell_atomic(target))

    def test_shell_and_broad_predicates_differ_on_wash_verbs(self):
        # The shared page/markup predicate keeps the full family; only the shell predicate narrows it.
        for target in ("expand", "onConfirm", "onStop", "cancel", "retry"):
            with self.subTest(target=target):
                self.assertTrue(discovery.atomic(target))
                self.assertFalse(discovery.shell_atomic(target))

    def test_shell_predicate_rejects_malformed_targets(self):
        for target in ("", "a b", "foo(bar)", "a+b", "a/b", "space name"):
            with self.subTest(target=target):
                self.assertFalse(discovery.shell_atomic(target))


if __name__ == "__main__":
    unittest.main()
