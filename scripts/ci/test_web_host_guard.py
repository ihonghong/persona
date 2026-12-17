"""Conversation header entry ratchet, including the lazy mount from #31234."""
import json
import os
from pathlib import Path
import shutil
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

        def reader(tree):
            # A snapshot reader must resolve arbitrary imported seam modules from the reviewed tree. The synthetic
            # fixture map wins; any path it omits is read from this checkout so seam chains resolve (the dedicated
            # temp-dir test proves the parser itself needs no disk tree).
            def read(paths):
                sources = dict(tree)
                for path in paths:
                    if path in sources:
                        continue
                    on_disk = ROOT / path
                    if on_disk.is_file():
                        sources[path] = on_disk.read_text(encoding="utf-8")
                return sources

            return read

        failures = guard.violations(guard.snapshot(reader(before), self.parse, after),
                                    guard.snapshot(reader(candidate), self.parse, after))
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

    def test_module_descriptors_cannot_grant_themselves_a_shell_slot(self):
        voice = "web/src/modules/voice/module.ts"
        entry = 'const d = {chatSlots: ["chat.tail"], shellSlots: ["shell.live"]}'
        self.assertFalse(self.page_diff({}, {voice: entry}))
        for path, code in (
            (voice, entry.replace("chat.tail", "chat.unlisted")),
            (voice, entry.replace('"chat.tail"', '...extras')),
            (voice, entry.replace('"chat.tail"', '"chat.tail", "chat.tail"')),
            ("web/src/modules/mail/module.ts", entry),
            (voice, 'import { chatSlotFillers as read } from "../../core/module-host"; read("chat.tail")'),
            (voice, "registerModule(other)"),
            (voice, "createPortal(widget, document.body)"),
        ):
            with self.subTest(code=code):
                self.assertTrue(self.page_diff({}, {path: code}))

    def test_live_slot_ownership_survives_descriptor_syntax_changes(self):
        voice = "web/src/modules/voice/module.ts"
        mail = "web/src/modules/mail/module.ts"
        declared = {voice: 'const d = {shellSlots: ["shell.live"]}'}
        for source in (
            'const shellSlots = ["shell.live"] as const; const d = {shellSlots}',
            'const d = {["shellSlots"]: ["shell.live"] as const}',
        ):
            with self.subTest(source=source):
                self.assertFalse(self.page_diff(declared, {voice: source}))
                self.assertTrue(self.page_diff({}, {mail: source}))
                self.assertTrue(self.page_diff(declared, {voice: source.replace("shell.live", "shell.extra")}))

    def test_module_hosts_keep_the_placement_and_loaded_live_paths(self):
        for file, old, new in (
            ("SettingsRows.tsx", "useModuleSlot(place, moduleSlots[place], settingsRowFillers)", "settingsRowFillers(place)"),
            ("TasksSlots.tsx", "useModuleSlot(slot, moduleSlots[slot], tasksSlotFillers)", "tasksSlotFillers(slot)"),
            ("ChatSlots.tsx", "<Part {...props} />", "<><Part {...props} /><BareWidget /></>"),
            ("NewAgentSlots.tsx", "moduleSlots[slot]", "other"),
            ("module-contributions.ts", "!entry ||", "true ||"),
            ("module-host.ts", "return [...registry.values()]\n    .filter((d) => d.shellSlots", "return enabledModules()\n    .filter((d) => d.shellSlots"),
            ("ShellSlots.tsx", "shellSlotFillers(", "enabled && shellSlotFillers("),
        ):
            path = "web/src/core/" + file
            source = (ROOT / path).read_text(encoding="utf-8")
            with self.subTest(file=file):
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new)}))
        path = "web/src/core/ShellSlots.tsx"
        control = 'function ShellLive() {return <Part place={place} title="End" />}'
        self.assertFalse(self.page_diff({path: control}, {path: control.replace('title="End"', 'className="wide" title="Stop"')}))

    def test_root_overlays_count_passive_siblings_and_keep_open_conditions(self):
        path = "web/src/App.tsx"
        shell = "function Shell() { return <div>%s</div> }"
        panel = "<SidePanelHost />"
        registered = {path: shell % panel}
        self.assertFalse(self.page_diff({path: shell % ""}, registered))
        for sibling in ("<Unlisted />", "{open && <Unlisted />}", panel, '<aside role="dialog" />',
                        "{createPortal(<Extra />, document.body)}", "{React.createElement(Extra)}"):
            with self.subTest(sibling=sibling):
                self.assertIn("root-overlays", str(self.page_diff(registered, {path: shell % (panel + sibling)})))
        gated = {path: shell % "{open && <Palette />}"}
        self.assertTrue(self.page_diff(gated, {path: shell % "<Palette />"}))
        self.assertFalse(self.page_diff(gated, {path: shell % '{open && <Palette title="Search" className="wide" />}'}))

    def test_root_loaders_and_live_strip_cannot_be_lost(self):
        for path, old, new in (
            ("App.tsx", 'narrow && <ShellLive place="top" />', "false"),
            ("App.tsx", "{ idle: true }", "{ idle: false }"),
            ("views/side-panel-chunks.ts", 'import("./SidePanel")', 'import("./OtherPanel")'),
            ("views/UsageBars.tsx", "lazyDialog<", "eagerDialog<"),
            ("views/assistant/Tasks.tsx", "activeTray && (", "true && ("),
        ):
            path = "web/src/" + path
            source = (ROOT / path).read_text(encoding="utf-8")
            with self.subTest(path=path, old=old):
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new)}))

    def test_page_cannot_register_or_borrow_a_global_mount(self):
        page = "web/src/pages/mail/Report.tsx"
        for code in (
            'import type { RootOverlay } from "../../views/shell/root-overlays";',
            'export * from "/src/views/./shell/root-overlays.ts";',
            'const load = () => import("../../views/shell/root-overlays");',
            'import { registerContextCommands as add } from "../../lib/palette"; add(commands);',
            'import { IncomingCallHost as Call } from "../../views/assistant/IncomingCallHost"; const view = <Call />;',
            'const entry = { role: "root-overlay", region: "core/shell.side-panel" };',
            'ReactDOM.createPortal(<Reminder />, document.body)',
            'createRoot(document.body).render(<Reminder />)',
        ):
            with self.subTest(code=code):
                self.assertIn("root-overlays", str(self.page_diff({}, {page: code})))
        self.assertFalse(self.page_diff({}, {page: 'const local = <Dialog title="Mail" />; openPalette("jump");'}))

    def test_composer_requires_the_live_projection_and_preserves_control_paths(self):
        for file, old, new in (
            ("composer-layout/resolve.ts", "shellPlacements(snapshot, factor)", "[]"),
            ("Composer.tsx", "composerPlacements.trailingActions.has(offeredAction.placementId)", "true"),
            ("Composer.tsx", "const toolbar = composerPlacements.inComposer", "const toolbar = allTools"),
            ("Composer.tsx", "const showStop = working", "const showStop = optional && working"),
            ("Composer.tsx", "disabled={!canSend}", "disabled={!canSend || hidden}"),
            ("Composer.tsx", "onClick={() => void submit()}", "onClick={() => {}}"),
            ("Composer.tsx", "showStop && <StopButton", "optional && showStop && <StopButton"),
            ("ChatView.tsx", "!chromePlacements.showRunningStatusBar || Boolean(wait)", "Boolean(wait)"),
            ("ChatView.tsx", "{running && <div", "{showTools && running && <div"),
            ("ChatView.tsx", "onSend={send}", "onSend={hidden ? undefined : send}"),
            ("ChatView.tsx", "!showDecision && pendingCards", "showTools && !showDecision && pendingCards"),
            ("ChatView.tsx", "stoppedLine && !stoppedTakeover", "showTools && stoppedLine && !stoppedTakeover"),
            ("ChatView.tsx", "chromePlacements.showQueueStrip && session", "session"),
            ("AgentStatusLine.tsx", "wants(COMPOSER_STATUS_WORKSPACE)", "true"),
            ("RefinedAgentStatusLine.tsx", "wants(COMPOSER_STATUS_SOURCE)", "true"),
            ("RunningStatusBar.tsx", "working && onStop && (", "working && showTools && onStop && ("),
            ("StoppedAgentLine.tsx", "onClick={onTerminal}", "hidden={hidden} onClick={onTerminal}"),
            ("ReadOnlyAgentLine.tsx", "canResume && <Button", "optional && canResume && <Button"),
            ("ContextRestartNotice.tsx", "disabled={starting}", "disabled={hidden || starting}"),
        ):
            with self.subTest(file=file, old=old):
                path = CHAT + file
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

    def test_display_projection_cannot_be_replaced_with_an_unconditional_mode(self):
        for path, old, new in (
            (CHAT + "message-display-mode.ts", "chrome.showLeaderTimeline", "true"),
            (CHAT + "message-display-mode.ts", 'placements.visibility[id] === "pinned"', "true"),
            (CHAT + "ChatView.tsx", "main: isMain, leaderTimelineMode,", 'main: isMain, leaderTimelineMode: "full",'),
            (CHAT + "SegmentView.tsx", "useMessageProcessBlocks()", "DEFAULT_MESSAGE_PROCESS_BLOCKS"),
            (CHAT + "MessageActions.tsx", "showsTurnUsage(footerPlacements)", "true"),
            (CHAT + "ReplyBar.tsx", "showsTurnUsage(placements)", "override || showsTurnUsage(placements)"),
            (CHAT + "LeaderTimelineBar.tsx", "</Button>", "</Button><Button onClick={expand}>Extra</Button>"),
            ("web/src/lib/turns.ts", "mainFullFold || leaderFold", "true"),
        ):
            with self.subTest(path=path, old=old):
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

    def test_message_hosts_reject_extra_buttons_even_with_a_borrowed_id(self):
        button = '<button data-ui-placement="core/message.share-image" onClick={share} />'
        for file, component in (("MessageActions", "MessageActions"), ("SelectionMenu", "SelectionMenu"),
                                ("Picking", "PickBar"), ("ExportDialog", "ExportDialogView"),
                                ("ExportImage", "ExportImage")):
            path = CHAT + file + ".tsx"
            with self.subTest(path=path):
                source = 'function ' + component + '() { return <div>%s</div> }'
                if file == "MessageActions":
                    source += " function messageActions() { return [] } function messageContextActions() { return [] }"
                before = {path: source % ""}
                self.assertFalse(self.page_diff(before, {path: source % '<span className="title">Share</span>'}))
                self.assertTrue(self.page_diff(before, {path: source % button}))

    def test_message_action_sources_and_export_launches_are_not_interchangeable(self):
        for file, old, new in (
            ("message-action-model.ts", "project(usePublicUIPlacements(),", "project(undefined,"),
            ("message-action-model.ts", ': key]] !== "hidden"', ': key]] === "hidden"'),
            ("ChatView.tsx", "const openExport = () =>", "openExport(); const openExport = () =>"),
            ("MessageActions.tsx", "placements={footerPlacements}", "placements={undefined}"),
            ("ReplyBar.tsx", 'placements.visibility[id] !== "hidden"', "true"),
            ("Picking.tsx", "visibleActions.map", "actions.map"),
            ("CommentBar.tsx", "selectionMenuEntries(selectionPlacements.visible", "selectionMenuEntries(all"),
            ("SelectionMenu.tsx", "rows.map", "unfiltered.map"),
            ("ExportImage.tsx", "useCanPickMessages()", "true"),
            ("ForwardDialog.tsx", "drafts.length === 1 && canPick", "drafts.length === 1"),
            ("share-image.ts", "mountShareImage(source);", "mountShareImage(source); mountShareImage(source);"),
        ):
            with self.subTest(file=file):
                path = CHAT + file
                source = (ROOT / path).read_text(encoding="utf-8")
                self.assertIn(old, source)
                self.assertTrue(self.page_diff({path: source}, {path: source.replace(old, new, 1)}))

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

    PROJECTION_HOST = "web/src/views/assistant/TaskOutcomesProbe.tsx"
    PROJECTION_BINDING = "web/src/views/assistant/task-outcomes-placements.ts"
    PROJECTION_ENTRY = "core/usage.task-outcomes.filters"

    def _projection_files(self, host_button, binding_extra="", gate_field="filtersVisible",
                          const="TASK_OUTCOMES_FILTERS", project="projectTaskOutcomes",
                          binding_default="hidden"):
        binding = f'''import type {{ PublicPlacements }} from "../../lib/ui-placements-client";
import {{ projectUIPlacements, webUIPlacementScope }} from "../../lib/ui-placements-projection";
export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const {const} = "{self.PROJECTION_ENTRY}";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{ [{const}]: {{ defaultVisibility: "{binding_default}" }} }},
}} as const;
export function {project}(placements: PublicPlacements | undefined) {{
  const bucket = projectUIPlacements(placements?.layout, placements?.recommendation, webUIPlacementScope("regular"))
    .find((item) => item.region_id === TASK_OUTCOMES_REGION);
  const vis = new Map();
  for (const entry of bucket?.entries ?? []) if (entry.visibility) vis.set(entry.id, entry.visibility);
  return {{ {gate_field}: vis.get({const}) !== "hidden" }};
}}
{binding_extra}
'''
        host = f'''import {{ {project}, {const} }} from "./task-outcomes-placements";
export function TaskOutcomesProbe({{ p, setFilter }}) {{
  const projected = {project}(undefined);
  return <section>{{ projected.{gate_field} && ({host_button}) }}</section>;
}}
'''
        return {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}

    def _projection_facts(self, host=None, hidden=True, entry=None, const=None):
        key = entry or self.PROJECTION_ENTRY
        return {key: {"hidden": hidden,
                      "hosts": frozenset({host or self.PROJECTION_HOST}),
                      "region": "core/usage.task-outcomes"}}

    def test_registered_projection_control_is_credited_one_to_one(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        files = self._projection_files(button)
        facts = self._projection_facts()
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations(old, new), [])

    def test_projection_credit_rejects_each_failure_shape(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        good = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                'onClick={() => setFilter("all")}>All</button>')
        cases = {
            # No binding attribute at all: bare control.
            "bare": '<button type="button" onClick={() => setFilter("all")}>All</button>',
            # Fabricated string id that the trusted facts do not know.
            "fabricated": ('<button type="button" data-ui-placement="core/usage.task-outcomes.bogus" '
                          'onClick={() => setFilter("all")}>All</button>'),
            # Negated gate would show the control when the entry is hidden by default.
            "negated-gate": good.replace("projected.filtersVisible &&", "!projected.filtersVisible &&"),
            # Widened condition: an unrelated always-true sibling gate.
            "widened-gate": good,
        }
        # Build each variant with the exact gate text the host uses.
        variant_files = {}
        for name, button in cases.items():
            if name == "negated-gate":
                files = self._projection_files(button)
                files[self.PROJECTION_HOST] = files[self.PROJECTION_HOST].replace(
                    "projected.filtersVisible &&", "!projected.filtersVisible &&")
            elif name == "widened-gate":
                files = self._projection_files(
                    '<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                    'onClick={() => setFilter("all")}>All</button>')
                files[self.PROJECTION_HOST] = files[self.PROJECTION_HOST].replace(
                    "projected.filtersVisible && (",
                    "true && projected.filtersVisible && (")
            else:
                files = self._projection_files(button)
            variant_files[name] = files
        facts = self._projection_facts()
        for name, files in variant_files.items():
            with self.subTest(shape=name):
                old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
                new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
                self.assertTrue(guard.violations(old, new), name)

    def test_projection_credit_rejects_duplicate_mount_and_wrong_host_or_default(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        button = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                  'onClick={() => setFilter("all")}>All</button>')
        facts = self._projection_facts()
        # Two mount sites for one entry: the second occurrence must still fail.
        files = self._projection_files("<>{" + button + "}{" + button + "}</>")
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations(old, new))
        # A host outside the registered migratedHosts is not authorized.
        other = "web/src/views/assistant/OtherPage.tsx"
        files = self._projection_files(button)
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(host=other))
        self.assertTrue(guard.violations(old, new))
        # Trusted default is not hidden (exposed by the owner or catalog drift): no credit.
        old, _ = guard.page_entries({}, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(hidden=False))
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(hidden=False))
        self.assertTrue(guard.violations(old, new))
        # Typed binding itself says pinned while the trusted facts say hidden: mismatch fails.
        files = self._projection_files(button, binding_default="pinned")
        old, _ = guard.page_entries({}, self.parse, owners, catalog, projection_facts=facts)
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations(old, new))

    def test_two_credentialed_entries_cannot_offset_eight_raw_controls(self):
        # The spike's real shape: eight new raw controls plus two fully credentialed
        # entries. The two registrations must offset only their own two controls; the
        # eight raw controls must all still fail.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        filters_entry = self.PROJECTION_ENTRY
        detail_entry = "core/usage.task-outcomes.open-detail"
        credited_filters = ('<button type="button" data-ui-placement={TASK_OUTCOMES_FILTERS} '
                           'onClick={() => setFilter("all")}>All</button>')
        credited_detail = ('<button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} '
                          'onClick={() => open(row)}>Open</button>')
        raw_controls = "".join(
            f'<button type="button" onClick={{() => run{i}()}}>Raw{i}</button>' for i in range(8))
        binding = f'''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_FILTERS = "{filters_entry}";
export const TASK_OUTCOMES_OPEN_DETAIL = "{detail_entry}";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{
    [TASK_OUTCOMES_FILTERS]: {{ defaultVisibility: "hidden" }},
    [TASK_OUTCOMES_OPEN_DETAIL]: {{ defaultVisibility: "hidden" }},
  }},
}} as const;
export function projectTaskOutcomes() {{
  return {{
    filtersVisible: vis.get(TASK_OUTCOMES_FILTERS) !== "hidden",
    openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden",
  }};
}}
'''
        host = (f'import {{ projectTaskOutcomes, TASK_OUTCOMES_FILTERS, TASK_OUTCOMES_OPEN_DETAIL }} '
                f'from "./task-outcomes-placements";\n'
                f'export function S({{ setFilter, open, run0, run1, run2, run3, run4, run5, run6, run7 }}) {{\n'
                f'  const projected = projectTaskOutcomes();\n'
                f'  return <section>'
                f'{{projected.filtersVisible && ({credited_filters})}}'
                f'{{projected.openDetailVisible && ({credited_detail})}}'
                f'{raw_controls}</section>;\n'
                f'}}')
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts()
        facts[detail_entry] = {"hidden": True,
                                "hosts": frozenset({self.PROJECTION_HOST}),
                                "region": "core/usage.task-outcomes"}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        failures = guard.violations([], new)
        raw_failures = [f for f in failures if any(f"Raw{i}" in f or f"run{i}" in f for i in range(8))]
        self.assertEqual(len(raw_failures), 8, failures)
        self.assertFalse(any("projection control" in f for f in failures), failures)

    def test_credentialed_row_component_covers_map_instances_but_not_static_duplicates(self):
        # A row component owns one registered drill-down identity. Every data-driven
        # map instance (two lists here) is the same credentialed definition; a static
        # duplicate mount or a wrong host must still fail.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = '''import { projectTaskOutcomes, TASK_OUTCOMES_OPEN_DETAIL } from "./task-outcomes-placements";
