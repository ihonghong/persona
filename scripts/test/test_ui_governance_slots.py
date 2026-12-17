"""Registered hosts must survive the proposed merge, including in sparse checkouts."""
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "ci"))
from test_changed_ratchets import CommandCase, HEADER, HEADER_PATH, ROOT, WEB, WEB_TS, placement
from ui_governance import discovery, registry, slots


class CatalogTests(unittest.TestCase):
    def test_all_declared_sources_are_included(self):
        catalog = slots.local()
        paths = {part for entry in catalog.entries for part in entry if discovery.production(part)}
        self.assertEqual(catalog.source_paths, paths)

    def test_catalog_without_web_includes_placement_bindings(self):
        path = "apple/Placement.swift"
        row = dict(client="apple", surface="header", adapter="swift",
                   binding={path: {"bindings": ["headerPlacements"]}})
        self.assertEqual(slots.Catalog(json.dumps({"slots": [row]})).source_paths, {path})


class SlotSourceTests(CommandCase):
    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def register(self, *paths):
        data = json.loads((self.repo / slots.PATH).read_bytes())
        data["slots"].append(dict(client="web", surface="toolbar", adapter="react",
                                  binding={path: {"containers": ["Demo"]} for path in paths}))
        self.write(slots.PATH, json.dumps(data))

    def test_rejects_noncanonical_and_test_paths_before_lookup(self):
        fixture = "web/src/__tests__/Demo.tsx"
        self.write(fixture, "export function Demo() { return null }")
        paths = ("", "  ", fixture, "web/src/ /Demo.tsx", "web/src/views/../views/Demo.tsx", "web/src//views/Demo.tsx",
                 "web/src/./views/Demo.tsx", "web/src/views\\Demo.tsx", "docs/Demo.tsx")
        self.register(*paths)
        self.commit("Register invalid host paths")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for path in paths:
            with self.subTest(path=path):
                self.assertIn(f"invalid slot source path {path!r}", error)

    def test_missing_host_fails_on_registration(self):
        absent = "web/src/views/Absent.tsx"
        self.register(absent)
        self.commit("Register a missing source without editing any client")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(f"{absent}: missing or empty slot source", error)

    def test_missing_web_header_child_fails_on_registration(self):
        child = "web/src/views/chat/MissingChild.tsx"
        data = json.loads((self.repo / slots.PATH).read_bytes())
        header = next(row["binding"] for row in data["slots"] if "container" in row["binding"])
        header["bindings"]["children"].append(child)
        self.write(slots.PATH, json.dumps(data))
        self.commit("Register a missing child in the Web header graph")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(f"{child}: missing or empty slot source", error)

    def test_registration_checks_the_merge_when_main_removed_the_host(self):
        self.register(WEB)
        self.commit("Register an existing host")
        self.assertEqual(self.ui()[0], 0)
        self.on_main(lambda: (self.repo / WEB).unlink())
        self.assertIn(f"{WEB}: missing or empty slot source", self.ui()[2])

    def test_copy_and_style_edits_pass_but_empty_or_deleted_hosts_fail(self):
        path = "apple/PersonaWatch/WatchMeetingViews.swift"
        self.on_main(lambda: self.write(path, 'struct WatchMinutesList { var body: some View { Text("One") } }'))
        self.git("merge", "-q", "main")
        self.write(path, 'struct WatchMinutesList { var body: some View { Text("Two").padding() } }')
        self.commit("Change copy and spacing")
        self.assertEqual(self.ui()[0], 0)
        for content in ("", "  \n", None):
            with self.subTest(content=content):
                if content is None:
                    (self.repo / path).unlink()
                else:
                    self.write(path, content)
                self.commit("Remove host content without editing the catalog")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn(f"{path}: missing or empty slot source", error)

    def test_new_host_registered_in_same_change_survives_sparse_checkout(self):
        path = "apple/PersonaWatch/Status.swift"
        data = json.loads((self.repo / slots.PATH).read_bytes())
        data["slots"].append(dict(client="watchos", surface="status", adapter="swift",
                                  binding={path: {"containers": ["Status"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.write(path, 'struct Status: View { var body: some View { Text("Ready") } }')
        self.commit("Register a new host with its source")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
        self.assertFalse((self.repo / path).exists())
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)


OLD = "apple/PersonaWatch/Actions.swift"
NEW = "apple/PersonaWatch/Shell/Actions.swift"
SOURCE = 'struct Actions { func menu() { Button(action: share) { Text("Share") } } }'
MOVE = {"from": OLD, "to": NEW}


def catalog(path, moves=None, **changes):
    row = dict(client="watchos", surface="toolbar", adapter="swiftui",
               binding={path: {"containers": ["Actions"], "builders": ["menu"]}})
    data = {"slots": [{**row, **changes}]}
    if moves is not None:
        data["migrations"] = moves
    return json.dumps(data)


class MigrationContractTests(unittest.TestCase):
    def test_old_catalog_needs_no_migrations_and_a_declaration_alone_grants_nothing(self):
        rows = json.loads((ROOT / slots.PATH).read_bytes())["slots"]
        legacy = slots.Catalog(json.dumps({"slots": rows}))
        self.assertEqual(legacy.migrations, {})
        self.assertEqual(legacy.source_paths, slots.local().source_paths)
        self.assertEqual(legacy.losses(legacy), [])
        original = slots.Catalog(catalog(OLD))
        candidate = slots.Catalog(catalog(NEW, [MOVE]))
        self.assertIn("removed managed slot", str(original.losses(candidate)))
        self.assertEqual(candidate.losses(candidate), [])
        reused = slots.Catalog(catalog(NEW, [MOVE], binding={NEW: {"containers": ["Actions"]}}))
        self.assertIn("builders / menu", str(candidate.losses(reused)))
        self.assertEqual(candidate.losses(slots.Catalog(catalog(NEW))), [])

    def test_malformed_overlapping_or_unregistered_endpoints(self):
        for moves in ({}, [None], [{"from": OLD}], [{**MOVE, "reason": "skip"}],
                      [{**MOVE, "from": NEW}], [MOVE, MOVE],
                      [MOVE, {"from": OLD, "to": "apple/Other.swift"}],
                      [MOVE, {"from": "apple/Other.swift", "to": NEW}],
                      [MOVE, {"from": NEW, "to": OLD}], [{**MOVE, "to": "apple/Absent.swift"}]):
            with self.subTest(moves=moves), self.assertRaisesRegex(ValueError, "migration"):
                slots.Catalog(catalog(NEW, moves))

    def test_must_preserve_every_role_and_its_scope(self):
        original = slots.Catalog(catalog(OLD))
        for changes in ({"client": "ios"}, {"surface": "menu"}, {"adapter": "appkit"},
                        {"binding": {NEW: {"containers": ["Actions"]}}},
                        {"binding": {NEW: {"builders": ["Actions"], "containers": ["menu"]}}},
                        {"binding": {NEW: {"containers": ["Actions"], "builders": ["menu", "other"]}}}):
            with self.subTest(changes=changes):
                candidate = slots.Catalog(catalog(NEW, [MOVE], **changes))
                errors = original.losses(candidate, before={OLD: SOURCE.encode()}, after={NEW: SOURCE.encode()})
                self.assertIn("changes managed roles or bindings", str(errors))
                self.assertIn("removed managed slot", str(errors))

    def test_native_placement_and_web_graph_deletions_are_still_losses(self):
        text = (ROOT / slots.PATH).read_text(encoding="utf-8")
        original = slots.Catalog(text)
        for name in ("headerPlacements", "ChatHeaderActionItem", "offeredHeaderActions"):
            with self.subTest(name=name):
                changed = slots.Catalog(text.replace(name, "unrelated"))
                self.assertIn(name, str(original.losses(changed)))

    def test_a_valid_pair_cannot_pay_for_an_unrelated_deletion(self):
        other = "apple/PersonaWatch/Other.swift"
        original = slots.Catalog(catalog(OLD, binding={
            OLD: {"containers": ["Actions"], "builders": ["menu"]}, other: {"bindings": ["Row"]}}))
        candidate = slots.Catalog(catalog(NEW, [MOVE]))
        error, = original.losses(candidate, before={OLD: SOURCE.encode()}, after={NEW: SOURCE.encode()})
        self.assertIn(other, error)

    def test_unknown_source_and_already_registered_destination(self):
        original = slots.Catalog(catalog(OLD, binding={
            OLD: {"containers": ["Actions"], "builders": ["menu"]},
            NEW: {"containers": ["Actions"], "builders": ["menu"]}}))
        for move in (MOVE, {**MOVE, "from": "apple/Missing.swift"}):
            with self.subTest(move=move):
                candidate = slots.Catalog(catalog(NEW, [move]))
                errors = original.losses(candidate, before={OLD: SOURCE.encode()}, after={NEW: SOURCE.encode()})
                self.assertIn("registered source and a fresh destination", str(errors))
                self.assertIn(OLD, str(errors))


# A ChatView move carries the page and active conversation bindings along with the header, and every other name the
# registry binds on ChatView (the composer's since #33911), so these tests stay about the header.
CHAT_HOST = HEADER + " function ActiveChatView() { const page = <Header />; return page; }" + "".join(
    f" {name};" for name in sorted({name for group in slots.local().roles.get(HEADER_PATH, {}).values() for name in group}))


class MigrationTests(CommandCase):
    def seed(self, path=OLD, source=SOURCE, data=None):
        def install():
            if data:
                self.write(slots.PATH, data)
            self.write(path, source)
        self.on_main(install)
        self.git("merge", "-q", "main")
        (self.repo / path).unlink()

    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def move_host(self, old, new, source):
        text = (self.repo / slots.PATH).read_text(encoding="utf-8")
        data = json.loads(text.replace(json.dumps(old), json.dumps(new)))
        data["migrations"] = [{"from": old, "to": new}]
        self.write(slots.PATH, json.dumps(data))
        self.write(new, source)
        self.commit("Move the registered host and its bindings")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)

    def test_html_roles_are_element_ids_only(self):
        old, new = "browser-extension/popup.html", "browser-extension/shell/popup.html"
        source = (ROOT / old).read_text(encoding="utf-8")
        self.seed(old, source)
        self.move_host(old, new, source.replace('id="pick-element-btn"', "id='pick-element-btn'"))
        for attr in ('id="pick-element-btn-extra"', 'class="pick-element-btn"'):
            self.write(new, source.replace('id="pick-element-btn"', attr) + '<!-- <button id="pick-element-btn"> -->')
            self.commit("Remove a required popup id")
            self.assertIn("missing source bindings ['pick-element-btn']", self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_shell_header_and_caller_move_once_and_keep_distinct_surfaces(self):
        old, new = "web/src/views/PersonaAssistant.tsx", "web/src/views/AssistantShell.tsx"
        source = '''import {ChatView} from "./chat/ChatView";
            function Starter() { return <header><ShellHeaderSlots end={<button onClick={share} />} /></header> }
            function Pane() { return <ChatView headerActions={<button onClick={publish} />} /> }'''
        self.on_main(lambda: self.write(HEADER_PATH, HEADER))
        self.seed(old, source)
        self.move_host(old, new, source)
        for action in ("share", "publish"):
            self.write(new, source.replace(action, "other"))
            self.commit("Change a supplied action during the move")
            self.assertIn("migration loses", self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_cross_directory_move_resolves_the_same_child_and_checks_its_actions(self):
        child = "web/src/views/chat/Tools.tsx"
        tools = "export default function Tools() { return <button onClick={share} /> }"
        source = 'import Tools from "./Tools";' + CHAT_HOST.replace("</header>", "<Tools /></header>")
        new = "web/src/views/chat/shell/ChatView.tsx"
        self.on_main(lambda: self.write(child, tools))
        self.seed(HEADER_PATH, source)
        self.move_host(HEADER_PATH, new, source.replace("./Tools", "../Tools"))
        extra = "<><button onClick={share} /><button onClick={publish} /></>"
        for button, message in (("null", "migration loses"), (extra, "publish")):
            self.write(child, tools.replace("<button onClick={share} />", button))
            self.commit("Change a nested control while moving its parent")
            self.assertIn(message, self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_renamed_host_preserves_supplied_actions_and_checks_later_callers(self):
        caller = "web/src/views/tasks/TaskSessionPane.tsx"
        source = ('import Panel, {Header as Bar} from "../chat/ChatView";'
                  'function TaskPane() { return <><Bar actions={<button onClick={share} />} />'
                  '<Panel headerActions={<button onClick={save} />} /></> }')
        new = "web/src/views/chat/AssistantShell.tsx"
        updated = source.replace("chat/ChatView", "chat/AssistantShell")
        self.on_main(lambda: self.write(caller, source))
        self.seed(HEADER_PATH, CHAT_HOST)
        self.write(caller, updated)
        self.move_host(HEADER_PATH, new, CHAT_HOST)
        renamed = self.git("rev-parse", "HEAD")
        for action in ("share", "save"):
            self.write(caller, updated.replace("<button onClick={" + action + "} />", "null"))
            self.commit("Drop a supplied action during the rename")
            self.assertIn("migration loses", self.ui()[2])

        # A later edit outside the registered callers still reaches the renamed host.
        self.git("branch", "-f", "main", renamed)
        self.write(caller, updated)
        self.write("web/src/views/Another.tsx", updated.replace("../chat", "./chat"))
        self.commit("Expose the existing action on a new caller")
        self.assertIn("toolbar from web/src/views/Another.tsx", self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_callers_follow_a_moved_header_only_through_the_new_import(self):
        caller = "web/src/views/tasks/TaskSessionPane.tsx"
        source = ('import {Header} from "../chat/ChatView";'
                  'function TaskPane() { return <Header actions={<button onClick={share} />} /> }')
        header = CHAT_HOST.replace("</header>", "<button onClick={publish} /></header>")
        self.on_main(lambda: self.write(caller, source))
        self.seed(HEADER_PATH, header)
        self.write(caller, source.replace("chat/ChatView", "chat/shell/ChatView"))
        self.move_host(HEADER_PATH, "web/src/views/chat/shell/ChatView.tsx", header)
        self.write(caller, source)
        self.commit("Leave a caller pointing to the retired path")
        self.assertIn("migration loses", self.ui()[2])

    def test_move_a_real_action_in_a_sparse_merge_then_drop_the_record(self):
        self.seed(data=catalog(OLD))
        self.write(slots.PATH, catalog(NEW, [MOVE]))
        self.write(NEW, SOURCE.replace("Share", "Share now"))
        self.commit("Move a watch menu without changing the action")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
        self.assertFalse((self.repo / NEW).exists())
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        self.git("sparse-checkout", "disable")
        self.git("branch", "-f", "main", "HEAD")
        self.write(slots.PATH, catalog(NEW))
        self.commit("Remove the consumed migration")
        self.assertEqual(self.ui()[0], 0)
        (self.repo / NEW).unlink()
        self.commit("Remove the new source")
        self.assertIn(f"{NEW}: missing or empty", self.ui()[2])

    def test_undeclared_move_and_missing_roles_or_controls_fail(self):
        self.seed(data=catalog(OLD))
        self.write(NEW, SOURCE)
        self.write(slots.PATH, catalog(NEW))
        self.commit("Omit the move")
        self.assertIn("removed managed slot", self.ui()[2])
        self.write(slots.PATH, catalog(NEW, [MOVE]))
        for source, message in (("// Actions menu\nstruct Other {}", "missing source bindings"),
                                ('let hint = "Actions menu"', "missing source bindings"),
                                ("struct Actions { func menu() {} }", "migration loses"),
                                (SOURCE.replace("share", "publish"), "publish"),
                                (SOURCE + "\nButton(action: publish) {}", "publish")):
            with self.subTest(source=source):
                self.write(NEW, source)
                self.commit("Change a managed binding during a move")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn(message, error)

    def test_nonproduction_missing_and_empty_destinations(self):
        self.seed(data=catalog(OLD))
        for dest, content in (("apple/Tests/Actions.swift", SOURCE), ("apple/../Actions.swift", None),
                              (NEW, None), (NEW, ""), (NEW, "  \n")):
            with self.subTest(dest=dest, content=content):
                self.write(slots.PATH, catalog(dest, [{**MOVE, "to": dest}]))
                if content is not None:
                    self.write(dest, content)
                self.commit("Declare a move without a production host")
                code, _, error = self.ui()
                self.assertEqual(code, 1, error)
                self.assertIn("missing or empty" if dest == NEW else "invalid slot source path", error)
                self.assertIn(dest, error)

    def test_a_copy_or_symlink_does_not_prove_a_move(self):
        self.seed(data=catalog(OLD))
        self.write(OLD, SOURCE)
        self.write(NEW, SOURCE)
        self.write(slots.PATH, catalog(NEW, [MOVE]))
        self.commit("Copy a host without retiring the original")
        self.assertIn("expected a source move", self.ui()[2])
        (self.repo / OLD).unlink()
        (self.repo / NEW).unlink()
        (self.repo / NEW).symlink_to("Actions.menu")
        self.commit("Substitute a symlink for the new host")
        self.assertIn("requires regular files", self.ui()[2])

    def test_hidden_placement_still_needs_the_same_local_and_wire_identity(self):
        def declarations(path, moves=None):
            return catalog(path, moves, client="apple", binding={path: {"bindings": ["headerPlacements"]}})
        source = """enum ConversationHeaderPlacement {
            case share = "core/conversation.share"
            var defaultVisibility: Visibility { switch self { case .share: .hidden } }
        }"""
        self.seed(source=source, data=declarations(OLD))
        self.write(NEW, source)
        self.write(slots.PATH, declarations(NEW, [MOVE]))
        self.commit("Move a hidden header placement")
        code, _, error = self.ui()
        self.assertEqual(code, 0, error)
        for changed in (source.replace("core/conversation.share", "core/conversation.other"),
                        source.replace(".hidden", ".pinned"), source.replace("case share", "case another")):
            self.write(NEW, changed)
            self.commit("Change the binding while moving the declaration")
            self.assertIn("migration changes header placement bindings", self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_web_header_moves_with_its_controls_and_keeps_the_anchor(self):
        new = "web/src/views/chat/Shell/ChatView.tsx"
        source = CHAT_HOST.replace("</header>", '<button onClick={share} /></header>')
        self.seed(HEADER_PATH, source)
        self.move_host(HEADER_PATH, new, source)
        self.write(new, CHAT_HOST)
        self.commit("Drop the button during the move")
        self.assertIn("migration loses", self.ui()[2])
        self.write(new, CHAT_HOST.replace(HEADER, "function Header() { return null }"))
        self.commit("Lose the header slot")
        self.assertIn("header action slot not found", self.ui()[2])

    def test_path_specific_guards_must_survive_removal_of_the_move_record(self):
        old = "apple/Mac/Sources/PersonaMac/StatusMenu.swift"
        new = "apple/Mac/Sources/PersonaMac/Shell/StatusMenu.swift"
        self.seed(old, data=catalog(old, client="macos"))
        self.write(new, SOURCE)
        self.write(slots.PATH, catalog(new, [{"from": old, "to": new}], client="macos"))
        self.commit("Move a host selected by path")
        self.assertIn("path-specific host guard", self.ui()[2])

    def test_migration_keeps_scoped_defaults_even_when_both_registries_agree(self):
        def seed():
            self.write(OLD, SOURCE)
            self.write(slots.PATH, catalog(OLD))
            for path in placement.parity_paths(ROOT) | {registry.PROJECTIONS}:
                self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.on_main(seed)
        self.git("merge", "-q", "main")
        (self.repo / OLD).unlink()
        self.write(NEW, SOURCE)
        self.write(slots.PATH, catalog(NEW, [MOVE]))
        for path, old, new in (
                (placement.parity.CATALOG + "recommendation_navigation.go", '"core/navigation.theme", pinned',
                 '"core/navigation.theme", hidden'),
                ("web/src/views/sidebar-placements.ts", '[NAV_THEME]: { defaultVisibility: "pinned"',
                 '[NAV_THEME]: { defaultVisibility: "hidden"'),
                (registry.PROJECTIONS, "core/navigation.theme=pinned", "core/navigation.theme=hidden")):
            text = (ROOT / path).read_text(encoding="utf-8")
            self.assertIn(old, text)
            self.write(path, text.replace(old, new))
        self.commit("Lower the default while moving a host")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("core/navigation.theme: migration changes placement", error)

        web = placement.parity.WEB
        surface = 'protectedSurface("core/composer.input-and-delivery")'
        text = (ROOT / web).read_text(encoding="utf-8")
        self.assertIn(surface, text)
        self.write(web, text.replace(surface, 'surface("core/composer.input-and-delivery")'))
        self.commit("Drop a host protection during the move")
        self.assertIn("loses a protected entry or its protection", self.ui()[2])
