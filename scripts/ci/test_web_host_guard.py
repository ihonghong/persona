"""Conversation header entry ratchet, including the lazy mount from #31234."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
from ui_governance import slots, web_host_guard as guard


ROOT = Path(__file__).resolve().parents[2]
CHAT = "web/src/views/chat/"
HOST = CHAT + "ChatView.tsx"
WEB = slots.local().web
BINDING = WEB["bindings"]["placements"]
ANCHOR = '<ChatHeaderActions actions={toolbar} />'
CHILD = CHAT + "Shell.tsx"
TYPESCRIPT = ROOT / "web/node_modules/typescript/lib/typescript.js"


def header(slot="", declarations="", imports=""):
    return f'''{imports}
        function Header() {{
          {declarations}
          return <header><div>{ANCHOR}{slot}</div>
            {{menu.anchor && <Menu anchor={{menu.anchor}} items={{items}} />}}
          </header>;
        }}'''


class CounterTests(unittest.TestCase):
    def test_popup_only_allows_known_unchecked_preference_inputs(self):
        path = "browser-extension/popup.html"
        checkbox = '<input id="toggle-context-menus" class="toggle-input" type="checkbox" />'
        self.assertFalse(guard.discovery.system_entries(path, '<details id="page-tools">' + checkbox + '</details>'))
        self.assertTrue(guard.discovery.system_entries("browser-extension/other.html", checkbox))
        for html in (checkbox.replace('context-menus', 'export'), checkbox.replace('/>', 'checked />'),
                     checkbox.replace('/>', 'onchange="launch()" />'), '<button id="toggle-context-menus">Run</button>'):
            self.assertTrue(guard.discovery.system_entries(path, html))

    def test_tightening_cannot_pay_for_an_extra_copy_or_a_promotion(self):
        shown = guard.Entry("toolbar", "Foo", False, HOST, 3)
        gated = guard.Entry("toolbar", "Foo", True, HOST, 90)
        self.assertFalse(guard.violations([shown], [gated]))
        self.assertEqual(len(guard.violations([shown], [gated, gated])), 1)
        self.assertEqual(len(guard.violations([shown, gated], [shown, shown])), 1)


@unittest.skipUnless(TYPESCRIPT.is_file(), "requires npm ci in web (the scripts-only lane has no Web install)")
class WebHostTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.parse = staticmethod(cls.enterClassContext(guard.parser()))

    def check(self, before, after, *expected):
        candidate = {**before, **after}
        failures = guard.violations(guard.snapshot(lambda paths: before, self.parse, after),
                                    guard.snapshot(lambda paths: candidate, self.parse, after))
        self.assertEqual(len(failures), len(expected), failures)
        for name in expected:
            self.assertIn(name, "\n".join(failures))

    def test_unregistered_core_surfaces_and_action_changes(self):
        path = CHAT + "Composer.tsx"
        for before, after in [
            ("", (ROOT / (CHAT + "FollowUpModeToggle.tsx")).read_text(encoding="utf-8")),
            ("", "const view = <FeatureToggle />"),
            ("", "const view = <a href='/new' />"),
            ("", "const view = <SyncBadge />"),
            ("", "const view = <MenuItem onSelect={extra} />"),
            ("", "const view = <input type='checkbox' onChange={setMode} />"),
            ("", "const actions = [{id:'open', run}]"),
            ("", "if (ready) rows.push({key:'inspect', onSelect: open})"),
            ("", "const tools = [Launch, Export]"),
            ("", "const tools = [makeAction('new')]"),
            ("", "const filters = ['all', 'unread']"),
            ("", "const view = <select><option value='assigned'>Mine</option></select>"),
            ("const v = compact && <Button onClick={run} />", "const v = (compact || wide) && <Button onClick={run} />"),
            ("const v = <Menu items={visible} />", "const v = <Menu items={raw} />"),
            ("const actions = [{id:'x', hosts:['web']}]", "const actions = [{id:'x', hosts:['web','watchos']}]"),
            ("const v = <Button id='x' onClick={run} />", "const v = <Button id='x' onClick={launch} />"),
            ("const v = <Button slot='more' />", "const v = <Button slot='toolbar' />"),
            ("const v = <Menu items={actions.filter(visible)} />", "const v = <Menu items={actions} />"),
            ("return ordered", "return ordered.concat(extra)"),
            ("return ordered", "return [...ordered, ...extra]"),
            ("const actions = [{id: 'mode', visible: compact}]", "const actions = [{id: 'mode', visible: true}]"),
        ]:
            with self.subTest(after=after[:90]):
                self.assertTrue(self.page_diff({path: before}, {path: after}))

    def page_diff(self, before, after):
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        old, filters = guard.page_entries(before, self.parse, owners, catalog)
        new, kept = guard.page_entries(after, self.parse, owners, catalog)
        return guard.violations(old, new) or filters - kept

    def test_banner_registration_needs_the_registry_and_both_hidden_defaults(self):
        files = {path: (ROOT / path).read_text(encoding="utf-8") for path in (guard.CHROME, guard.parity.WEB)}
        entry = "core/conversation.leader-timeline"
        self.assertEqual(guard.banner_placements(lambda paths: files, self.parse).get("showLeaderTimeline"),
                         (entry, "CONVERSATION_LEADER_TIMELINE"))
        for path, old, new in (
            (guard.parity.WEB, entry, "core/conversation.other"),
            (guard.CHROME, "showLeaderTimeline: false", "showLeaderTimeline: true"),
            (guard.CHROME, 'defaultVisibility: "hidden"', 'defaultVisibility: "pinned"'),
            (guard.CHROME, "shown(CONVERSATION_LEADER_TIMELINE)", "shown(CONVERSATION_GOAL_BAR)"),
        ):
            with self.subTest(old=old):
                changed = {**files, path: files[path].replace(old, new)}
                self.assertNotIn("showLeaderTimeline", guard.banner_placements(lambda paths: changed, self.parse))

    def test_banner_slots_count_passive_strips_and_keep_the_transcript_separate(self):
        frame = CHAT + "ConversationFrame.tsx"
        source = (ROOT / frame).read_text(encoding="utf-8")
        for replacement in ("<ReleaseNotice />", "{active && <SyncStrip />}", "<div>New banner</div>"):
            with self.subTest(replacement=replacement):
                changed = source.replace("{children}", "{children}" + replacement)
                self.assertIn("conversation-banners", str(self.page_diff({frame: source}, {frame: changed})))
        for removed in ("leaderView && ", "(embedded || !leaderView.barHidden) && ", "chromePlacements.showRelationBar && "):
            with self.subTest(removed=removed):
                self.assertTrue(self.page_diff({frame: source}, {frame: source.replace(removed, "")}))
        page = header() + 'const page = <div><Header />%s<div data-chat-pane>%s</div></div>'
        before = {HOST: page % ('<aside title="Info">Info</aside>', "")}
        after = {HOST: page % ('<aside className="compact" title="Details">Details</aside>', "<Paragraph />")}
        self.assertFalse(self.page_diff(before, after))
        self.assertTrue(self.page_diff(before, {HOST: page % ("<aside>Info</aside><Extra />", "")}))

    def test_banner_conjunctions_do_not_split_alternatives_or_negations(self):
        frame = CHAT + "ConversationFrame.tsx"
        source = 'export function ConversationFrame() { return %s && <Notice /> }'
        before = {frame: source % "enabled && !(busy && locked) && (embedded || !hidden)"}
        stricter = source % "((embedded || !hidden) && enabled) && hasItems && !(busy && locked)"
        self.assertFalse(self.page_diff(before, {frame: stricter}))
        for exposed in ("enabled && !(busy && locked) && (embedded || !hidden || ready)",
                        "enabled && !(busy && locked && ready) && (embedded || !hidden)",
                        "enabled || !(busy && locked) && (embedded || !hidden)"):
            with self.subTest(exposed=exposed):
                self.assertTrue(self.page_diff(before, {frame: source % exposed}))

    def test_frame_keeps_visibility_inherited_from_its_mount(self):
        frame = CHAT + "ConversationFrame.tsx"
        page = header(imports='import { ConversationFrame } from "./ConversationFrame";')
        page += 'const page = %s<ConversationFrame />;'
        source = 'export function ConversationFrame() { return enabled && <Notice /> }'
        before = {HOST: page % "!embedded && ", frame: source}
        after = {HOST: page % "", frame: source}
        self.assertIn("conversation-banners", str(self.page_diff(before, after)))

    def test_workbench_selects_one_registered_preview_without_exempting_its_scene(self):
        path = "web/src/views/settings-v2/layout-workbench/preview/scenes/ChatScene.tsx"
        registry = (ROOT / guard.parity.WEB).read_text(encoding="utf-8")
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        source = (ROOT / path).read_text(encoding="utf-8")
        start = source.index("{shown(chromeLeaderTimeline) &&")
        end = source.index("</button>", start) + len("</button>")
        end = source.index(")}", end) + 2
        choice = source[start:end]

        def compare(old, new, live=registry):
            prior = {path: old}
            base, _ = guard.page_entries(prior, self.parse, owners, catalog)
            head, _ = guard.page_entries({path: new}, self.parse, owners, catalog,
                                         lambda paths: {guard.parity.WEB: live} if guard.parity.WEB in paths else {}, prior)
            return guard.violations(base, head)

        before = source.replace(choice, "")
        self.assertEqual(compare(before, source), [])
        self.assertTrue(compare(before, source, registry.replace("core/conversation.leader-timeline", "unknown")))
        self.assertTrue(compare(source, source.replace(choice, choice * 2)))
        for edit in (choice.replace("pickItem(", "launch("), choice.replace("shown(chromeLeaderTimeline)", "true"),
                     choice.replace("shown(chromeLeaderTimeline)", "shown(chromeGoalBar)"),
                     choice.replace('type="button"', 'type="button" onMouseDown={launch}'),
                     choice.replace('chrome", "core/conversation.leader-timeline', 'chrome", "other'),
                     choice + "<button onClick={publish} />"):
            with self.subTest(edit=edit[:90]):
                self.assertTrue(compare(before, source.replace(choice, edit)))

    def test_declared_script_owners_have_live_actions(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        for path, roles in catalog.roles.items():
            if slots.native_source(path) or not path.endswith(guard.discovery.SCRIPTS):
                continue
            with self.subTest(path=path):
                entries, _ = guard.page_entries({path: (ROOT / path).read_text(encoding="utf-8")}, self.parse, owners, catalog)
                surfaces = {entry.surface for entry in entries}
                for name in set.union(*roles.values()):
                    self.assertIn(catalog.location(path, name), surfaces)

    def test_conversation_marks_keep_their_projection_and_multiplicity(self):
        path = "web/src/views/ConversationRowDecorations.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        icon = '<Icon name="target" size={11} stroke={1.9} />'
        self.assertEqual(source.count(icon), 1)
        for replacement in (icon + icon, icon + "<PrioritySignal />"):
            with self.subTest(replacement=replacement):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(icon, replacement)}))
        for removed in ("rowDisplay.directionBadge && ", "data-ui-placement={NAV_CONVERSATION_ROW_DIRECTION_BADGE}"):
            with self.subTest(removed=removed):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(removed, "")}))
        restyled = source.replace(icon, '<Icon name="flag" size={14} className="new" />')
        restyled = restyled.replace('t("sidebar.direction_badge")', 't("new.label")')
        self.assertFalse(self.page_diff({path: source}, {path: restyled}))

    def test_conversation_row_callers_still_reject_bare_marks(self):
        for path in ("web/src/views/SidebarRows.tsx", "web/src/views/assistant/AllChatsPopover.tsx"):
            source = (ROOT / path).read_text(encoding="utf-8")
            anchor = "{renderConversationRowDecorations("
            self.assertEqual(source.count(anchor), 1)
            for mark in ('<Icon name="target" />', '<PrioritySignal />'):
                with self.subTest(path=path, mark=mark):
                    edited = source.replace(anchor, mark + anchor)
                    self.assertIn("conversation-row", str(self.page_diff({path: source}, {path: edited})))
            restyled = source.replace(anchor, '<span className="new" />' + anchor)
            self.assertFalse(self.page_diff({path: source}, {path: restyled}))

    def test_search_and_button_artwork_are_outside_the_conversation_row(self):
        path = "web/src/views/assistant/AllChatsPopover.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        edited = source.replace('<Icon name="search"', '<Icon name="hint" /><Icon name="search"')
        edited = edited.replace('<Icon name="list"', '<Icon name="other" /><Icon name="list"')
        self.assertNotEqual(source, edited)
        self.assertFalse(self.page_diff({path: source}, {path: edited}))
        path = "web/src/views/SidebarRows.tsx"
        row = '''function SessionRow() { return <a>{title}%s<button onClick={open}>%s</button></a> }
                 function NavRow() { const link = <a>%s{title}</a>; return link }'''
        icon = '<Icon name="sparkle" />'
        self.assertFalse(self.page_diff({path: row % ("", "", "")},
                                        {path: row % ("<span aria-hidden>" + icon + "</span>", icon, icon)}))

    def test_busy_follow_up_beside_stop_32579(self):
        path = CHAT + "Composer.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        stop = "{showStop && <StopButton stopping={stopping} onStop={onStop!} />}"
        self.assertEqual(source.count(stop), 1)
        toggle = "{followUpMode && !editor && !blocked && !disabled && <FollowUpModeToggle {...followUpMode} />}"
        changed = source.replace(stop, toggle + stop)
        child = CHAT + "FollowUpModeToggle.tsx"
        self.check({HOST: header(), path: source, child: (ROOT / child).read_text(encoding="utf-8")},
                   {path: changed}, "core/composer.follow-up-mode")
        self.assertIn("FollowUpModeToggle", str(self.page_diff({path: source}, {path: changed})))

    def test_production_bindings_and_ordering_bypasses(self):
        for path, old, new, expected in (
            ("web/src/views/worktree-actions-placements.ts", "[...ordered, ...notes]",
             "[...ordered, ...items, ...notes]", "after ordering"),
            (CHAT + "message-process-blocks-placements.ts", "id === MESSAGE_ANSWER_BODY",
             "id === MESSAGE_ANSWER_BODY || id === MESSAGE_THINKING_BLOCK", "fullOrder.filter"),
            ("web/src/views/inbox/InboxBar.tsx", "onClick={menu.open}", "onClick={exportAll}", "page-toolbar"),
            ("web/src/views/inbox/InboxList.tsx", "markFromRow(it, !done)", "exportItem(it)", "row-actions"),
            ("web/src/views/ConversationRowDecorations.tsx", "data-direction-indicator",
             "onClick={openDirection} data-direction-indicator", "conversation-row/react/bindings/renderConversationRowDecorations"),
            ("web/src/views/SidebarRows.tsx", "{renderConversationRowDecorations(",
             "<span onClick={openDirection} />{renderConversationRowDecorations(", "row-actions/react/bindings/link"),
            ("web/src/views/assistant/AllChatsPopover.tsx", "{renderConversationRowDecorations(",
             "<span onClick={openDirection} />{renderConversationRowDecorations(", "row-actions/react/bindings/AllChatsPopover"),
            ("web/src/views/AgentRowMenu.tsx", "onSelect: () => onRename(s)", "onSelect: null", "context-menu"),
            ("web/src/views/extensions/ExtensionPlaces.tsx", "onLinkClick(e, to)", "exportCard(e, to)", "bindings/head"),
            ("desktop/src/live.ts", 'action: "hang-up"', 'action: "share"', "liveMenu"),
            ("desktop/src/island.ts", '"pause-recording"', '"start-recording"', "LIVE_ACTIONS"),
            ("desktop/src/main.ts", "}, liveAction);", "}, dispatch);", "installTray"),
            ("browser-extension/background.js", "id: DISABLE_SITE_MENU_ID", 'id: "share"', "registerContextMenu"),
            ("browser-extension/popup.js", "saveInPageHotkeys(toggleInPageHotkeys.checked)",
             "saveOther(toggleInPageHotkeys.checked)", "toggleInPageHotkeys"),
        ):
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                failures = self.page_diff({path: source}, {path: source.replace(old, new, 1)})
                self.assertIn(expected, str(failures))

    def test_extension_preferences_can_only_tighten(self):
        path = "browser-extension/lib/storage.js"
        for key in ("showSelectionButton", "annotateEnabled", "inPageHotkeys", "contextMenusEnabled"):
            def state(value):
                return {path: f"function readState() {{ return {{ {key}: {value} }}; }}"}
            saved = f"raw[STORAGE_KEYS.{key}]"
            enabled = state(saved + " !== false")
            opt_in = state(saved + " === true")
            with self.subTest(key=key):
                self.assertFalse(self.page_diff(enabled, opt_in))
                self.assertFalse(self.page_diff({}, opt_in))
                self.assertIn(key, str(self.page_diff(enabled, state("true"))))
                for relaxed in (enabled, state("true"), state("raw[STORAGE_KEYS.other] === true")):
                    self.assertIn(key, str(self.page_diff(opt_in, relaxed)))

    def test_popup_preference_saves_are_distinct_from_feature_actions(self):
        path = "browser-extension/popup.js"
        save = 'toggleContextMenus.addEventListener("change", () => saveContextMenusEnabled(toggleContextMenus.checked));'
        self.assertFalse(self.page_diff({}, {path: save}))
        refresh = '''toggleInPageHotkeys.addEventListener("change", async () => {
          await saveInPageHotkeys(toggleInPageHotkeys.checked);
          renderPageTools();
        });'''
        self.assertFalse(self.page_diff({}, {path: refresh}))
        for action in (save.replace("change", "click"), save.replace("saveContextMenusEnabled", "launch"),
                       save.replace(".checked", ".value"), refresh.replace("renderPageTools();", "exportAll();"),
                       refresh.replace("renderPageTools();", "if (ready) launch();")):
            self.assertTrue(self.page_diff({}, {path: action}))
        for file, code in (("content.js", 'document.createElement("button")'),
                           ("background.js", 'chrome.contextMenus.create({ id: "export" })')):
            self.assertTrue(self.page_diff({}, {"browser-extension/" + file: code}))

    def test_atomic_cosmetics_and_extracted_component_preserve_reachability(self):
        path = CHAT + "Panel.tsx"
        for action in ("confirm", "onCancel", "dismiss", "toggleExpanded", "copyText", "goBack", "retry",
                       "onSend", "stopGeneration", "onApprove", "pairDevice", "recover", "openSettings"):
            with self.subTest(action=action):
                self.assertFalse(self.page_diff({}, {path: f"const v = <button onClick={{{action}}} />"}))
        self.assertFalse(self.page_diff({}, {path: """const v = <><input value={name} onChange={edit} />
            <button onClick={() => navigator.clipboard.writeText(text)} /></>"""}))
        self.assertFalse(self.page_diff({}, {path: 'const v = <button onClick={() => copyText("constant")} />'}))
        self.assertTrue(self.page_diff({}, {path: 'const v = <button onClick={() => { launch(); clipboard.writeText(text) }} />'}))
        before = {path: 'const v = <IconButton icon="a" onClick={run} />'}
        after = {path: 'import {ExtraButton} from "./Extra"; const v = <ExtraButton />',
                 CHAT + "Extra.tsx": 'export const ExtraButton = () => <IconButton className="new" aria-label="Run" icon="b" onClick={run} />'}
        self.assertFalse(self.page_diff(before, after))
        self.assertTrue(self.page_diff(before, {**after, path: after[path].replace("<ExtraButton />", "<><ExtraButton /><ExtraButton /></>")}))

    def test_extract_from_a_registered_toolbar_without_changing_its_target(self):
        path = "web/src/views/inbox/InboxBar.tsx"
        button = '<IconButton icon="dots" onClick={menu.open} />'
        before = {path: 'function InboxBar() { return ' + button + ' }'}
        child = "web/src/views/inbox/Options.tsx"
        after = {path: 'import { Options } from "./Options"; function InboxBar() { return <Options /> }',
                 child: 'export function Options() { return ' + button.replace('dots', 'gear') + ' }'}
        self.assertFalse(self.page_diff(before, after))
        after[child] = after[child].replace("menu.open", "menu.export")
        self.assertTrue(self.page_diff(before, after))

    def test_replay_lazy_sibling_on_real_header_even_without_a_button(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        self.assertEqual(source.count(ANCHOR), 1)
        mount = '<Suspense fallback={null}><ChatWidthToggle /></Suspense>'
        lazy = 'const ChatWidthToggle = lazy(() => import("./ChatWidthToggle").then((m) => ({ default: m.ChatWidthToggle })));'
        self.check({HOST: source}, {
            HOST: lazy + "\n" + source.replace(ANCHOR, ANCHOR + mount),
            CHAT + "ChatWidthToggle.tsx": 'export function ChatWidthToggle() { return <span />; }',
        }, "ChatWidthToggle")

    def test_real_public_header_and_final_menu(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        for marker in ('headerSlot(Boolean(topCenter), "start")}>', '<EyebrowStack eyebrow={paneEyebrow}>',
                       ANCHOR, '{fixed.controls.has("panel-open-page") && chrome?.openPage}', '</header>'):
            with self.subTest(marker=marker):
                self.assertEqual(source.count(marker), 1)
                self.check({HOST: source}, {HOST: source.replace(marker, '<button id="extra" />' + marker)
                           if marker == '</header>' else source.replace(marker, marker + '<button id="extra" />')}, 'extra')
        for prop in ("actions={toolbar}", "items={items}"):
            self.check({HOST: source}, {HOST: source.replace(prop, prop.split("=")[0] + "={offeredHeaderActions}")},
                       "unfiltered offers")
        row = '{key: "new-row", onSelect: launch}'
        for edit in (source.replace('items={items}', 'items={items.concat([' + row + '])}'),
                     source.replace('const showMore =', 'items.push(' + row + '); const showMore =')):
            self.check({HOST: source}, {HOST: edit}, 'new-row')

    def test_web_chat_builders_reject_new_actions_and_ignore_copy_edits(self):
        for path, marker in [
            ("web/src/views/assistant/AssistantChat.tsx", "const items: MenuItem[] = ["),
            ("web/src/views/agent-menu-layout.ts", "const places = ["),
            ("web/src/views/agent-menu-layout.ts", "const top = ["),
            (CHAT + "SessionReviewMenuItem.tsx", "const items: ReviewItem[] = ["),
            (CHAT + "TimelineHighlightsMenuItem.tsx", "const items: HighlightsItem[] = ["),
            (CHAT + "ComposerPanel.tsx", 'const actions: Extract<Entry, { kind: "action" }>[] = ['),
        ]:
            with self.subTest(path=path, marker=marker):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertEqual(source.count(marker), 1)
                added = source.replace(marker, marker + '{ key: "future-tool", label: "Old", onSelect: go },')
                self.check({HOST: header(), path: source}, {path: added}, "future-tool")
                self.check({HOST: header(), path: added}, {path: added.replace('label: "Old"', 'label: "New"')})

    def test_real_composer_toolbar_rejects_an_extra_control(self):
        path = CHAT + "Composer.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        marker = "{composerPlacements.leadingPermission && leading}"
        self.assertEqual(source.count(marker), 1)
        added = source.replace(marker, marker + '<button id="future-tool" />')
        self.check({HOST: header(), path: source}, {path: added}, "future-tool")

    def test_real_header_copy_identifiers_and_local_controls(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        changed = source.replace('testId="chat-mark-read"', 'testId="renamed"')
        self.assertNotEqual(source, changed)
        changed = changed.replace('key: "info", label:', 'key: "info", testId: "new", label:')
        changed = changed.replace('items={items}', 'items={items.concat([])}')
        changed = changed.replace('</header>', '<EditDialog><button /></EditDialog><form><button /></form></header>')
        changed = changed.replace('<header ref={headerRef}', '<button /><header ref={headerRef}')
        self.check({HOST: source}, {HOST: changed})
        # The header graph ignores page siblings. The second layer checks them.
        self.assertTrue(self.page_diff({HOST: source}, {HOST: changed}))
        stable = '<Button id="fixed" testId="old" onClick={run}>Copy</Button>'
        self.check({HOST: header(stable)}, {HOST: header('<Button id="fixed" testId="new" onClick={save}>Save</Button>')}, "save")

    def test_shell_header_suppliers_and_message_action_builders(self):
        path = "web/src/views/AgentsPage.tsx"
        page = (ROOT / path).read_text(encoding="utf-8")
        before = {HOST: header(), path: page}
        for marker in ("end={<>", "</header>"):
            with self.subTest(marker=marker):
                changed = page.replace(marker, marker + "<Button />" if marker.startswith("end") else "<Button />" + marker)
                self.check(before, {path: changed}, "Button")
        self.check(before, {path: page.replace("{Directory &&", "<Button />{Directory &&")})
        path = CHAT + "MessageActions.tsx"
        source = (ROOT / path).read_text(encoding="utf-8")
        extra = 'out.push({key: "extra", onSelect: open});'
        self.check({HOST: header(), path: source}, {path: source.replace("return out;", extra + "return out;")}, "extra")

    def test_incremental_paths_cover_the_real_header_graph(self):
        loaded = set()

        def read(paths):
            files = {path: (ROOT / path).read_text(encoding="utf-8") for path in paths if (ROOT / path).is_file()}
            loaded.update(files)
            return files

        guard.snapshot(read, self.parse)
        self.assertEqual(loaded - set(WEB["builders"]["callers"]) - {HOST, BINDING, guard.parity.WEB},
                         WEB["bindings"]["renderers"].keys() | set(WEB["bindings"]["children"]) |
                         WEB["builders"]["arrays"].keys() |
                         (WEB["container"]["shellHeaders"].keys() - set(WEB["builders"]["callers"])))

    def test_fragments_conditions_and_duplicate_mounts(self):
        before = {HOST: header('<FooToggle />')}
        self.check(before, {HOST: header('''<React.Fragment><FooToggle />
          {ok && <React.Suspense fallback={null}>{flag ? <FooToggle /> : <Other />}</React.Suspense>}
        </React.Fragment>''')}, "FooToggle", "Other")
        self.check(before, {HOST: header('<Replacement />')}, "Replacement")
        self.check({HOST: header('<IconButton icon="first" />')},
                   {HOST: header('<IconButton icon="second" />')})
        self.check({HOST: header('<MenuItem key="copy" />')},
                   {HOST: header('<MenuItem key="move" />')}, "move")

    def test_only_child_changes_through_lazy_alias_and_barrel(self):
        before = {
            HOST: header('<Suspense><Tools /></Suspense>', imports='''
                const Tools = React.lazy(() => import("./tools").then(mod => ({default: mod.Panel})));'''),
            CHAT + "tools/index.ts": 'export { Shell as Panel } from "../Shell";',
            CHILD: 'export const Shell = () => <span />;',
        }
        self.check(before, {CHILD: '''export const Shell = () => <><IconButton icon="pin" />
            <div onClick={openPanel} /></>;'''}, "IconButton", "openPanel")

    def test_nested_reexport_and_reachable_component_only(self):
        before = {
            HOST: header('<Tools />', imports='import Tools from "./tools";'),
            CHAT + 'tools.ts': 'export {default} from "./Shell";',
            CHILD: '''import {Leaf} from "./parts";
                const Shell = () => <Leaf />; export default React.memo(Shell);''',
            CHAT + 'parts.ts': 'export * from "./Leaf";',
            CHAT + 'Leaf.tsx': 'export function Leaf() { return null; }',
        }
        self.check(before, {CHAT + 'Leaf.tsx': '''export function Leaf() {
            const content = <button data-testid="jump" />;
            return <div>{content}</div>;
        }'''}, "jump")

    def test_suspense_fallback_and_text_are_not_layout_escapes(self):
        self.check({HOST: header()}, {HOST: header('''<Suspense fallback={<button onClick={open} />}>
            <FooToggle>{label}</FooToggle></Suspense>''')}, "open", "FooToggle")

    def test_reachable_exports_only_and_independent_boundaries(self):
        before = {
            HOST: header('<Tools />', imports='import {Shell as Tools} from "./Shell";'),
            CHILD: '''export function Shell() { return <><Child /><EditDialog /><form /><Modal /><OtherPage /></>; }
                const Child = () => <span />;
                function EditDialog() { return null; }
                export function Unused() { return null; }''',
        }
        independent = before[CHILD].replace('return null;', 'return <button />;').replace(
            '<form /><Modal /><OtherPage />', '<form><Button /></form><Modal><IconButton /></Modal><OtherPage />')
        self.check(before, {CHILD: independent, CHAT + 'Unrelated.tsx': 'export default () => <Button />;'})
        self.check(before, {CHILD: independent.replace('<span />', '<MenuItem testId="move" />')}, "move")

    def test_page_suffix_does_not_hide_a_header_control(self):
        before = {HOST: header("<ToolsPage />", imports='import ToolsPage from "./Shell";'),
                  CHILD: "export default function ToolsPage() { return null; }"}
        self.check(before, {CHILD: before[CHILD].replace("null", "<button onClick={launch} />")}, "launch")

    def test_promotion_in_host_child_and_action_array(self):
        self.check({HOST: header('{visible && <Tools />}')}, {HOST: header('<Tools />')}, "Tools")
        before = {HOST: header('<Shell />', imports='import Shell from "./Shell";'),
                  CHILD: 'export default function Shell() { if (!active) return null; return <button />; }'}
        self.check(before, {CHILD: 'export default function Shell() { return <button />; }'}, "button")
        item = 'offeredHeaderActions.push({id: LEGACY, onSelect: open});'
        self.check({HOST: header('', 'if (show) ' + item)}, {HOST: header('', item)}, "LEGACY")

    def test_second_header_branch_and_nested_conditional_shell(self):
        source = '''function Header() { return compact
            ? <header><ChatHeaderActions actions={toolbar} /></header>
            : <header><ChatHeaderActions actions={toolbar} /><Shell /></header>; }'''
        self.check({HOST: source}, {HOST: source.replace('<Shell />', '<Shell /><Another />')}, 'Another')
        shell = '''export function Shell() { return <>{ready && <Leaf />}</>; }
            function Leaf() { return <Button testId="launch" />; }'''
        before = {HOST: header('<Shell />', imports='import {Shell} from "./Shell";'), CHILD: shell}
        self.check(before, {CHILD: shell.replace('ready && ', '')}, 'launch')

    def test_menu_jsx_is_not_toolbar_credit_and_renderer_has_its_own_slot(self):
        source = header('<MenuItem testId="move" />', imports='import {ChatHeaderActions} from "./ChatHeaderActions";')
        after = source.replace('<MenuItem testId="move" />', '').replace('items={items} />',
            'items={items}><MenuItem testId="move" /></Menu>')
        self.check({HOST: source}, {HOST: after}, 'overflow')
        path = CHAT + "ChatHeaderActions.tsx"
        renderer = (ROOT / path).read_text(encoding="utf-8")
        self.check({HOST: source, path: renderer}, {path: renderer.replace("{list.map", "<Button />{list.map")}, "Button")

    def test_secondary_header_menu_survives_anchor_rename_and_ignores_other_surfaces(self):
        source = header('', 'const spaceRows = [{key: "space", onSelect: go}];').replace(
            '</header>', '<Menu anchor={tabs.anchor} items={spaceRows} /></header>')
        renamed = source.replace('tabs.anchor', 'other.anchor').replace('menu.anchor', 'primary.anchor')
        self.check({HOST: source}, {HOST: renamed})
        self.check({HOST: source}, {HOST: renamed.replace('const spaceRows = [',
                   'const spaceRows = [{key: "extra", onSelect: act},')}, 'extra')
        self.check({HOST: source}, {HOST: renamed.replace('</header>',
                   '<EditDialog><Menu items={[{key:"dialog", onSelect: close}]} /></EditDialog></header>')})

    def test_header_caller_aliases_actions_panel_and_ordinary_headers(self):
        caller = 'web/src/views/Caller.tsx'
        source = '''import {ChatView as Conversation, Header as Bar} from "./chat/ChatView";
            import {Header} from "./unrelated";
            function Screen() {
              const rows = [{key: "old", onSelect: open}];
              const panel = {openPage: <OpenPageButton />, items: rows};
              const actions = <Existing />;
              return <><Conversation headerActions={actions} /><Conversation panel={panel} />
                <Bar actions={visible && <Start />} /><Header actions={<Other />} /></>;
            }'''
        before = {HOST: header(), caller: source}
        self.check(before, {caller: source.replace('visible && ', '')}, 'Start')
        self.check(before, {caller: source.replace('const rows = [', 'const rows = [{key:"new", onSelect: go},')}, 'new')
        self.check(before, {caller: source.replace('const rows = [', 'const rows = [openInWindow(page),')}, 'openInWindow')
        self.check(before, {caller: source.replace('<OpenPageButton />', '<NewButton />')}, 'NewButton')
        self.check(before, {caller: source.replace('<Existing />', '<><Existing /><Suspense><Extra /></Suspense></>')}, 'Extra')
        self.check(before, {caller: source.replace('<Other />', '<button />').replace('onSelect: open', 'onSelect: () => save()')}, 'save')
        self.check({HOST: header()}, {caller: '''import {ChatView} from "./chat/ChatView";
            export function Screen() { return <ChatView embedded headerActions={<Hidden />} />; }'''})
        self.check({HOST: header()}, {caller: '''import {ChatView} from "./chat/ChatView";
            export function Screen() { return <ChatView embedded={compact} headerActions={<Launch />} />; }'''}, 'Launch')

    def test_panel_page_launcher_is_a_control_not_an_independent_page(self):
        path = 'web/src/views/assistant/TaskPanel.tsx'
        before = {HOST: header(), path: '''import {ChatView} from "../chat/ChatView";
            function AgentPanel() { return <ChatView panel={{openPage: <OpenAgentPage />}} />; }
            function OpenAgentPage() { return <IconButton icon="chat" />; }'''}
        self.check(before, {path: before[path].replace('icon="chat"', 'icon="edit"')})

    def test_existing_health_and_space_control_bodies_are_reachable(self):
        for path, name in [('web/src/modules/health/Health.tsx', 'HealthChatActions'),
                           ('web/src/modules/health/HealthWorkspace.tsx', 'HealthChatActions'),
                           ('web/src/views/spaces/Space.tsx', 'SpaceChatActions')]:
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding='utf-8')
                at = source.index('\n', source.index(f'function {name}('))
                extra = source[:at] + '\n  if (extra) return <button onClick={launch} />;' + source[at:]
                self.check({HOST: header(), path: source}, {path: extra}, 'launch')

    def test_real_callers_remain_roots_when_only_the_supplied_child_changes(self):
        caller = 'web/src/views/PersonaAssistant.tsx'
        child = 'web/src/views/StartSessionButton.tsx'
        before = {HOST: header(), caller: (ROOT / caller).read_text(encoding='utf-8'),
                  child: (ROOT / child).read_text(encoding='utf-8')}
        changed = before[child].replace('return compact', 'if (extra) return <button onClick={launch} />; return compact')
        self.assertNotEqual(before[child], changed)
        self.check(before, {child: changed}, 'launch')
        self.check(before, {child: before[child].replace('openNewAgent({ workSession: true })', 'save()')})

    def test_real_header_tracks_secondary_rows(self):
        source = (ROOT / HOST).read_text(encoding='utf-8')
        marker = 'const { items: assistantItems'
        self.assertIn(marker, source)
        self.check({HOST: source}, {HOST: source.replace(marker,
                   'spaceRows.push({key: "extra-tab", onSelect: go});\n  ' + marker)}, 'extra-tab')

    def test_toolbar_and_overflow_construction(self):
        actions = '''const own = [{key: "old", label: "Old", onSelect: run}];
            const items = [...own, ...overflowMenuItems];'''
        before = {HOST: header('', actions)}
        self.check(before, {HOST: header('', actions.replace('"old"', '"new"'))}, "new")
        self.check(before, {HOST: header('', actions + '''
            if (ready) offeredHeaderActions.push({id: EXTRA, onSelect: run});
            toolbar.push({key: "raw", onSelect: run});
            overflowMenuItems.push({key: "overflow-row", onSelect: run});''')}, "EXTRA", "raw", "overflow-row")
        self.check(before, {HOST: header('', actions.replace('...own', '...own, ...(ok ? [{key:"extra", onSelect: go}] : [])'))}, "extra")
        self.check(before, {HOST: header('', actions.replace('label: "Old", onSelect: run',
                                                             'label: "Edit", onSelect: () => { log(); run(); }'))})

    def test_registered_projection_is_not_credit_for_a_raw_mount_or_duplicate(self):
        imports = '''import {CONVERSATION_CHAT_WIDTH as WIDTH, resolveConversationHeaderPlacements}
            from "./conversation-header-placements";'''
        declarations = '''const offeredHeaderActions = [];
            const {toolbar} = resolveConversationHeaderPlacements(width, offeredHeaderActions, layout);'''
        offer = 'if (visible) offeredHeaderActions.push({ id: WIDTH, onSelect: toggle });'
        registry = 'web/src/lib/ui-placements-registry.ts'
        before = {HOST: header('', declarations, imports),
                  BINDING: (ROOT / BINDING).read_text(encoding='utf-8'),
                  registry: (ROOT / registry).read_text(encoding='utf-8')}
        self.check(before, {HOST: header('', declarations + offer, imports)})
        self.check(before, {HOST: header('<Toggle />', declarations + offer, imports)}, 'Toggle')
        self.check(before, {HOST: header('', declarations + offer * 2, imports)}, 'chat-width')
        self.check(before, {HOST: header('', declarations + offer, imports),
                            registry: before[registry].replace('core/conversation.chat-width', 'core/other')}, 'WIDTH')

    def test_real_header_layout_action_edits_and_conditional_jump_are_unchanged(self):
        source = (ROOT / HOST).read_text(encoding='utf-8')
        edited = source.replace(ANCHOR, '<span>' + ANCHOR + '</span>').replace(
            'onClick={readNow}', 'onClick={() => { log(); readNow(); }}').replace(
            'key: "info", label:', 'key: "info", className: "new", label:')
        self.check({HOST: source}, {HOST: '\n' * 50 + edited})
        self.check({HOST: source}, {HOST: edited.replace(ANCHOR, ANCHOR + '<NewAction />')}, 'NewAction')

    def test_edits_layout_deletion_and_contextual_banner_do_not_create_entries(self):
        button = '<IconButton icon="pin" label="Pin" className="old" onClick={() => save()} />'
        before = {HOST: header(button + '<button onClick={close} />')}
        edited = '<IconButton\n className="new" label="Keep" title="Hint" icon={"pin"} onClick={() => { log(); save(); }} />'
        banner = '''function TaskCoveredByBanner() { if (!targetId) return null;
          return <div role="status"><button onClick={() => onOpen(targetId)}>Open</button></div>; }'''
        self.check(before, {HOST: '\n' * 100 + header('<Row><div>' + edited + '</div></Row>', imports=banner)})
        self.check(before, {HOST: header()})

    def test_changed_binding_under_same_local_alias_and_aliased_renderer(self):
        source = header('<Action />', imports='''import {ChatHeaderActions as Placement} from "./ChatHeaderActions";
            import {First as Action} from "./actions";''').replace('<ChatHeaderActions ', '<Placement ')
        self.check({HOST: source}, {HOST: source.replace('First as', 'Second as')}, "Second")
        self.check({HOST: source}, {HOST: source.replace('as Action', 'as Alias').replace('<Action', '<Alias')})

    def test_invalid_or_lost_host_is_not_a_clean_snapshot(self):
        for broken in (header('<Button>'), 'function Header() { return null; }'):
            with self.subTest(broken=broken), self.assertRaisesRegex(ValueError, 'ChatView.tsx'):
                guard.compare({HOST: header()}, {HOST: broken})

    def test_git_merge_uses_base_only_host_change_and_branch_only_child_not_checkout(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ):
            for key in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_COMMON_DIR'):
                os.environ.pop(key, None)
            root = Path(directory).resolve()

            def git(*args):
                return subprocess.check_output(['git', '-C', str(root), *args], encoding="utf-8", timeout=30).strip()

            def commit(path, content):
                (root / path).write_text(content, encoding='utf-8')
                git('add', path)
                git('-c', 'user.name=Test', '-c', 'user.email=me@example.com', 'commit', '-qm', 'fixture')
                return git('rev-parse', 'HEAD')

            git('init', '-q', '-b', 'base')
            (root / CHAT).mkdir(parents=True)
            commit(guard.LOCK, (ROOT / guard.LOCK).read_text(encoding="utf-8"))
            commit(HOST, header())
            initial = commit(CHILD, 'export default () => null;')
            base = commit(HOST, header('<Shell />', imports='import Shell from "./Shell";'))
            git('switch', '-q', '-c', 'topic', initial)
            head = commit(CHILD, 'export default () => <IconButton icon="more" />;')
            (root / CHILD).unlink()
            change = changed_ratchets.Change(changed_ratchets.Repository(root), base, head)
            failures = guard.check(change, WEB)
            self.assertEqual(len(failures), 1, failures)
            self.assertIn(CHILD, failures[0])
            self.assertFalse((root / CHILD).exists())


if __name__ == "__main__":
    unittest.main()