export function OutcomeRow({ task, onOpen }) {
  const projected = projectTaskOutcomes(undefined);
  return projected.openDetailVisible ? (
    <button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} onClick={() => onOpen(task)}>{task.title}</button>
  ) : <div data-task-row={task.id} />;
}
export function List({ tasks, onOpen }) {
  return (
    <section>
      <div>{tasks.filter((t) => t.kind !== "open").map((task) => (
        <OutcomeRow key={task.id} task={task} onOpen={onOpen} />
      ))}</div>
      <div>{tasks.filter((t) => t.kind === "open").map((task) => (
        <OutcomeRow key={task.id} task={task} onOpen={onOpen} />
      ))}</div>
    </section>
  );
}
'''
        binding = f'''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail";
export const taskOutcomesPlacementBinding = {{
  region: TASK_OUTCOMES_REGION,
  entries: {{ [TASK_OUTCOMES_OPEN_DETAIL]: {{ defaultVisibility: "hidden" }} }},
}} as const;
export function projectTaskOutcomes() {{
  return {{ openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden" }};
}}
'''
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts(const="TASK_OUTCOMES_OPEN_DETAIL",
                                       entry="core/usage.task-outcomes.open-detail")
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations([], new), [])

    def test_credentialed_row_rejects_bypassed_gate_and_wrong_host(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        base_row = ('<button type="button" data-ui-placement={TASK_OUTCOMES_OPEN_DETAIL} '
                    'onClick={() => onOpen(task)}>{task.title}</button>')
        binding = '''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail";
export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: { [TASK_OUTCOMES_OPEN_DETAIL]: { defaultVisibility: "hidden" } },
} as const;
export function projectTaskOutcomes() {
  return { openDetailVisible: vis.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden" };
}
'''
        facts = self._projection_facts(const="TASK_OUTCOMES_OPEN_DETAIL",
                                       entry="core/usage.task-outcomes.open-detail")
        # Bypassed gate: the button is unconditional inside the row definition.
        host_bypass = f'''import {{ TASK_OUTCOMES_OPEN_DETAIL }} from "./task-outcomes-placements";
export function OutcomeRow({{ task, onOpen }}) {{
  return {base_row};
}}
export function List({{ tasks, onOpen }}) {{
  return <div>{{tasks.map((task) => <OutcomeRow key={{task.id}} task={{task}} onOpen={{onOpen}} />)}}</div>;
}}
'''
        files = {self.PROJECTION_HOST: host_bypass, self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations([], new))
        # Wrong host: the file is not an authorized migratedHost.
        other = "web/src/views/assistant/OtherRows.tsx"
        files = {other: host_bypass.replace(self.PROJECTION_HOST, other), self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog,
                                    projection_facts=self._projection_facts(
                                        host=other, const="TASK_OUTCOMES_OPEN_DETAIL",
                                        entry="core/usage.task-outcomes.open-detail"))
        self.assertTrue(guard.violations([], new))

    def test_component_with_only_atomic_actions_is_not_a_new_control(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        # Same-file component whose only non-mount action is the atomic retry target:
        # the imported-child path already ignored this; the direct mount path must agree.
        path = "web/src/views/assistant/DetailBody.tsx"
        source = '''export function DetailBody({ failed, retry }) {
  if (!failed) return <div>ok</div>;
  return <Button icon="retry" onClick={retry}>Retry</Button>;
}
export function DetailDialog({ taskId }) {
  return <Dialog open={!!taskId}>{taskId && <DetailBody taskId={taskId} />}</Dialog>;
}
'''
        old, _ = guard.page_entries({}, self.parse, owners, catalog)
        new, _ = guard.page_entries({path: source}, self.parse, owners, catalog)
        self.assertEqual(guard.violations(old, new), [])
        # A non-atomic action inside the same component still counts.
        source_action = source.replace("onClick={retry}", "onClick={() => publish()}")
        new, _ = guard.page_entries({path: source_action}, self.parse, owners, catalog)
        self.assertTrue(guard.violations(old, new))

    def test_registered_conversation_host_uses_shell_only_atomic_rule(self):
        # A slot-registered conversation host such as MessageStream is a managed core shell host:
        # the broad callback-name exemption must not hide a retry action, either directly or through
        # a same-file or imported child component. Only close/dismiss stay name-atomic there.
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        host = "web/src/views/chat/MessageStream.tsx"
        ordinary = "web/src/views/assistant/DetailBody.tsx"

        def violations_for(path, source, read=None):
            old, _ = guard.page_entries({}, self.parse, owners, catalog, read=read)
            new, _ = guard.page_entries({path: source}, self.parse, owners, catalog, read=read)
            return guard.violations(old, new)

        direct_retry = 'export function MessageStream({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'
        failures = violations_for(host, direct_retry)
        self.assertTrue(any("onRetry" in f for f in failures), failures)

        # A retry owned by a same-file local component reached through a mount is a sub-action too.
        local_child = (
            'function RetryBar({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'
            'export function MessageStream() {\n  return <div><RetryBar /></div>;\n}\n')
        self.assertTrue(violations_for(host, local_child))

        # The imported-child reachability check must apply the same narrow rule to the managed host.
        child = "web/src/views/chat/RetryControl.tsx"
        imported = ('import { RetryControl } from "./RetryControl";\n'
                    'export function MessageStream() { return <RetryControl />; }\n')
        child_retry = 'export function RetryControl({ onRetry }) {\n  return <Button onClick={onRetry}>Retry</Button>;\n}\n'

        def read_retry(paths):
            return {child: child_retry} if child in paths else {}

        failures = violations_for(host, imported, read=read_retry)
        self.assertTrue(any("RetryControl" in f for f in failures), failures)

        # close/dismiss remain the sole name-atomic operations inside the managed host.
        direct_close = 'export function MessageStream({ onClose }) {\n  return <Button onClick={onClose}>Close</Button>;\n}\n'
        self.assertEqual(violations_for(host, direct_close), [])
        child_close = 'export function RetryControl({ onDismiss }) {\n  return <Button onClick={onDismiss}>Dismiss</Button>;\n}\n'

        def read_close(paths):
            return {child: child_close} if child in paths else {}

        self.assertEqual(violations_for(host, imported, read=read_close), [])

        # An ordinary unregistered page keeps the broad verb-name exemption for retry.
        ordinary_retry = 'export function DetailBody({ retry }) {\n  return <Button onClick={retry}>Retry</Button>;\n}\n'
        self.assertEqual(violations_for(ordinary, ordinary_retry), [])

    def test_options_of_credentialed_select_are_enumeration_data(self):
        catalog = slots.local()
        owners = guard.discovery.Ownership("")
        binding = '''export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes";
export const TASK_OUTCOMES_TYPE_FILTER = "core/usage.task-outcomes.type-filter";
export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: { [TASK_OUTCOMES_TYPE_FILTER]: { defaultVisibility: "hidden" } },
} as const;
export function projectTaskOutcomes() {
  return { typeFilterVisible: visById.get(TASK_OUTCOMES_TYPE_FILTER) !== "hidden" };
}
'''
        host = '''import { projectTaskOutcomes, TASK_OUTCOMES_TYPE_FILTER } from "./task-outcomes-placements";
export function TypeSelect({ types, value, onChange }) {
  const projected = projectTaskOutcomes();
  return projected.typeFilterVisible ? (
    <select value={value} data-ui-placement={TASK_OUTCOMES_TYPE_FILTER} onChange={(e) => onChange(e.target.value)}>
      <option value="all">All</option>
      {types.map((ty) => <option key={ty} value={ty}>{ty}</option>)}
    </select>
  ) : null;
}
'''
        files = {self.PROJECTION_HOST: host, self.PROJECTION_BINDING: binding}
        facts = self._projection_facts(entry="core/usage.task-outcomes.type-filter")
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertEqual(guard.violations([], new), [])
        # An option carrying its own handler is an independent control, not enumeration data.
        hostile = host.replace('<option value="all">All</option>',
                               '<option value="all" onClick={() => publish()}>All</option>')
        files = {self.PROJECTION_HOST: hostile, self.PROJECTION_BINDING: binding}
        new, _ = guard.page_entries(files, self.parse, owners, catalog, projection_facts=facts)
        self.assertTrue(guard.violations([], new))

    def test_projection_facts_correlate_registry_with_go_defaults(self):
        registry = '''export const WEB_UI_PLACEMENT_REGISTRY = {
  "shell.usage": [
    {
      ...items("core/usage.task-outcomes",
        "core/usage.task-outcomes.filters", "core/usage.task-outcomes.open-detail"),
      migratedHosts: ["web/src/views/assistant/TokenUsagePage.tsx"],
    },
  ],
} as const;'''
        from ui_governance.parity import Default
        go = {("core/usage.task-outcomes", "core/usage.task-outcomes.filters"): Default(True, "hidden"),
              ("core/usage.task-outcomes", "core/usage.task-outcomes.open-detail"): Default(True, "hidden")}
        facts = guard.projection_facts(registry, go)
        self.assertEqual(facts["core/usage.task-outcomes.filters"]["hidden"], True)
        self.assertIn("web/src/views/assistant/TokenUsagePage.tsx",
                      facts["core/usage.task-outcomes.filters"]["hosts"])

    def test_declared_script_owners_have_live_actions(self):
        from test_ui_binding_anchors import NON_SURFACE_BINDING_ANCHORS, binding_anchor_is_live

        catalog = slots.local()
        owners = guard.discovery.Ownership((ROOT / guard.discovery.CLASSIFICATION).read_text(encoding="utf-8"))
        for path, roles in catalog.roles.items():
            if slots.native_source(path) or not path.endswith(guard.discovery.SCRIPTS):
                continue
            with self.subTest(path=path):
                source = (ROOT / path).read_text(encoding="utf-8")
                entries, filters = guard.page_entries({path: source}, self.parse, owners, catalog)
                surfaces = {entry.surface for entry in entries}
                # Message renderers can compose content without owning an action. Require a real JSX mount.
                mounts = {e["owner"] for e in self.parse(path, source)["entries"] if e["kind"] == "mount"}
                for name in set.union(*roles.values()):
                    root = catalog.root_hosts.get(path, {})
                    module = catalog.module_hosts.get(path, {})
                    if name in module.get("bindings", ()):
                        self.assertTrue(any(e.identity == name and e.registered for e in entries) or
                                        any(value.startswith(name + ":module binding ") for _, value in filters), name)
                    elif name in module.get("builders", ()) or name in module.get("containers", ()):
                        self.assertIn((path, name + ":module host"), filters)
                    elif name in root.get("builders", ()):
                        self.assertTrue(any(value.startswith(name + ":root ") for _, value in filters), name)
                    elif name in root.get("bindings", ()):
                        self.assertTrue(any(e.identity == name and e.registered and "root-overlays" in e.surface
                                            for e in entries), name)
                    elif name in catalog.essential_controls.get(path, {}):
                        self.assertTrue(any(value.startswith(name + ":essential ") for _, value in filters), name)
                    elif name in catalog.composer_hosts.get(path, ()) and len(catalog.locations[path, name]) == 1:
                        self.assertTrue(catalog.location(path, name) in surfaces or name in mounts or
                                        any(value.startswith(name + ":") for _, value in filters), name)
                    elif name in catalog.message_hosts.get(path, ()):
                        self.assertIn(name, mounts)
                    elif path in (CHAT + "message-action-model.ts", CHAT + "message-display-mode.ts", "web/src/lib/turns.ts"):
                        # A projection can own an authorization check without rendering a control.
                        self.assertTrue(any(value.startswith(name + ":") for _, value in filters), name)
                    else:
                        location = catalog.location(path, name)
                        if (location not in surfaces
                                and (path, name) in NON_SURFACE_BINDING_ANCHORS
                                and binding_anchor_is_live(source, name)):
                            # Explicitly classified handler/resolver anchors have no JSX/DOM
                            # surface; a declaration plus a value reference is their liveness proof.
                            continue
                        self.assertIn(location, surfaces)

    def test_message_marks_cannot_borrow_a_placement_or_disguise_a_badge_as_prose(self):
        for path in ("web/src/ui/MessageBody.tsx", "web/src/views/chat/MessageStream.tsx"):
            before = {path: 'const Note = () => <span>Example</span>'}
            for attr in ('data-badge="new"', 'role="status"', 'placementId={MESSAGE_ANSWER_BODY}'):
                with self.subTest(path=path, attr=attr):
                    self.assertTrue(self.page_diff(before, {path: before[path].replace("<span>", f"<span {attr}>")}))
            self.assertFalse(self.page_diff(before, {path: 'const Note = () => <em className="prose">New text</em>'}))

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
        # The parser is snapshot-fed (it never reads disk), so the guard must additionally load the typed-seam
        # module that defines the host alias; its ChatView target is HOST and is already excluded above.
        seam_sources = {"web/src/views/chat/chat-surface.tsx"}
        # ChatView statically mounts SwarmBoardSlot, which lazy-mounts SwarmBoardBar; the lazy edge is resolved
        # from the same snapshot and both modules are part of the real header reachability graph (#34453).
        lazy_sources = {CHAT + "SwarmBoardSlot.tsx", CHAT + "SwarmBoardBar.tsx"}
        self.assertEqual(loaded - set(WEB["builders"]["callers"]) - {HOST, BINDING, guard.parity.WEB},
                         WEB["bindings"]["renderers"].keys() | set(WEB["bindings"]["children"]) |
                         WEB["builders"]["arrays"].keys() |
                         (WEB["container"]["shellHeaders"].keys() - set(WEB["builders"]["callers"])) |
                         seam_sources | lazy_sources)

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

    def test_shell_rejects_renamed_callback_wash(self):
        # Managed shell graph uses the narrow dismiss-only name rule: the broad verb family can no
        # longer launder a new business action by naming the callback onConfirm/onStop/expand.
        for action in ("onConfirm", "onStop", "expand", "onRetry", "sendMessage", "onCancel"):
            with self.subTest(action=action):
                self.check({HOST: header()}, {HOST: header(f"<button onClick={{{action}}} />")}, action)
        # Only close/dismiss remain name-atomic inside the shell.
        for action in ("close", "onDismiss"):
            with self.subTest(action=action):
                self.check({HOST: header()}, {HOST: header(f"<button onClick={{{action}}} />")})

    def test_lazy_action_bar_alias_wash_is_reached_from_the_snapshot(self):
        # An already-mounted lazy bar gaining a new verb-named action must be inspected through the
        # lazy edge and blocked, not hidden by the atomic name exemption. The reader is the pure
        # in-memory snapshot (guard.compare never falls back to disk).
        lazy = 'const ExtraBar = lazy(() => import("./ExtraBar").then((m) => ({ default: m.ExtraBar })));'
        host = header("<Suspense><ExtraBar /></Suspense>", imports=lazy)
        bar = 'export function ExtraBar() { return <div><button onClick={already}>Old</button></div>; }'
        for added in ("onConfirm", "onStop", "expand"):
            with self.subTest(added=added):
                after_bar = bar.replace(
                    "</div>", f'<button onClick={{{added}}}>New</button></div>')
                failures = guard.compare({HOST: host, CHAT + "ExtraBar.tsx": bar},
                                         {HOST: host, CHAT + "ExtraBar.tsx": after_bar})
                self.assertTrue(any(added in failure for failure in failures), failures)
        # A genuine dismiss action added inside the same lazy bar stays exempt.
        dismiss_bar = bar.replace("</div>", '<button onClick={close}>X</button></div>')
        self.assertEqual(guard.compare({HOST: host, CHAT + "ExtraBar.tsx": bar},
                                       {HOST: host, CHAT + "ExtraBar.tsx": dismiss_bar}), [])

    def test_new_lazy_action_bar_and_direct_named_return_are_caught(self):
        base = {HOST: header()}
        # Bare lazy() with a default export mounts an unregistered control bar.
        bare = 'const ExtraBar = lazy(() => import("./ExtraBar"));'
        default_bar = 'export default function ExtraBar() { return <button onClick={exportAll} />; }'
        failures = guard.compare(base, {HOST: header("<ExtraBar />", imports=bare),
                                        CHAT + "ExtraBar.tsx": default_bar})
        self.assertTrue(any("ExtraBar" in f for f in failures), failures)
        self.assertTrue(any("exportAll" in f for f in failures), failures)
        # The direct `.then(m => m.ExtraBar)` named-return form must resolve the named child too.
        named = 'const ExtraBar = lazy(() => import("./ExtraBar").then((m) => m.ExtraBar));'
        named_bar = 'export function ExtraBar() { return <button onClick={exportAll} />; }'
        failures = guard.compare(base, {HOST: header("<ExtraBar />", imports=named),
                                        CHAT + "ExtraBar.tsx": named_bar})
        self.assertTrue(any("exportAll" in f for f in failures), failures)

    def test_lazy_import_edge_is_parsed_without_a_disk_tree(self):
        # CI archives only the guard package into $RUNNER_TEMP and runs the parser with cwd there and
        # no adjacent web/src tree. The lazy dynamic import edge must still be reported from the
        # inline snapshot so the Python host reachability can resolve its target.
        host = "web/src/views/chat/ShellHost.tsx"
        host_source = (
            'import React from "react";\n'
            'const ExtraBar = React.lazy(() => import("./ExtraBar").then((m) => ({ default: m.ExtraBar })));\n'
            "export function ShellHost() { return <ExtraBar />; }\n")
        config = guard.host_config(slots.local().web, slots.local())
        config.update({"sidebarPlacements": guard.SIDEBAR, "chromePlacements": guard.CHROME})
        request = {"config": config, "path": host, "files": {host: host_source}, "optional": False}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            package_dir = root / "scripts/ci/ui_governance"
            package_dir.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/ui_governance/web_ast.mjs", package_dir / "web_ast.mjs")
            self.assertFalse((root / "web/src").exists())
            process = subprocess.Popen(
                ["node", str(package_dir / "web_ast.mjs"), str(TYPESCRIPT), ""],
                cwd=root, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
            try:
                process.stdin.write(json.dumps(request) + "\n")
                process.stdin.flush()
                response = json.loads(process.stdout.readline())
                self.assertNotIn("error", response, response)
                summary = response["files"][host]
                self.assertEqual(summary["imports"]["ExtraBar"], ["./ExtraBar", "ExtraBar"])
            finally:
                process.stdin.close()
                process.wait(timeout=10)
                process.stdout.close()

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

    @unittest.skipUnless(TYPESCRIPT.is_file(), "requires npm ci in web (the scripts-only lane has no Web install)")
    def test_seam_aliases_resolve_from_snapshot_without_disk_tree(self):
        # Reproduce the CI layout: the guard package is archived into $RUNNER_TEMP and run with cwd there, with no
        # adjacent web/src tree. The parser must resolve seam aliases purely from the inline snapshot files.
        catalog = slots.local()
        config = guard.host_config(catalog.web, catalog)
        config.update({"sidebarPlacements": guard.SIDEBAR, "chromePlacements": guard.CHROME})
        caller = "web/src/views/SeamCaller.tsx"
        seam = "web/src/views/chat/chat-surface.tsx"
        caller_source = (
            'import { useChatSurface } from "./chat/chat-surface";\n'
            "export function Screen() { const { ChatView } = useChatSurface(); return <ChatView />; }\n")

        def request(target):
            host = f"web/src/views/chat/{target}.tsx"
            files = {
                caller: caller_source,
                seam: f'export {{ ChatView }} from "./{target}";\n',
                host: "export function ChatView() { return null; }\n",
            }
            return {"config": config, "path": caller, "files": files, "optional": False}

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            package_dir = root / "scripts/ci/ui_governance"
            package_dir.mkdir(parents=True)
            shutil.copy(ROOT / "scripts/ci/ui_governance/web_ast.mjs", package_dir / "web_ast.mjs")
            self.assertFalse((root / "web/src").exists())
            process = subprocess.Popen(
                ["node", str(package_dir / "web_ast.mjs"), str(TYPESCRIPT), ""],
                cwd=root, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
            try:
                aliases = {}
                for target in ("SeamBaseHost", "SeamMergedHost"):
                    process.stdin.write(json.dumps(request(target)) + "\n")
                    process.stdin.flush()
                    response = json.loads(process.stdout.readline())
                    self.assertNotIn("error", response, response)
                    summary = response["files"][caller]
                    self.assertEqual(summary["missingSeams"], [])
                    aliases[target] = summary["hookAliases"]["ChatView"]
            finally:
                process.stdin.close()
                process.wait(timeout=10)
                process.stdout.close()
            # One long-lived process serves both snapshots; a process-global path cache would leak base into merged.
            self.assertEqual(aliases["SeamBaseHost"], "web/src/views/chat/SeamBaseHost.tsx")
            self.assertEqual(aliases["SeamMergedHost"], "web/src/views/chat/SeamMergedHost.tsx")
            self.assertNotEqual(aliases["SeamBaseHost"], aliases["SeamMergedHost"])

    def test_seam_enrichment_keeps_base_and_merged_snapshots_isolated(self):
        caller = "web/src/views/SeamCaller.tsx"
        seam = "web/src/views/chat/chat-surface.tsx"
        caller_source = (
            'import { useChatSurface } from "./chat/chat-surface";\n'
            "export function Screen() { const { ChatView } = useChatSurface(); return <ChatView />; }\n")

        def resolve(target):
            host = f"web/src/views/chat/{target}.tsx"
            tree = {
                seam: f'export {{ ChatView }} from "./{target}";\n',
                host: "export function ChatView() { return null; }\n",
            }

            def read(paths):
                return {path: tree[path] for path in paths if path in tree}

            return guard.enrich_seam_module(self.parse, read, caller, caller_source)

        base = resolve("SeamBaseHost")
        merged = resolve("SeamMergedHost")
        self.assertEqual(base["hookAliases"]["ChatView"], "web/src/views/chat/SeamBaseHost.tsx")
        self.assertEqual(merged["hookAliases"]["ChatView"], "web/src/views/chat/SeamMergedHost.tsx")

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
