"""Cross-client parity, slot and legacy-default guards for issue #28869."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
import ui_placement_parity as parity
import ui_placement_ratchet as ratchet
from ui_governance import discovery, pages, policy, registry, slots

ROOT = Path(__file__).resolve().parents[2]
HOST = "web/src/views/ConversationActions.tsx"
PUBLISHER = "server/internal/extmgr/builtin_ui.go"
MANIFEST = "integrations/example/persona-extension.json"
CACHE_MONITOR = "server/extensions/cache-monitor/manifest.json"
CATALOG = parity.CATALOG


def catalog_sources(root):
    return {path: ratchet.source_without_comments((root / path).read_text(encoding="utf-8"))
            for path in ratchet.parity_paths(root) if path.startswith(CATALOG)}


class GuardTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ui-placement-ratchet-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for path in (slots.PATH, registry.PROJECTIONS):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        # The production page policy lists real per-file pages and directory roots whose source
        # files do not exist in this synthetic repository (e.g. the HarmonyOS pages seeded by
        # #34465). This suite exercises the slot/parity/legacy gates, so own an empty neutral
        # contract here, matching test_changed_ratchets.RepositoryCase, rather than copying the
        # growing production manifest and tripping its missing-source audit.
        self.write(pages.PATH, json.dumps({"pages": []}))
        for path in ratchet.parity_paths(ROOT):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(HOST, "export const view = <PlacementActions ids={ids} />;\n")
        self.write(ratchet.SIDEBAR, 'export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox"]);\n')
        self.write(ratchet.OVERVIEW, 'export const SECTIONS = ["computers"] as const;\n'
                                    'export const ALWAYS_SHOWN: readonly string[] = [];\n')
        self.write(ratchet.SIDEBAR_CATALOG, 'const selected = { k: "tasks", top: true };\n')
        for path, name in ratchet.LEGACY_CONSTANTS.items():
            self.write(path, f'const {name} = "original";\n')
        self.write(CACHE_MONITOR, (ROOT / CACHE_MONITOR).read_text(encoding="utf-8"))
        self.write(PUBLISHER, 'var entries = []UIPlace{{ID: "original", Placement: "overview_card"}}\n')
        self.baseline = {
            ratchet.SIDEBAR: {"TOP_PAGES/home": 1, "TOP_PAGES/inbox": 1},
            ratchet.OVERVIEW: {"SECTIONS/computers": 1},
            ratchet.SIDEBAR_CATALOG: {"top/tasks/true": 1},
            PUBLISHER: {"overview_card/original": 1},
            **{path: {f"{name}/original": 1} for path, name in ratchet.LEGACY_CONSTANTS.items()},
        }
        self.save_baseline()

    def write(self, path, text):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def save_baseline(self):
        self.write(ratchet.BASELINE_REL, json.dumps(self.baseline))

    def run_guard(self, *args):
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            status = ratchet.main(["--root", str(self.root), *args])
        return status, stdout.getvalue() + stderr.getvalue()

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.root), *args], encoding="utf-8").strip()

    def commit(self, title):
        self.git("add", "-A")
        self.git("-c", "user.name=CI", "-c", "user.email=ci@example.com", "commit", "-qm", title)
        return self.git("rev-parse", "HEAD")

    def replace(self, path, before, after):
        source = (self.root / path).read_text(encoding="utf-8")
        self.assertIn(before, source)
        self.write(path, source.replace(before, after, 1))

    def replace_catalog(self, before, after):
        path, = [path for path, text in catalog_sources(self.root).items() if before in text]
        self.replace(path, before, after)

    def test_catalog_move_requires_live_bindings_against_the_merge_base(self):
        old, new = "apple/PersonaWatch/Panel.swift", "apple/PersonaWatch/Shell/Panel.swift"
        source = "struct Panel {}"
        self.write(old, source)
        data = json.loads((self.root / slots.PATH).read_bytes())
        data["slots"].append(dict(client="watchos", surface="tools", adapter="swiftui",
                                  binding={old: {"containers": ["Panel"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.git("init", "-qb", "main")
        base = self.commit("Register the watch host")
        self.git("switch", "-qc", "change")
        binding = data["slots"][-1]["binding"]
        binding[new] = binding.pop(old)
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        (self.root / old).unlink()
        self.assertIn("requires both live sources", self.run_guard("--base", base)[1])
        self.write(new, source)
        self.assertEqual(self.run_guard("--base", base)[0], 0)

    def test_page_controls_are_incremental_only(self):
        self.write("web/package-lock.json", (ROOT / "web/package-lock.json").read_text(encoding="utf-8"))
        self.git("init", "-qb", "main")
        base = self.commit("Register the current placements")
        self.write(HOST, "export const view = <><button /><IconButton /></>;")
        self.assertEqual(self.run_guard("--base", base)[0], 0)
        head = self.commit("Add page-local controls")
        if (ROOT / "web/node_modules/typescript/lib/typescript.js").is_file():
            self.assertIn("IconButton", str(changed_ratchets.check(self.root, base, head)[0]))
        else:
            with self.assertRaisesRegex(changed_ratchets.CheckError, "Missing TypeScript"):
                changed_ratchets.check(self.root, base, head)

    def test_copy_and_style_edits_leave_both_core_and_module_actions_unchanged(self):
        for path in ("web/package-lock.json", discovery.CLASSIFICATION):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(HOST, '<button className="plain" onClick={openCall}>Call</button>')
        self.git("init", "-qb", "main")
        self.write("web/src/modules/voice/Audio.tsx", '<button onClick={selectDevice}>Device</button>')
        base = self.commit("Show a call button and device picker")
        self.write(HOST, '<button className="accent" onClick={openCall}>Start call</button>')
        self.write("web/src/modules/voice/Audio.tsx", '<button onClick={selectDevice}>Microphone</button>')
        head = self.commit("Restyle the same action and edit module copy")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])

    def test_fixture_only_change_checks_the_candidate_not_the_checkout(self):
        self.git("init", "-qb", "main")
        base = self.commit("Cover every placement scope")
        self.replace(parity.BEHAVIOR, '"ios:compact"', '"macos:regular"')
        head = self.commit("Offer mobile choices on the wrong platform")
        self.assertIn("mobile scopes", self.run_guard()[1])
        self.git("restore", "--source", base, "--", parity.BEHAVIOR)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", "\n".join(failures))

    def test_incomplete_or_inconsistent_behavior_cannot_pass(self):
        original = (self.root / parity.BEHAVIOR).read_text(encoding="utf-8")
        for change, diagnostic in (
            (lambda data: data["web"]["choices"].pop(), "six distinct"),
            (lambda data: data["web"]["entry_choices"].pop(), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][1].update(id="core/conversation.share"), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][0].update(slots=["bottom-bar"]), "unexpected Web entry fields"),
            (lambda data: data["web"]["entry_choices"][0].update(scope="ios:regular"), "unexpected Web entry fields"),
            (lambda data: data["web"]["entry_choices"][-1]["variants"].reverse(), "wrong Web variants or default"),
            (lambda data: data["web"]["entry_choices"][-2]["visibilities"].insert(1, "more"), "unsupported Web visibility"),
            (lambda data: data["cases"].pop(), "four distinct"),
            (lambda data: data["cases"][0]["after"].clear(), "non-minimal"),
            (lambda data: data["cases"][0]["inComposer"].remove("module/voice/dictation"), "incomplete Web plan"),
            (lambda data: data["mixed"]["after"].pop(), "status reorder"),
            (lambda data: data["mixed"]["steps"][0].update(legacy="hidden"), "V1 fallback"),
            (lambda data: data["sidebar"]["expected"]["sidebar_omitted"].clear(), "sidebar mask"),
        ):
            with self.subTest(diagnostic=diagnostic):
                data = json.loads(original)
                change(data)
                self.write(parity.BEHAVIOR, json.dumps(data))
                status, output = self.run_guard()
                self.assertEqual(status, 1, output)
                self.assertIn(diagnostic, output)

    def test_effective_defaults_and_form_factor_drift(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}
        chat = CATALOG + "recommendation_chat.go"
        for path, old, new, scope, entry in (
            (chat, "conversationShare, more", "conversationShare, pinned", "android:compact", "conversation.share"),
            (CATALOG + "recommendation.go", "Visibility: visibility, Binding:", "Visibility: pinned, Binding:",
             "android:compact", "conversation.share"),
            (chat, '"harmony:compact", RegionID: ConversationHeader', '"harmony:regular", RegionID: ConversationHeader',
             "harmony:compact", "conversation.files"),
            (parity.HARMONY_CHAT, "formFactor === 'compact'", "formFactor === 'regular'", "harmony:regular", "conversation.files"),
            (parity.ANDROID_HEADER, "UIPlacementVisibility.More", "UIPlacementVisibility.Pinned", "android:regular", "conversation.share"),
            (parity.APPLE_HEADER, "self != .newChat", "true", "ios:regular", "conversation.new-chat"),
            (parity.APPLE_HEADER, ".mac ? .pinned", ".mac ? .more", "macos:regular", "conversation.terminal"),
            ("web/src/views/chat/conversation-header-placements.ts", 'return "hidden";', 'return "more";',
             "web:regular", "conversation.chat-width"),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                problems = ratchet.parity_failures({**sources, path: sources[path].replace(old, new, 1)})
                self.assertTrue(any(scope in problem and entry in problem for problem in problems), problems)

    def test_scoped_model_binding_must_match_the_behavior_matrix(self):
        self.replace_catalog('"core/composer.model", pinned, "web", "android", "harmony", "ios"',
                             '"core/composer.model", pinned, "web", "android", "harmony"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", output)
        self.assertIn("ios: no server binding for core/composer.actions: core/composer.model", output)

    def test_voice_call_promotion_fails_even_with_matching_go_projections(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep voice calls hidden by default")
        chat = CATALOG + "recommendation_chat.go"
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                for path, old, new in (
                    (chat, '"module/voice/call", hidden', f'"module/voice/call", {value}'),
                    (registry.PROJECTIONS, "module/voice/call=hidden", f"module/voice/call={value}"),
                ):
                    self.write(path, (ROOT / path).read_text(encoding="utf-8").replace(old, new))
                head = self.commit(f"Promote voice calls to {value}")
                failures, _, _ = changed_ratchets.check(self.root, base, head)
                self.assertNotIn("scoped Core defaults", "\n".join(failures))
                for host, region in (("web", "trailing-actions"), ("ios", "actions")):
                    for size in parity.SIZES:
                        key = parity.Key(f"core/composer.{region}", "module/voice/call", host, size)
                        self.assertIn(f"{key} increases exposure: hidden -> {value}", failures)
                        # A shipped position for older hubs does not change the registered default.
                        self.assertIn(f"{key} recommends {value} but the client defaults to hidden", failures)

    def test_both_gates_require_dictation_on_all_four_clients(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register dictation")
        for path in (parity.WEB, parity.APPLE_ACTIONS, parity.ANDROID_ACTIONS, parity.HARMONY_CHAT):
            self.replace(path, "module/voice/dictation", "module/voice/typo")
        head = self.commit("Misspell dictation registrations")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for host in ("web", "ios", "android", "harmony"):
            for size in parity.SIZES:
                diagnostic = (f"{host}: missing registration for core/composer.actions: "
                              f"module/voice/dictation ({host}:{size})")
                self.assertIn(diagnostic, output)
                self.assertIn(diagnostic, failures)

    def test_both_gates_reject_missing_extra_and_misspelled_registrations(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")
        self.replace(parity.WEB, '"core/conversation.nav-rail",', '/* "core/conversation.nav-rail", */')
        self.replace(parity.APPLE_PROCESS, '[.answer]', '[.answer, .workSteps]')
        self.replace(parity.APPLE_ACTIONS, 'entries: [messages]', 'entries: []')
        self.replace(parity.ANDROID_HEADER, 'Find("find",', 'Find("findd",')
        self.replace(parity.HARMONY_CHAT, "{ id: TOPICS_PLACEMENT,", "{ id: 'core/conversation.extra',")
        head = self.commit("Change registrations without updating the recommendation")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for diagnostic in (
            "web: missing registration for core/conversation.chrome: core/conversation.nav-rail",
            "macos: no server binding for core/message.process-blocks: core/message.work-steps",
            "ios: missing registration for core/navigation.mobile-tab-bar: core/navigation.phone-messages",
            "android: missing registration for core/conversation.header: core/conversation.find",
            "android: no server binding for core/conversation.header: core/conversation.findd",
            "harmony: missing registration for core/conversation.header: core/conversation.topics",
            "harmony: no server binding for core/conversation.header: core/conversation.extra",
        ):
            with self.subTest(diagnostic=diagnostic):
                self.assertIn(diagnostic, output)
                self.assertIn(diagnostic, "\n".join(failures))

    def test_server_only_change_uses_scoped_bindings_not_visibility_overrides(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")
        self.replace_catalog('hostedPlacement(conversationFiles, more, "harmony")',
                             'hostedPlacement(conversationFiles, more, "ios")')
        self.replace_catalog('web(ConversationTasks, pinned)',
                             'hostedPlacement(ConversationTasks, pinned, "web", "macos")')
        head = self.commit("Change a scoped and a global binding")
        self.assertEqual(self.run_guard()[0], 1)
        self.git("restore", "--source", base, "--", CATALOG)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertEqual(len(failures), 4, failures)
        self.assertIn("scoped Core defaults vs Go projections", "\n".join(failures))
        self.assertIn("macos:regular core/conversation.header: core/conversation.tasks is newly supported", "\n".join(failures))
        self.assertIn("harmony: no server binding for core/conversation.header: core/conversation.files", "\n".join(failures))
        self.assertIn("macos: missing registration for core/conversation.header: core/conversation.tasks", "\n".join(failures))

    def test_mac_secondary_defaults(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}
        legacy = "isHostedOnMac ? .pinned : defaultVisibility"
        per_action = "isHostedOnMac ? macDefaultVisibility : defaultVisibility"
        swift = sources[parity.APPLE_SECONDARY]
        override = "var macDefaultVisibility: UIPlacementVisibility { .pinned }"

        def problems(source):
            return ratchet.parity_failures({**sources, parity.APPLE_SECONDARY: source})

        self.assertEqual(problems(swift), [])
        old = swift.replace(per_action, legacy)
        drift = problems(old.replace(legacy, "isHostedOnMac ? .hidden : defaultVisibility"))
        self.assertIn("macos:regular core/agents.directory-actions: core/agents.directory-search "
                      "recommends pinned but the client defaults to hidden", drift)
        with self.assertRaisesRegex(parity.PlacementError, "isHostedOnMac"):
            problems(old.replace(legacy, "defaultVisibility"))

        # Supply the incoming Apple and catalog declarations until they land together.
        if legacy in swift:
            agents = "var isHostedOnMac: Bool { self == .search || self == .filters }"
            swift = swift.replace(legacy, per_action).replace(agents, agents + "\n    public " + override)
            fallback = "var macDefaultVisibility: UIPlacementVisibility { defaultVisibility }"
            swift = swift.replace("var id:", fallback + "\n    var id:", 1)
            swift = swift.replace("case inboxList =", 'case sidebar = "core/navigation.sidebar-conversations"\n'
                                                     '    case inboxList =')
            swift = swift.replace("case .inboxList:", "case .sidebar: SidebarPlacement.allCases\n        case .inboxList:")
            swift += '''
                enum SidebarPlacement: String, SecondaryPlacementAction {
                    case badge = "core/navigation.conversation-row-direction-badge"
                    var defaultVisibility: UIPlacementVisibility { .hidden }
                    var isHostedOnMac: Bool { true }
                }'''
            catalog = CATALOG + "recommendation_navigation.go"
            sources[catalog] = sources[catalog].replace(
                'web("core/navigation.conversation-row-direction-badge", hidden)',
                'hostedPlacement("core/navigation.conversation-row-direction-badge", hidden, "web", "ios", "macos")')
        self.assertEqual(problems(swift), [])
        for declaration, before, after, entry in (
            (override, "pinned", "hidden", "agents.directory-search"),
            ("var defaultVisibility: UIPlacementVisibility { .hidden }", "hidden", "pinned", "conversation-row-direction-badge"),
        ):
            with self.subTest(entry=entry):
                drift = problems(swift.replace(declaration, declaration.replace(before, after), 1))
                message = f"{entry} recommends {before} but the client defaults to {after}"
                self.assertTrue(any("macos:regular" in p and message in p for p in drift), drift)

    def test_native_secondary_registry_and_web_runtime_bindings_are_checked(self):
        self.replace(parity.APPLE_SECONDARY, 'self == .search || self == .filters', 'self == .search')
        self.replace(parity.ANDROID_SECONDARY, 'SecondaryPlacementRegion.InboxList, "filters"',
                     'SecondaryPlacementRegion.InboxDetail, "filters"')
        self.replace(parity.HARMONY_SECONDARY, "option('core/inbox.search'", "option('core/inbox.find'")
        self.replace("web/src/views/chat/conversation-chrome-placements.ts", '"core/conversation.nav-rail"',
                     '"core/conversation.nav-rail-typo"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn("macos: missing registration for core/agents.directory-actions: core/agents.directory-filters", output)
        self.assertNotIn("ios:", output)
        self.assertIn("android: no server binding for core/inbox.detail-toolbar: core/inbox.filters", output)
        self.assertIn("harmony: missing registration for core/inbox.list-toolbar: core/inbox.search", output)
        self.assertIn("core/conversation.nav-rail-typo", output)

    def test_merge_gate_uses_the_merged_catalog_and_requires_the_registry(self):
        self.git("init", "-qb", "main")
        self.commit("Register the current public placements")
        self.git("switch", "-qc", "change")
        self.replace(parity.APPLE_PROCESS, '[.answer]', '[.answer, .workSteps]')
        head = self.commit("Register work steps on Mac")
        self.git("switch", "-q", "main")
        self.replace_catalog('"core/message.work-steps", pinned, "web", "ios"',
                             'workStepsID, pinned, "web", "ios", "macos"')
        self.write(CATALOG + "recommendation_steps.go", 'package uiplacementshttp\nconst workStepsID = "core/message.work-steps"\n')
        base = self.commit("Bind work steps on Mac")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        (self.root / parity.ANDROID_HEADER).unlink()
        removed = self.commit("Remove a registry")
        failures, _, _ = changed_ratchets.check(self.root, base, removed)
        self.assertIn(parity.ANDROID_HEADER, "\n".join(failures))
        self.assertNotEqual(self.run_guard()[0], 0)

    def test_split_catalog_changes_trigger_both_gates_on_every_host(self):
        self.git("init", "-qb", "main")
        initial = self.commit("Register the current public placements")
        self.replace_catalog('"core/message.answer-body"', 'answerID')
        self.replace_catalog('"core/message.use-as-context"', 'contextID')
        identifiers = CATALOG + "recommendation_ids.go"
        self.write(identifiers, 'package uiplacementshttp\nconst answerID = "core/message.answer-body"\n'
                                'const contextID = "core/message.use-as-context"\n')
        self.write(CATALOG + "recommendation_ids_test.go", 'package uiplacementshttp_test\nconst answerID = "ignored"\n')
        base = self.commit("Move a binding ID into another file")
        self.assertEqual(changed_ratchets.check(self.root, initial, base)[0], [])
        self.assertEqual(self.run_guard()[0], 0)
        self.replace(identifiers, "answer-body", "answer-typo")
        self.replace(identifiers, "use-as-context", "context-typo")
        head = self.commit("Misspell server IDs in the new file")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.git("restore", "--source", base, "--", identifiers)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for hosts, region, old, new in (
            (("web", "ios", "macos"), "process-blocks", "answer-body", "answer-typo"),
            (("web", "android", "harmony"), "footer", "use-as-context", "context-typo"),
        ):
            for host in hosts:
                for finding in (f"missing registration for core/message.{region}: core/message.{new}",
                                f"no server binding for core/message.{region}: core/message.{old}"):
                    self.assertIn(f"{host}: {finding}", output)
                    for client, size in parity.SCOPES:
                        if client == host:
                            self.assertIn(f"{host}: {finding} ({client}:{size})", failures)

    def test_legacy_sidebar_blocks_a_same_size_substitution_and_dynamic_lists(self):
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set([/* old */ "home",\n "surprise",]);\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("TOP_PAGES/surprise", out)
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", ...newPages]);\n')
        self.assertIn("keep TOP_PAGES a static list", self.run_guard()[1])

    def test_legacy_sidebar_top_bypass_and_overview_sections(self):
        self.write(ratchet.SIDEBAR_CATALOG, 'const page = { k: "surprise", top: true };\n')
        self.write(ratchet.OVERVIEW, 'const SECTIONS = ["computers", "surprise"] as const;\n'
                                    'const ALWAYS_SHOWN = ["computers"];\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        for name in ("top/surprise/true", "SECTIONS/surprise", "ALWAYS_SHOWN/computers"):
            self.assertIn(name, out)

    def test_hub_catches_new_card_id_and_ignores_consumers_and_test_fixtures(self):
        self.write(PUBLISHER, """
            // var fake = UIPlace{ID: "comment", Placement: "overview_card"}
            var keep = []UIPlace{
                {Placement: "overview_card", Title: i18n.T(locale, "title"), ID: "surprise"},
                {ID: "ordinary-page", Placement: "nav_page"},
            }
            func read(place string) bool { return place == "overview_card" }
        """)
        self.write(PUBLISHER.replace(".go", "_test.go"), 'var fixture = UIPlace{ID: "test", Placement: "overview_card"}')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("overview_card/surprise", out)
        self.assertNotIn("comment", out)
        self.assertNotIn("ordinary-page", out)
        self.assertNotIn("_test.go", out)

    def test_both_gates_report_removed_declared_sources(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the declared placement sources")
        for path in ("web/src/lib/personal-todos-address.ts", CACHE_MONITOR):
            with self.subTest(path=path):
                (self.root / path).unlink()
                code, out = self.run_guard("--update")
                self.assertEqual(code, 2, out)
                self.assertIn(path, out)
                failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Remove a required source"))
                self.assertTrue(any(path in line and "required" in line for line in failures), failures)
                self.git("restore", "--source", base, path)

    def test_cache_monitor_requires_one_summary_card(self):
        manifest = json.loads((self.root / CACHE_MONITOR).read_text(encoding="utf-8"))
        ui = manifest["contributes"]["ui"]
        card = next(entry for entry in ui if entry["placement"] == "overview_card")
        extra = dict(card, id="extra")
        for cards, expected in (([extra], "summary"), ([card, card], "summary"), ([card, extra], "extra")):
            with self.subTest(cards=cards):
                manifest["contributes"]["ui"] = cards
                self.write(CACHE_MONITOR, json.dumps(manifest))
                code, out = self.run_guard()
                self.assertNotEqual(code, 0)
                self.assertIn(f"overview_card/cache-monitor/{expected}", out)

    def test_shipped_manifest_cards_and_grouped_navigation_are_visible(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the shipped placements")
        data = json.dumps({"id": "example", "contributes": {"ui": [
            {"id": "summary", "placement": "overview_card"},
            {"id": "tools", "placement": "nav_page", "group": {"id": "example-tools"}},
            {"id": "discover", "placement": "nav_page"},
            {"id": "new-placement", "placement": "settings_panel"},
        ]}})
        paths = (MANIFEST, "server/extensions/example/manifest.json")
        for path in paths:
            self.write(path, data)
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Publish new defaults"))
        for output in (out, "\n".join(failures)):
            for path in paths:
                self.assertIn(f"{path}:1: overview_card/example/summary", output)
                self.assertIn(f"{path}:1: nav_page/example/tools", output)
            self.assertNotIn("discover", output)
            self.assertNotIn("new-placement", output)

    def test_update_drops_stale_allowances_and_legacy_removals(self):
        self.write(ratchet.OVERVIEW, 'const SECTIONS = [] as const;\nconst ALWAYS_SHOWN = [];\n')
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertNotIn(ratchet.OVERVIEW, json.loads((self.root / ratchet.BASELINE_REL).read_text(encoding="utf-8")))

    def test_merge_gate_blocks_a_default_even_if_the_pr_edits_its_baseline(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", "inbox", "surprise"]);\n')
        self.baseline[ratchet.SIDEBAR]["TOP_PAGES/surprise"] = 1
        self.save_baseline()
        head = self.commit("Expose a new legacy page and baseline it")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertTrue(any("baseline grows for TOP_PAGES/surprise" in line for line in failures))
        self.assertTrue(any("TOP_PAGES/surprise exceeds" in line for line in failures))
        self.assertEqual(self.run_guard("--base", base)[0], 1)

    def test_merge_gate_checks_new_hub_producer_files(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        producer = "server/internal/assistant/new_overview.go"
        self.write(producer, 'var extra = UIPlace{ID: "new", Placement: "overview_card"}\n')
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Add a visible legacy card"))
        self.assertTrue(any(producer in line and "overview_card/new" in line for line in failures))


class InventoryTests(unittest.TestCase):
    def test_rejects_client_maps_even_alongside_valid_slots(self):
        live = json.loads((ROOT / slots.PATH).read_bytes())
        client = {"watchos": {"menu.swift": {"builders": ["menuItems"]}}}
        for data in (client, {**live, **client}, {"slots": []}):
            with self.subTest(keys=list(data)), self.assertRaises(ValueError):
                slots.Catalog(json.dumps(data))

    def test_moving_a_binding_to_another_surface_or_adapter_loses_the_original_slot(self):
        row = dict(client="watchos", surface="quick", adapter="swift",
                   binding={"menu.swift": {"builders": ["menuItems"]}})
        base = slots.Catalog(json.dumps({"slots": [row]}))
        for change in ({"surface": "toolbar"}, {"adapter": "other"}):
            with self.subTest(change=change):
                candidate = slots.Catalog(json.dumps({"slots": [{**row, **change}]}))
                self.assertIn("watchos / quick / swift / menu.swift / builders / menuItems", str(base.losses(candidate)))

    def test_slot_roles_survive_client_specific_adapters(self):
        data = json.loads((ROOT / slots.PATH).read_text(encoding="utf-8"))
        self.assertIn("slots", data)
        self.assertLessEqual(set(data), {"slots", "migrations"})
        catalog = slots.local()
        self.assertIsNotNone(catalog.web)
        for client in ("apple", "android", "harmony"):
            self.assertIn(client, catalog.placements)
        row = next(row for row in data["slots"] if row["client"] == "watchos")
        roles = row["binding"]["apple/PersonaWatch/PersonaWatchApp.swift"]
        roles["builders"] = roles.pop("bindings")
        self.assertIn("bindings / WatchSyncButton", str(catalog.losses(slots.Catalog(json.dumps(data)))))
        with self.assertRaises(ValueError):
            slots.Catalog('{"slots":[{"client":"watchos","surface":"quick","binding":{}}]}')

    def test_unknown_client_never_reads_harmony_declarations(self):
        from unittest.mock import patch
        from ui_governance import parity as impl
        files = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        files.update(catalog_sources(ROOT))
        path = CATALOG + "recommendation_chat.go"
        files[path] = files[path].replace('"harmony"', '"watchos"')
        with self.assertRaisesRegex(parity.PlacementError, 'watchos'):
            parity.snapshot(files)
        key = parity.Key("core/watch", "core/watch.shortcuts", "watchos", "compact")

        def watch(sources, host, size):
            yield key.region, sources["watch"], parity.Default(True, "hidden")

        with patch.dict(impl.SCOPES, {("watchos", "compact"): watch}):
            files["watch"] = key.entry_id
            clients = impl.client_projection(files, [])
            self.assertEqual([k for k in clients if k.host == "watchos"], [key])
            self.assertTrue(any(k.host == "watchos" and v.supported for k, v in impl.server_projection(files).items()))

    def test_public_catalog_matches_go_projection_in_every_scope(self):
        expected = {}
        for line in (ROOT / CATALOG / "testdata/public_projections.golden").read_text(encoding="utf-8").splitlines():
            scope, region, *entries = line.split()
            for item in entries:
                entry, visibility = item.split("=")
                if region.startswith("core/"):
                    expected[parity.Key(region, entry, *scope.split(":"))] = visibility
        actual = parity.server_projection(catalog_sources(ROOT))
        self.assertEqual({key: value.default_visibility for key, value in actual.items() if value.supported}, expected)
        scopes = set(parity.SCOPES)
        self.assertEqual({key[2:] for key in expected}, scopes)
        for region in ("core/conversation.header", "core/inbox.list-toolbar", "core/agents.directory-actions"):
            self.assertEqual({key[2:] for key in expected if key.region == region}, scopes, region)
        self.assertIn(parity.Key("core/conversation.header", "core/conversation.chat-width", "web", "regular"), expected)
        for size in ("compact", "regular"):
            handoff = parity.Key("core/conversation.header", "core/conversation.direction-handoff", "web", size)
            self.assertEqual(actual[handoff], parity.Default(True, "hidden"))

    def test_collaboration_is_opt_in_on_android_and_keeps_the_web_toolbar(self):
        defaults = parity.server_projection(catalog_sources(ROOT))
        for size in ("compact", "regular"):
            inbox = parity.Key("core/inbox.list-toolbar", "core/inbox.collaboration-groups", "android", size)
            self.assertEqual(defaults[inbox], parity.Default(True, "hidden"))
            for action in ("new-collaboration", "collaboration-mentions"):
                for host, visibility in (("android", "hidden"), ("web", "pinned")):
                    key = parity.Key("core/messages.workspace-toolbar", f"core/messages.{action}", host, size)
                    self.assertEqual(defaults[key], parity.Default(True, visibility), key)

    def test_new_module_shortcuts_must_start_hidden_only_in_core_regions(self):
        source = '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "web:regular", RegionID: "core/composer.actions", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("module/voice/example", pinned, "web"),
                    }},
                })
            }'''

        def additions(catalog):
            return policy.failures({}, parity.server_projection({CATALOG + "recommendation.go": catalog}))

        self.assertEqual(additions(source.replace("core/composer.actions", "module/voice/actions")), [])
        self.assertEqual(additions(source.replace("pinned", "hidden")), [])
        for value in ("more", "pinned"):
            problem, = additions(source.replace("pinned", value))
            self.assertIn(f"module/voice/example is newly supported: default must be hidden, not {value}", problem)

    def test_policy_uses_the_effective_scope_not_the_global_declaration(self):
        def project(global_default, compact_default, hosts='"web"'):
            return parity.server_projection({CATALOG + "recommendation.go": f'''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {{
                    return recommendation([]assistantwire.UIPlacementBucket{{
                        {{Scope: "global", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            hostedPlacement("core/chat.share", {global_default}, {hosts}),
                        }}}},
                        {{Scope: "compact", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            {{ID: "core/chat.share", Visibility: {compact_default}}},
                        }}}},
                    }})
                }}'''})

        for old, new in (("hidden", "more"), ("hidden", "pinned"), ("more", "pinned")):
            with self.subTest(old=old, new=new):
                before, after = project("pinned", old), project("pinned", new)
                self.assertEqual(policy.failures(before, before), [])
                self.assertEqual(policy.failures(after, before), [])
                problem, = policy.failures(before, after)
                self.assertIn("web:compact", problem)
                self.assertIn(f"{old} -> {new}", problem)
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                baseline = project(value, "hidden")
                added, = policy.failures({}, baseline)
                self.assertIn("web:regular", added)
                expanded, = policy.failures(baseline, project(value, "hidden", '"web", "android"'))
                self.assertIn("android:regular", expanded)
                self.assertIn(f"must be hidden, not {value}", expanded)
        self.assertEqual(policy.failures({}, project("hidden", "hidden")), [])
        self.assertEqual(policy.failures(project("hidden", "hidden"), project("hidden", "hidden", '"web", "ios"')), [])

    def test_policy_tracks_host_protection_and_removal_in_each_scope(self):
        sources = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        before = parity.snapshot(sources).defaults
        for path, old, new, entry, count in (
            (parity.WEB_SIDEBAR, '["settings"]', '[]', 'settings', 2),
            (parity.NAV_PREFS, 'key != "settings" && ', '', 'settings', 2),
            (parity.WEB, 'protectedSurface("core/composer.input-and-delivery")', 'surface("core/composer.input-and-delivery")',
             'core/composer.input-and-delivery', 2),
            ("web/src/views/chat/message-process-blocks-placements.ts", "nonHideable: true", "nonHideable: false", "answer-body", 2),
            (parity.APPLE_PROCESS, "self != .answer", "true", "answer-body", 3),
            (CATALOG + "recommendation_chat.go", '"core/message.answer-body", pinned', '"core/message.answer-body", more', 'answer-body', 5),
            (CATALOG + "recommendation_chat.go", 'hostedPlacement("core/message.answer-body", pinned, "web", "ios", "macos"),',
             '', 'answer-body', 5),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                after = parity.snapshot({**sources, path: sources[path].replace(old, new, 1)}).defaults
                failures = policy.failures(before, after)
                self.assertEqual(len(failures), count, failures)
                self.assertTrue(all(entry in problem and "protected" in problem for problem in failures))

    def test_split_helpers_resolve_only_public_buckets_and_local_defaults(self):
        monolith = {CATALOG + "recommendation.go": '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "global", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/conversation.tasks", pinned, "web"),
                        hostedPlacement("core/conversation.files", more, "android"),
                    }},
                    {Scope: "ios:compact", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        {ID: "core/conversation.tasks", Visibility: more},
                        hostedPlacement("core/conversation.files", more, "ios"),
                    }},
                })
            }'''}
        sources = {
            CATALOG + "recommendation.go": '''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {
                    var buckets []assistantwire.UIPlacementBucket
                    buckets = append(buckets, chatBuckets()...)
                    buckets = append(buckets, phoneDefaults()...)
                    return recommendation(buckets)
                }''',
            CATALOG + "recommendation_chat.go": '''
                func chatBuckets() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: actions()}}
                }
                var fileActions = []assistantwire.UIPlacementEntry{hostedPlacement(files, more, "android")}
                func actions() []assistantwire.UIPlacementEntry {
                    defaults := []assistantwire.UIPlacementEntry{web(tasks, pinned)}
                    return slices.Concat(defaults, fileActions)
                }
                func web(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
                    return hostedPlacement(id, visibility, "web")
                }''',
            CATALOG + "recommendation_native.go": '''
                const header assistantwire.UIPlacementRegionID = "core/conversation.header"
                const tasks = "core/conversation.tasks"
                const files = "core/conversation.files"
                func phoneDefaults() []assistantwire.UIPlacementBucket {
                    defaults := []assistantwire.UIPlacementEntry{{ID: tasks, Visibility: more}, hostedPlacement(files, more, "ios")}
                    return []assistantwire.UIPlacementBucket{{Scope: "ios:compact", RegionID: header, Entries: defaults}}
                }
                func unused() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: unknown}}
                }''',
        }
        scopes = dict(parity.server_scopes(sources))
        self.assertEqual(scopes, dict(parity.server_scopes(monolith)))
        self.assertEqual(scopes["web:regular"], {("core/conversation.header", "core/conversation.tasks")})
        self.assertEqual(scopes["ios:compact"], scopes["android:regular"])
        self.assertEqual(scopes["ios:compact"], {("core/conversation.header", "core/conversation.files")})
        self.assertEqual(scopes["ios:regular"], set())
        del sources[CATALOG + "recommendation_chat.go"]
        with self.assertRaises(parity.PlacementError):
            dict(parity.server_scopes(sources))

    def test_scoped_bindings_replace_instead_of_extending_inherited_hosts(self):
        sources = catalog_sources(ROOT)
        for path, source in sources.items():
            source = source.replace('{ID: ConversationTasks, Visibility: more}',
                                    '{ID: ConversationTasks, Visibility: more, '
                                    'Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios"}}}')
            sources[path] = source.replace('{ID: messageCopy, Visibility: more}', 'hostedPlacement(messageCopy, more, "ios")')
        scopes = dict(parity.server_scopes(sources))
        tasks = ("core/conversation.header", "core/conversation.tasks")
        copy = ("core/message.footer", "core/message.copy")
        self.assertNotIn(tasks, scopes["web:compact"])
        self.assertIn(tasks, scopes["web:regular"])
        self.assertIn(tasks, scopes["ios:compact"])
        self.assertNotIn(tasks, scopes["ios:regular"])
        self.assertIn(copy, scopes["ios:regular"])
        self.assertNotIn(copy, scopes["harmony:regular"])
        self.assertNotIn(copy, scopes["harmony:compact"])

    def test_real_tree_passes(self):
        with redirect_stdout(io.StringIO()):
            self.assertEqual(ratchet.check(ROOT), [])


if __name__ == "__main__":
    unittest.main()
