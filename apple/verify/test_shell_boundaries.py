#!/usr/bin/env python3
"""Positive and negative tests for apple/verify/shell_boundaries.py (#33969)."""
from pathlib import Path
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "apple/verify"))
import shell_boundaries as guard  # noqa: E402


class AppleShellBoundariesTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.files = guard.load_apple_files(ROOT)

    def test_real_apple_tree_has_zero_violations(self):
        self.assertGreater(len(self.files), 200)
        self.assertEqual(list(guard.check(self.files)), [])

    def test_business_module_cannot_couple_to_shell_hosts_or_extend_them(self):
        base = {
            "apple/Persona/Views/Assistant/AssistantTopBar.swift": "struct AssistantTopBar {}\n",
            "apple/Persona/DesignSystem/ShellTabBar.swift": "struct ShellSystemTabs {}\n",
            "apple/Persona/DesignSystem/ShellComposerBar.swift": "struct ShellComposerBar {}\nstruct ComposerSurface {}\n",
            "apple/Persona/Views/Chat/MessageMenu.swift": "struct MessageActionBar {}\n",
            "apple/Mac/Sources/PersonaMac/MainWindow.swift": "final class MainWindow {}\n",
            "apple/Mac/Sources/PersonaMac/StatusMenu.swift": "final class StatusMenu {}\n",
        }
        bad_cases = [
            ("apple/Modules/Health/HealthView.swift", "func open() { _ = AssistantTopBar() }\n", "AssistantTopBar"),
            ("apple/Modules/Voice/VoiceBar.swift", "func open() { _ = ShellSystemTabs() }\n", "ShellSystemTabs"),
            ("apple/Modules/ScreenShare/ScreenViewer.swift", "func open() { _ = ShellComposerBar() }\n", "ShellComposerBar"),
            ("apple/Modules/WeeklyReview/WeeklyReviewView.swift", "func open() { _ = MessageActionBar() }\n", "MessageActionBar"),
            ("apple/Modules/Health/MacHook.swift", "func open() { _ = MainWindow() }\n", "MainWindow"),
            ("apple/Modules/Health/StatusHook.swift", "func open() { _ = StatusMenu() }\n", "StatusMenu"),
            ("apple/Modules/Health/Smuggle.swift", "extension AssistantTopBar { func extra() {} }\n", "cannot extend shell host AssistantTopBar"),
            ("apple/Modules/Voice/SmuggleSurface.swift", "extension ComposerSurface { func extra() {} }\n", "cannot extend shell host ComposerSurface"),
        ]
        for path, source, expected in bad_cases:
            with self.subTest(path=path):
                failures = list(guard.check({**base, path: source}))
                self.assertTrue(any(expected in f for f in failures), failures)

    def test_standalone_feature_pages_cannot_inject_into_shell_hosts(self):
        base = {
            "apple/Persona/Views/Assistant/AssistantSidebar.swift": "struct AssistantSidebar {}\n",
            "apple/Persona/Views/Shell/UnifiedSidebar.swift": "final class UnifiedSidebar {}\nenum SidebarRoute {}\n",
            "apple/Persona/Views/Assistant/AssistantTopBar.swift": "struct AssistantTopBar { static func room(_ x: Int) -> Int { x } }\n",
            "apple/Persona/Views/Chat/ChatView.swift": "struct ChatView { static let readableWidth: Int = 760 }\n",
        }
        bad_cases = [
            ("apple/Persona/Views/Todos/TodosView.swift", "func f() { _ = AssistantSidebar() }\n", "AssistantSidebar"),
            ("apple/Persona/Views/Inbox/InboxView.swift", "func f() { _ = UnifiedSidebar() }\n", "UnifiedSidebar"),
            ("apple/Persona/Features/TasksKernel/TaskExtra.swift", "func f() { _ = AssistantTopBar() }\n", "AssistantTopBar"),
            ("apple/Persona/Views/Spaces/SpaceHook.swift", "extension ChatView { func inject() {} }\n", "cannot extend shell host ChatView"),
        ]
        for path, source, expected in bad_cases:
            with self.subTest(path=path):
                failures = list(guard.check({**base, path: source}))
                self.assertTrue(any(expected in f for f in failures), failures)

    def test_headless_and_shared_packages_stay_isolated_from_app_shells(self):
        base = {
            "apple/Persona/Views/Assistant/AssistantTopBar.swift": "struct AssistantTopBar {}\n",
            "apple/Mac/Sources/PersonaMac/MainWindow.swift": "final class MainWindow {}\n",
        }
        bad_cases = [
            ("apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/Leak.swift", "import Persona\n", "import app shell module Persona"),
            ("apple/Packages/PersonaWire/Sources/PersonaWire/Leak.swift", "func f() { _ = AssistantTopBar() }\n", "AssistantTopBar"),
            ("apple/Mac/Sources/PersonaMacKit/Leak.swift", "import PersonaMac\n", "import app shell module PersonaMac"),
            ("apple/Mac/Sources/PersonaMacLoom/Leak.swift", "func f() { _ = MainWindow() }\n", "MainWindow"),
            ("apple/Shared/Leak.swift", "import PersonaModuleAPI\n", "cannot import PersonaModuleAPI"),
            ("apple/Shared/LeakHost.swift", "func f() { _ = AssistantTopBar() }\n", "AssistantTopBar"),
        ]
        for path, source, expected in bad_cases:
            with self.subTest(path=path):
                failures = list(guard.check({**base, path: source}))
                self.assertTrue(any(expected in f for f in failures), failures)

    def test_shell_hosts_cannot_directly_reference_moved_business_module_types(self):
        base = {
            "apple/Modules/Health/HealthView.swift": "struct HealthView {}\n",
            "apple/Modules/ScreenShare/ScreenViewer.swift": "struct ScreenViewer {}\n",
        }
        bad_cases = [
            ("apple/Persona/Views/Assistant/AssistantTopBar.swift", "func f() { _ = HealthView() }\n", "HealthView"),
            ("apple/Persona/Views/Chat/ChatView.swift", "func f() { _ = ScreenViewer() }\n", "ScreenViewer"),
            ("apple/Mac/Sources/PersonaMac/MainWindow.swift", "func f() { _ = HealthView() }\n", "HealthView"),
        ]
        for path, source, expected in bad_cases:
            with self.subTest(path=path):
                failures = list(guard.check({**base, path: source}))
                self.assertTrue(any(expected in f for f in failures), failures)

    def test_incremental_guard_rejects_hardcoded_shell_entries_and_filter_bypasses(self):
        # 1. SwiftUI toolbar injection
        chat_path = "apple/Persona/Views/Chat/ChatView.swift"
        chat_before = self.files[chat_path]
        chat_after = chat_before.replace(
            "ToolbarItemGroup(placement: .topBarTrailing) {",
            "ToolbarItemGroup(placement: .topBarTrailing) { Button(action: extraInject) { Text(name) }",
            1,
        )
        self.assertNotEqual(chat_before, chat_after)
        failures = list(guard.check({chat_path: chat_after}, before={chat_path: chat_before}))
        self.assertTrue(any("Button" in f for f in failures), failures)

        # 2. Mac AppKit status menu injection
        status_path = "apple/Mac/Sources/PersonaMac/StatusMenu.swift"
        status_before = self.files[status_path]
        status_after = status_before.replace(
            "menu.addItem(row)",
            'menu.addItem(row)\nmenu.addItem(withTitle: title, action: #selector(extraAction), keyEquivalent: "")',
            1,
        )
        failures = list(guard.check({status_path: status_after}, before={status_path: status_before}))
        self.assertTrue(any("addItem" in f for f in failures), failures)

        # 3. Mac Loom sidebar hard-inserted NavItem / Button
        sidebar_path = "apple/Mac/Sources/PersonaMacLoom/Screens/sidebar.loom"
        sidebar_before = self.files[sidebar_path]
        sidebar_after = sidebar_before + '\nButton(l10n("Tools.Export")) { emit("export") }\n'
        failures = list(guard.check({sidebar_path: sidebar_after}, before={sidebar_path: sidebar_before}))
        self.assertTrue(any("export" in f for f in failures), failures)

        # 4. Placement filter bypass in MessageMenu.swift
        msg_path = "apple/Persona/Views/Chat/MessageMenu.swift"
        msg_before = self.files[msg_path]
        msg_after = msg_before.replace("if shows(.quote)", "if true", 1)
        failures = list(guard.check({msg_path: msg_after}, before={msg_path: msg_before}))
        self.assertTrue(any("MessageMenu.swift" in f for f in failures), failures)

    def test_legitimate_contracts_shared_exports_styling_and_copy_have_zero_false_positives(self):
        # Legitimate PersonaModuleAPI contract calls, shared design tokens, comments, and localized strings pass.
        tree = {
            "apple/Persona/Views/Assistant/AssistantTopBar.swift": (
                "import PersonaModuleAPI\n"
                "struct AssistantTopBar {\n"
                "    static func room(_ x: Int) -> Int { x }\n"
                "    func headerVisibility(_ a: ConversationHeaderPlacement) -> UIPlacementVisibility? { nil }\n"
                "}\n"
            ),
            "apple/Persona/DesignSystem/ShellComposerBar.swift": (
                "struct ShellComposerBar {}\nstruct ComposerSurface {}\n"
            ),
            "apple/Persona/Views/Chats/AgentActionMenu.swift": (
                'struct AgentActionItem { static let screenTitle = "Screen" }\n'
            ),
            "apple/Modules/Health/HealthModule.swift": (
                "import PersonaModuleAPI\n"
                "// AssistantTopBar and MainWindow mentioned only in a comment\n"
                'let label = String(localized: "AssistantTopBar MainWindow StatusMenu")\n'
                'let raw = #"ShellSystemTabs { Button() }"#\n'
                "let regex = #/AssistantTopBar|MainWindow/#\n"
                "struct HealthModule {\n"
                "    func register(into registrar: inout ModuleRegistrar<PersonaHostApp>) {}\n"
                "}\n"
            ),
            "apple/Modules/ScreenShare/ScreenViewer.swift": (
                "struct ScreenViewer {\n"
                "    let title = AgentActionItem.screenTitle\n"
                "    let surface = ComposerSurface()\n"
                "}\n"
            ),
            "apple/Persona/Views/Settings/ExtensionConversationSheet.swift": (
                "struct ExtensionConversationSheet {\n"
                "    let inset = AssistantTopBar.room(1)\n"
                "}\n"
            ),
        }
        self.assertEqual(list(guard.check(tree)), [])

        # Pure styling and copy edits in a real SwiftUI host and a real Mac Loom screen pass cleanly.
        top_path = "apple/Persona/Views/Assistant/AssistantTopBar.swift"
        top_before = self.files[top_path]
        top_after = top_before.replace(".padding(.horizontal, Theme.Space.l)", ".padding(.horizontal, Theme.Space.m)")
        self.assertNotEqual(top_before, top_after)
        self.assertEqual(list(guard.check({top_path: top_after}, before={top_path: top_before})), [])

        loom_path = "apple/Mac/Sources/PersonaMacLoom/Screens/sidebar.loom"
        loom_before = self.files[loom_path]
        loom_after = "// pure comment edit\n" + loom_before.replace("spacing: 6", "spacing: 8")
        self.assertNotEqual(loom_before, loom_after)
        self.assertEqual(list(guard.check({loom_path: loom_after}, before={loom_path: loom_before})), [])


if __name__ == "__main__":
    unittest.main()
