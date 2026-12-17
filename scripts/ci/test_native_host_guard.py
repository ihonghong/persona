"""Incremental checks for native conversation, task and navigation hosts (#28869)."""
from pathlib import Path
import re
import sys
import time
import unittest
from unittest.mock import Mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import discovery, loom, native_host_guard as guard, parity, slots


CATALOG = slots.local()
ROOT = Path(__file__).resolve().parents[2]
CHAT = 'apple/Persona/Views/Chat/ChatView.swift'
SCREEN = parity.ANDROID_CHAT + 'ChatScreen.kt'
CHROME = parity.ANDROID_CHAT + 'ChatChrome.kt'
FOOTER = parity.ANDROID_CHAT + 'MessageActionBar.kt'
TASKS = 'android/feature/agents/src/main/kotlin/persona/feature/agents/taskskernel/'
ETS = 'harmony/entry/src/main/ets/'
INDEX = ETS + 'pages/Index.ets'
SHORTCUTS = ETS + 'components/ConversationHeaderShortcuts.ets'
LOOM = 'apple/Mac/Sources/PersonaMacLoom/Screens/'


def read(path):
    return (ROOT / path).read_text(encoding='utf-8')


def toolbar(contents):
    return '.toolbar { ToolbarItemGroup(placement: .topBarTrailing) { ' + contents + ' } }'


def app_bar(contents):
    return 'TopAppBar(title = { Text(name) }, actions = { ' + contents + ' })'


def collection(contents):
    return 'private collectChatActions(): ChatActionEntry[] { ' + contents + ' return sheets; }'


class NativeHosts(unittest.TestCase):
    def blocked(self, path, before, after, expected):
        failures = guard.compare({path: before}, {path: after})
        self.assertIn(expected, '\n'.join(failures))
        self.assertIn(path, '\n'.join(failures))

    def mutate(self, path, anchor, addition, expected, *, before=False):
        original = read(path)
        self.assertEqual(original.count(anchor), 1, anchor)
        replacement = addition + anchor if before else anchor + addition
        self.blocked(path, original, original.replace(anchor, replacement), expected)

    def test_real_native_baseline(self):
        started = time.perf_counter()
        sources = {path: read(path) for path in CATALOG.native_paths}
        self.assertEqual(guard.compare(sources, dict(sources)), [])
        self.assertLess(time.perf_counter() - started, 2)

    def test_swift_tool_views_with_extended_regex(self):
        path = guard.VIEWS + 'Chat/ToolViews.swift'
        sources = {path: read(path)}
        self.assertEqual(guard.compare(sources, sources), [])

    def test_all_apple_swift_files_parse(self):
        sources = sorted((ROOT / 'apple').rglob('*.swift'))
        self.assertIn(ROOT / 'apple/Shared/ChatStore.swift', sources)
        for path in sources:
            with self.subTest(path=path.relative_to(ROOT)):
                guard.Source(path.read_text(encoding='utf-8'), 'swift')

    def test_swift_bare_regex_and_division(self):
        regex = r'/<a href="([^"]*)">\(x<\/a>/'
        for prefix in ('', 'return ', 'let m = /* pattern */ ', 'case ', 'value ?? '):
            with self.subTest(prefix=prefix):
                self.assertEqual(guard.Source(prefix + regex, 'swift').words[-1], regex)
        for expr in ('a/b/c', '12 / 3 / 2', 'values[0]/n/2', 'f()/n/2', 'a /* comment */ /b/c',
                     'values.reduce(1, /) / 2', 'return /x\n/y', '/ x /'):
            with self.subTest(expr=expr):
                self.assertEqual(guard.Source(expr, 'swift').words.count('/'), 2)

    def test_swift_directives_and_raw_quotes(self):
        for directive in ('#if DEBUG', '#selector(open)', '#available(iOS 17, *)'):
            self.assertEqual(guard.Source(directive, 'swift').words, guard.TOKEN.findall(directive))
        self.assertEqual(guard.Source('#""""# + #"x"#', 'swift').words, ['#""""#', '+', '#"x"#'])

    def test_swift_pinned_argument_is_not_a_placement_member(self):
        before = 'actions(placement: placement, pinned: true)'
        after = 'actions(placement: placement, memoScope: scope, pinned: true)'
        self.assertEqual(guard.compare({CHAT: before}, {CHAT: after}), [])
        self.blocked(CHAT, 'show(placement.pinned)', 'show(all)', 'pinned')

    def test_all_production_loom_screens(self):
        screens = sorted((ROOT / LOOM).glob('*.loom'))
        self.assertIn(ROOT / LOOM / 'settings.loom', screens)
        for screen in screens:
            path = screen.relative_to(ROOT).as_posix()
            with self.subTest(path=path):
                if path.endswith('.test.loom'):
                    self.assertFalse(discovery.production(path))
                    continue
                self.assertTrue(discovery.production(path))
                original = read(path)
                edit = '// Button("unreachable") {}\n' + original.replace('spacing: 8', 'spacing: 12')
                edit += '\ncomponent Caption() { HStack { Text("Menu { Toggle() }") } }'
                self.assertEqual(guard.compare({path: original}, {path: edit}), [])
                self.blocked(path, original, original + '\nButton(l10n("Tools.Export")) { emit("export") }', 'export')

    def test_loom_bindings_nested_menus_and_atomic_operations(self):
        path = LOOM + 'settings.loom'
        for control in ('Menu(title: label) { Text(label) }', 'Toggle(isOn: $sync)', 'Switch(value: active)',
                        'SwitchRow(title: title, on: settings.sync, name: "sync")', 'Row(title: title).onTap { emit("open") }',
                        'NavItem(route: "tools", title: title, symbol: icon)'):
            self.blocked(path, '', control, control.split('(')[0] if not control.startswith('Row') else 'onTap')
        menu = 'Menu(label) { MenuItem(title) { emit("share") } }'
        self.blocked(path, menu, menu.replace('share', 'export'), 'export')
        self.blocked(path, read(path), read(path).replace('name: "launchAtLogin"', 'name: "sync"'), 'sync')
        button = 'Button(l10n("Common.Open")) { app.openWeb("/settings") }.color(.accent)'
        self.blocked(path, button, button.replace('/settings', '/tools'), '/tools')
        reformatted = 'HStack { Button("New title") { app.openWeb("/settings") }.padding(8) }'
        atomic = 'Button("Send") { emit("send") } Button(title) { app.copy(value) }'
        self.assertEqual(guard.compare({path: button}, {path: reformatted + atomic}), [])

    def test_registered_loom_shell_uses_shell_only_atomic_rule(self):
        # sidebar.loom is a registered core Loom shell host (catalog.native_paths). A new retry
        # button/tap must be reported under the narrow rule instead of the broad callback-name
        # exemption; only close/dismiss stay name-atomic there.
        sidebar = LOOM + 'sidebar.loom'
        retry_button = 'Button("Retry") { emit("retry") }'
        failures = guard.compare({}, {sidebar: retry_button})
        self.assertTrue(any('retry' in f and sidebar in f for f in failures), failures)

        retry_tap = 'Row(title: title).onTap { emit("retry") }'
        failures = guard.compare({}, {sidebar: retry_tap})
        self.assertTrue(any('retry' in f for f in failures), failures)

        for dismiss in ('Button("Close") { emit("close") }', 'Button("Dismiss") { emit("dismiss") }'):
            self.assertEqual(guard.compare({}, {sidebar: dismiss}), [], dismiss)

        # An unregistered Loom screen keeps the historical broad verb exemption (retry omitted).
        unregistered = LOOM + 'UnregisteredProbe.loom'
        self.assertNotIn(unregistered, CATALOG.native_paths)
        self.assertEqual(guard.compare({}, {unregistered: retry_button}), [])
        self.assertEqual(guard.compare({}, {LOOM + 'settings.loom': retry_button}), [])

        # The predicate is injectable and defaults to the broad matcher for backward compatibility.
        source = guard.Source(retry_button, 'loom')
        self.assertEqual(list(loom.actions(source)), [])
        self.assertEqual(list(loom.actions(source, is_atomic=discovery.shell_atomic)), [('Button', 'retry')])
        close_source = guard.Source('Button("Close") { emit("close") }', 'loom')
        self.assertEqual(list(loom.actions(close_source, is_atomic=discovery.shell_atomic)), [])

    def test_all_native_slot_declarations_are_live(self):
        for path, scopes in CATALOG.builders.items():
            with self.subTest(path=path):
                source = guard.Source(read(path), Path(path).suffix[1:])
                found = {scope for _, _, scope in guard.regions(path, source, scopes)}
                self.assertLessEqual(scopes, found)

    def test_go_linktray_host_is_recognized_only_as_the_managed_ui_surface(self):
        # The Windows Link tray is a Go host: its catalog and embedded web sources are valid slot sources.
        for path in (
            "server/internal/linktray/action_catalog.go",
            "server/internal/linktray/tray_panel_windows.go",
            "server/internal/linktray/tray_pair_windows.go",
            "server/internal/linktray/model.go",
            "server/internal/linktray/web/panel.js",
            "server/internal/linktray/web/pair.html",
            "server/internal/linktray/web/tokens.css",
        ):
            self.assertTrue(slots.valid_source(path), path)
        # Tests, artwork, the command assembly and ordinary server Go stay out of the UI host recognition.
        for path in (
            "server/internal/linktray/action_catalog_test.go",
            "server/internal/linktray/icons_test.go",
            "server/internal/linktray/art/helper-48.png",
            "server/cmd/persona-link/tray_windows.go",
            "server/internal/linktray/model.go.bak",
            "server/internal/link.go",
        ):
            self.assertFalse(slots.valid_source(path), path)
        # The registered Windows row is additive and every declared source exists in the tree.
        windows = [row for row in CATALOG.entries if row[0] == "persona-link" and row[1] == "windows-tray-menu"]
        self.assertTrue(windows)
        for path in CATALOG.source_paths:
            if path.startswith(discovery.GO_UI_HOST_PREFIX):
                self.assertTrue((ROOT / path).is_file(), path)

    def test_go_linktray_slot_declarations_are_live(self):
        # The lexical native guard parses only swift/kt/ets, so enforce Go liveness explicitly: every builder or
        # binding registered for the Windows Link row must still be declared in its source, or a rename/delete leaves
        # a stale slot (#34050 review P2).
        go_func = re.compile(r"func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)\b")
        js_func = re.compile(r"\bfunction\s+([A-Za-z_]\w*)\b")
        for entry in CATALOG.entries:
            if len(entry) < 6:
                continue
            client, surface, _adapter, path, role, name = entry[:6]
            if client != "persona-link" or surface != "windows-tray-menu":
                continue
            source = read(path)
            if path.endswith(".go"):
                self.assertIn(name, set(go_func.findall(source)),
                              f"{path}: registered {role} {name!r} has no Go function/method declaration")
            elif path.endswith(".js"):
                self.assertIn(name, set(js_func.findall(source)),
                              f"{path}: registered {role} {name!r} has no JS function declaration")

    def test_declared_native_hosts_supply_actions_without_page_discovery(self):
        sources = {path: read(path) for path in CATALOG.builders}
        exact = guard.snapshot(sources, CATALOG, guard.Source, set())
        covered = {path for path, scope, *_ in exact if scope != 'display'}
        self.assertEqual(set(sources) - covered, set())

    def test_production_bindings_without_page_discovery(self):
        assistant = 'android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt'
        cases = [
            (assistant, 'if (showDirectionMark) {', 'JIcon(extra, null)\nif (showDirectionMark) {', 'ConversationRow'),
            (assistant, 'isLeader && showDirectionBadges', 'isLeader', 'showDirectionBadges'),
            (assistant, '.pinned(SecondaryAction.ConversationDirectionMark)', '', 'secondary placement'),
            (ETS + 'components/AssistantChatMarks.ets', 'this.showDirectionBadges && this.isDirection',
             'this.isDirection', 'showDirectionBadges'),
            (ETS + 'components/SidebarDirectionEntry.ets', 'SymbolGlyph(this.showsDirectionBadge',
             'SymbolGlyph(extra)\nSymbolGlyph(this.showsDirectionBadge', 'SidebarConversationLabel'),
            (ETS + 'components/SidebarDirectionEntry.ets', 'this.showsDirectionBadge ?', 'true ?', 'showsDirectionBadge'),
            (INDEX, 'showDirectionBadges: this.showDirectionBadges', 'showDirectionBadges: true', 'showDirectionBadges'),
            (SCREEN, 'onFiles = chrome.onFiles', 'onFiles = null', 'ChatPageTopBar'),
            (TASKS + 'CoreTasksPanes.kt', 'onClick = onToggle', 'onClick = open', 'TasksSessionPaneToggle'),
            (ETS + 'components/ShellHoverDeck.ets', "'fold.hover.prev'", "'fold.hover.jump'", 'hoverDeckPill'),
            ('apple/PersonaWatch/PersonaWatchApp.swift', 'WatchSyncButton().watchCard()',
             'WatchSyncButton().watchCard(); Button(action: jump) { Text(title) }', 'watchos/'),
            ('apple/Vision/App/VisionShell.swift', 'Button(action: openNext)', 'Button(action: showAll)', 'visionos/'),
            ('apple/PersonaWidgets/PersonaControls.swift', 'OpenPersonaAgentsIntent()', 'OpenFilesIntent()', 'apple-widgets/'),
            ('apple/PersonaLink/App/Sources/PersonaLink/MenuView.swift', 'model.reconnect()', 'model.inspect()', 'persona-link/'),
            ('android/app/src/main/java/persona/android/assist/AssistOverlaySheet.kt',
             'onClick = onSelectMainConversation', 'onClick = jump', 'AssistConversationStrip'),
            ('android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialQuickSwitcher.kt',
             'role = Role.Button, onClick = onClick', 'role = Role.Button, onClick = share', 'android-spacepro/'),
            ('android/platform/shortcuts/src/main/kotlin/persona/platform/shortcuts/ShortcutPublisher.kt',
             'shortcut(context, ASK,', 'shortcut(context, SEARCH,', 'publishFixed'),
            (ETS + 'core/HomeShortcuts.ts', "shortcutId: 'quick_search', visible: false",
             "shortcutId: 'quick_search', visible: true", 'harmonyos/'),
        ]
        for path, old, new, expected in cases:
            with self.subTest(path=path):
                source = read(path)
                self.assertIn(old, source)
                failures = guard.compare({path: source}, {path: source.replace(old, new, 1)}, discover=set())
                self.assertIn(expected, '\n'.join(failures))

    def test_registered_row_icons_ignore_artwork_but_count_an_extra_mount(self):
        path = ETS + 'components/AssistantChatMarks.ets'
        before = read(path)
        icon = "SymbolGlyph($r('sys.symbol.compass'))"
        self.assertIn(icon, before)
        after = before.replace(icon, 'SymbolGlyph(otherSymbol)')
        self.assertEqual(guard.compare({path: before}, {path: after}, discover=set()), [])
        self.mutate(path, icon, '\nSymbolGlyph(otherSymbol)', 'AssistantChatTitle')

    def test_conversation_row_marks_use_the_host_and_condition_not_an_icon_name(self):
        android = 'android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt'
        for path, anchor, mark in (
            (guard.VIEWS + 'Assistant/AssistantSidebar.swift', 'if directionMarkVisible {',
             'DirectionRowIndicator(tinted: selected)'),
            (guard.VIEWS + 'Assistant/AutoConversationsView.swift', 'if directionMarkVisible {',
             'DirectionRowIndicator()'),
            (android, 'if (showDirectionMark) {', 'JIcon(extra, null)'),
            (ETS + 'components/AssistantChatMarks.ets', 'if (this.showDirectionBadges && this.isDirection)',
             "SymbolGlyph($r('sys.symbol.compass'))"),
        ):
            source = read(path)
            self.assertEqual(source.count(anchor), 1)
            for replacement in (anchor + ' ' + mark + '\n', 'PrioritySignal()\n' + anchor):
                with self.subTest(path=path, replacement=replacement):
                    self.blocked(path, source, source.replace(anchor, replacement), 'conversation-row')

    def test_conversation_mark_inherits_all_preceding_branch_conditions(self):
        path = guard.VIEWS + 'Assistant/AssistantSidebar.swift'
        source = read(path)
        branch = 'else if isShell {'
        self.assertEqual(source.count(branch), 1)
        self.blocked(path, source, source.replace(branch, branch.replace('isShell', 'false')), 'ConversationMark')
        restyled = source.replace('ConversationMark(id: s.sessionID)', 'ConversationMark(id: s.sessionID).padding(2)')
        self.assertNotEqual(source, restyled)
        self.assertEqual(guard.compare({path: source}, {path: restyled}), [])

    def test_nested_inline_else_preserves_both_conditions(self):
        source = guard.Source('{ if (outer) { if (first) EmptyView() else if (second) EmptyView() else Mark() } }', 'kt')
        marks = list(guard.row_marks(source, 0, {}))
        self.assertEqual(len(marks), 1)
        _, condition = marks[0]
        for name in ('outer', 'first', 'second'):
            self.assertIn(name, condition)
        self.assertEqual(condition.count('!'), 2)

    def test_loom_conversation_symbol_tracks_selection_and_extra_mounts(self):
        path = LOOM + 'sidebar.loom'
        source = read(path)
        for old, new in (
            ('displaySymbol(row, "pin")', 'row.isDirection == true ? "compass" : "pin"'),
            ('WorkIcon(symbol: symbol,', 'WorkIcon(symbol: row.isDirection ? "compass" : symbol,'),
            ('row.external == true || directionMarkVisible', 'true'),
            ('WorkIcon(symbol: symbol,', 'Image("star")\nWorkIcon(symbol: symbol,'),
        ):
            self.assertIn(old, source)
            self.blocked(path, source, source.replace(old, new), 'conversation-row')
        edited = source.replace('"pin"', '"other"').replace('spacing: 6', 'spacing: 9')
        self.assertEqual(guard.compare({path: source}, {path: edited}), [])

    def test_outer_chat_and_assistant_top_bars_and_page_content(self):
        for path in (SCREEN, 'android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt'):
            button = 'IconButton(onClick = onExtra) {} '
            self.mutate(path, 'topBar = { ', button, 'JPage.topBar')
            before = read(path)
            after = before.replace('JPage(', button + 'JPage(')
            self.assertNotEqual(before, after)
            self.blocked(path, before, after, "onExtra")

    def test_apple_action_collections_and_mac_menu(self):
        path = guard.VIEWS + 'Chat/MessageMenu.swift'
        self.mutate(path, 'var all: [Action] = []', '\n all.append(Action(placement: .extra, title: title, symbol: icon) {})', '.extra')
        self.mutate(path, 'var all: [Action] = []', '\n all.append(Action(title: title, symbol: icon) {})', 'action')
        self.mutate(CHAT, 'all.append(.terminal)', '\n all.append(.extra)', 'extra')
        self.mutate('apple/Mac/Sources/PersonaMac/StatusMenu.swift', 'menu.addItem(row)',
                    '\n menu.addItem(withTitle: title, action: #selector(open), keyEquivalent: "")', 'addItem')
        self.mutate('apple/Mac/Sources/PersonaMacKit/Shortcuts.swift', 'let all: [Shortcut] = [',
                    '\n Shortcut("j", [.command], .action(.jump), title: "Jump"),', 'jump')
        before = read(path)
        after = before.replace('placement: .quote, title: String(localized: "Quote")', 'placement: .quote, title: name')
        self.assertNotEqual(before, after)
        self.assertEqual(guard.compare({path: before}, {path: after}), [])

    def test_real_apple_toolbar_menu_and_action_factory(self):
        self.mutate(CHAT, 'ToolbarItemGroup(placement: .topBarTrailing) {', ' Button(action: extra) { Text(name) }', 'Button')
        self.mutate(CHAT, 'var moreMenuItems: some View {', ' Button("Extra") { open() }', 'Button')
        self.mutate('apple/Persona/Views/Chats/AgentActionMenu.swift', 'add(.pin, .session)', '\n add(.example)', 'example')
        self.mutate('apple/Persona/Views/Assistant/AssistantTopBar.swift', 'var drawerRow: some View {',
                    ' ShellCircleButton(symbol: icon, label: title, id: "new", action: run)', 'new')

    def test_status_menu_binds_each_item_to_its_selector_and_receiver(self):
        path = 'apple/Mac/Sources/PersonaMac/StatusMenu.swift'
        source = read(path)
        for old, new in [
            ('target: NSApp', 'target: controller.application'),
            ('target ?? self', 'target ?? controller'),
            ('controller.perform(.newChat)', 'controller.perform(.openFiles)'),
            ('#selector(openSession(_:))', 'Selector("exportSession:")'),
        ]:
            self.assertIn(old, source)
            self.blocked(path, source, source.replace(old, new, 1), path)
        for first, second in [('showCompatibilityGuide', 'checkCompatibilityAgain'), ('newChat', 'openSettings')]:
            a, b = '#selector(' + first + ')', '#selector(' + second + ')'
            swapped = source.replace(a, 'TEMP').replace(b, a, 1).replace('TEMP', b)
            self.blocked(path, source, swapped, second)
        before = 'func update() { let row = NSMenuItem(title: title, action: Selector("open:"), keyEquivalent: "")\n' \
                 'row.target = controller.window\nrow.action = actions.open\nmenu.addItem(row) }'
        for old, new in [('open:', 'share:'), ('controller.window', 'controller.tools'), ('actions.open', 'actions.share')]:
            self.blocked(path, before, before.replace(old, new), new)
        dynamic = 'func update() { let command = NSSelectorFromString("open:")\nadd(title, command) }'
        self.blocked(path, dynamic, dynamic.replace('open:', 'share:'), 'share:')
        after = source.replace('Action.NewChat', 'Action.StartChat').replace('key: "q"', 'key: "Q"')
        self.assertEqual(guard.compare({path: source}, {path: after}), [])

    def test_toolbar_wrappers_menu_and_placement_are_distinct(self):
        self.blocked(CHAT, '', 'ToolbarItem(placement: .primaryAction) { Shortcut() }', 'ToolbarItem')
        item = 'Button(action: open) { Label(title, systemImage: icon) }'
        self.blocked(CHAT, toolbar(item), toolbar(item + item), 'Button')
        self.blocked(CHAT, toolbar(item), toolbar(item.replace('open', 'export')), 'export')
        self.blocked(CHAT, toolbar('Menu { ' + item + ' } label: { icon }'), toolbar(item), 'Button')
        self.blocked(CHAT, toolbar(item), toolbar(item).replace('topBarTrailing', 'topBarLeading'), 'topBarLeading')
        self.blocked(CHAT, toolbar(item), toolbar(item + ' Menu("More") { Spacer() }'), 'Menu')

    def test_real_compose_named_and_trailing_slots_and_overflow(self):
        self.mutate(CHROME, 'if (sidesShown) JIconButton(', 'JIconButton(icon, label, onExtra)\n', 'JIconButton', before=True)
        self.mutate(CHROME, 'actions = buildList {', ' add(JAction(label, onClick = onExport))', 'JAction')
        self.mutate('android/feature/assistant/src/main/kotlin/persona/feature/assistant/AssistantScreen.kt',
                    '            actions = {\n', '                IconButton(onClick = onOpen) { Icon(image) }\n', 'IconButton')

    def test_compose_actions_only(self):
        button = 'IconButton(onClick = { open() }) { Icon(image) }'
        self.blocked(SCREEN, app_bar(''), app_bar(button), 'IconButton')
        menu = 'DropdownMenu(expanded, dismiss) { DropdownMenuItem(text = { Text(name) }, onClick = ::open) }'
        self.blocked(SCREEN, app_bar(button), app_bar(button + menu), 'DropdownMenuItem')
        self.blocked(SCREEN, app_bar(menu), app_bar(menu.replace('::open', '::export')), 'export')
        self.blocked(SCREEN, '', 'Body { ' + button + menu + ' }', 'IconButton')

    def test_message_bars_and_task_toolbars(self):
        button = 'IconButton(onClick = onExtra) { Icon(image) }\n'
        self.mutate(FOOTER, 'val buttons: @Composable () -> Unit = {', button, 'IconButton')
        self.mutate(FOOTER, 'for (button in actions) key(button.placement) {',
                    'QuickActionIconButton(onClick = onExtra)', 'QuickActionIconButton')
        for name in ('CoreTasksScreen.kt', 'CoreTaskDetailScreen.kt'):
            self.mutate(TASKS + name, 'actions = {', button, 'IconButton')
        self.mutate(TASKS + 'CoreTaskDetailScreen.kt', 'val actions = placement.menu(buildList {',
                    '\nadd(null to JAction(label, onClick = onExtra))', 'JAction')
        self.assertEqual(len(guard.compare({}, {
            FOOTER: 'fun ReplyFooterMetadata() { ' + button + ' }',
            TASKS + 'CoreTasksScreen.kt': 'JListPage(actions = {}) { item { ' + button + ' } }',
        })), 2)

    def test_apple_and_harmony_message_and_task_actions(self):
        swift = ' Button(action: extra) { Text(name) }'
        self.mutate(guard.VIEWS + 'Chat/MessageMenu.swift', 'ForEach(actions) { action in', swift, 'Button')
        self.mutate('apple/Persona/Features/TasksKernel/CoreTasksListView.swift', '.pageToolbar {', swift, 'Button')
        self.mutate('apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift',
                    'ToolbarItem(placement: .primaryAction) {', swift, 'Button')
        button = 'Button(label).onClick(run)\n'
        self.mutate(ETS + 'components/ConversationMessageFooter.ets', 'build() {', button, 'Button')
        tasks = ETS + 'components/CoreTasksView.ets'
        self.mutate(tasks, "if (this.boardPlacement.visibility.get('core/tasks.board-find') === 'more') {",
                    button, 'Button')
        self.mutate(tasks, 'ForEach(this.topTaskActions()', button, 'Button', before=True)
        self.blocked(tasks, '', '@Builder detailBody() { Row() { ' + button + ' } }', 'Button')

    def test_android_new_enum_cases_must_explicitly_hide(self):
        path = parity.ANDROID_HEADER
        original = read(path)
        for suffix in ('', ', UIPlacementVisibility.More', ', UIPlacementVisibility.Pinned',
                       ', icon(Extra.Hidden)', ', if (flag) UIPlacementVisibility.Hidden else UIPlacementVisibility.More'):
            with self.subTest(suffix=suffix):
                addition = 'Extra("extra", nested(a, b), icon' + suffix + '),\n'
                self.blocked(path, original, original.replace('    Overview(', addition + '    Overview('), 'Extra')
        for suffix in ('UIPlacementVisibility.Hidden', 'defaultVisibility = UIPlacementVisibility.Hidden,'):
            addition = 'Extra("extra", nested(a, b), icon, ' + suffix + '),\n'
            updated = original.replace('    Overview(', addition + '    Overview(')
            self.assertEqual(guard.compare({path: original}, {path: updated}), [])
        self.blocked(path, original, original.replace('"files"', '"example"'), 'example')

    def test_harmony_independent_model_action_like_31228(self):
        button = "Button({ type: ButtonType.Normal }) { Text(title) }.id('chat.reply.model.' + this.identity).onClick(() => { this.open = true; })"
        self.mutate(SHORTCUTS, 'build() {', button, 'Button')
        self.blocked(SHORTCUTS, 'build() { ' + button + ' }',
                     'build() { ' + button.replace('reply.model', 'reply.details') + ' }', 'reply.details')
        extra = '''if (eligible) sheets.push({ title: tr('model'), identity: 'chat.actions.extra_model',
                    group: 'controls', symbol: $r('sys.symbol.square'), action: () => { if (valid()) open(); } });'''
        self.mutate(INDEX, 'const sheets: ChatActionEntry[] = [];', extra, 'chat.actions.extra_model')
        self.blocked(INDEX, collection(extra), collection(extra.replace('extra_model', 'another')), 'chat.actions.another')
        self.blocked(INDEX, collection(extra), collection(extra + extra), 'extra_model')
        self.mutate(ETS + 'components/RemovalActions.ets', 'onDeleted: (deletedId: string) => void\n): void {',
                    extra, 'extra_model')

    def test_real_harmony_shortcuts_clickable_title_and_overflow(self):
        self.mutate(SHORTCUTS, 'build() {', "PhoneIconButton({identity: 'new', action: () => run()})", 'new')
        self.mutate(INDEX, '@Builder destinationMenus(name: string, param: Object) {',
                    "Text(title).onClick(() => this.open()).id('new')", 'new')
        self.mutate(ETS + 'components/SessionReviewMenu.ets', 'ForEach(this.actions.filter',
                    "MenuItem({ content: name }).onClick(run).id('new')\n", 'new', before=True)
        original = read(INDEX)
        self.blocked(INDEX, original, original.replace('actions: this.placedChatMenuActions',
                                                      'actions: this.chatMenuActions'), 'unfiltered')

    def test_harmony_hidden_binding_applies_only_to_filtered_collection(self):
        path = parity.HARMONY_CHAT
        action = "sheets.push({title: name, identity: 'chat.extra', action: run})"
        binding = "{ id: 'core/conversation.extra', menuID: 'chat.extra', defaultVisibility: 'hidden' }"
        before = {INDEX: collection(''), path: 'const HEADER_ACTIONS = []'}
        after = {INDEX: collection(action), path: 'const HEADER_ACTIONS = [' + binding + ']'}
        self.assertEqual(guard.compare(before, after), [])
        for change in (binding.replace('hidden', 'more'), binding.replace('chat.extra', 'chat.other'), ''):
            self.assertTrue(guard.compare(before, {**after, path: after[path].replace(binding, change)}))
        self.assertTrue(guard.compare(after, {**after, path: before[path]}))
        raw = "build() { PhoneIconButton({identity: 'chat.extra', action: run}) }"
        self.assertTrue(guard.compare(before, {**after, SHORTCUTS: raw}))
        self.assertTrue(guard.compare(after, {**after, INDEX: collection(action + action)}))
        self.assertTrue(guard.compare(after, {**after, SHORTCUTS: 'function overflowConversationActions() { return [' +
                                             "{ title: name, identity: 'chat.extra', action: run }]; }"}))

    def test_hidden_native_bindings_are_not_blanket_exceptions(self):
        path = parity.APPLE_HEADER
        swift = read(path).replace('case overview =', 'case example = "core/conversation.example"\n    case overview =')
        swift = swift.replace('case .overview, .newChat:', 'case .example: return .hidden\n        case .overview, .newChat:')
        button = 'Button(action: open) { Text(title) }'
        gated = 'if headerVisibility(.example) == .more { ' + button + ' }'
        before = {path: read(path), CHAT: toolbar('')}
        after = {path: swift, CHAT: toolbar(gated)}
        self.assertEqual(guard.compare(before, after), [])
        self.assertTrue(guard.compare(after, {**after, CHAT: toolbar(button)}))
        self.assertTrue(guard.compare(before, {**after, path: swift.replace('case .example: return .hidden',
                                                                          'case .example: return .more')}))
        path = parity.ANDROID_HEADER
        kotlin = read(path).replace('    Overview(', '    Extra("extra", label, icon, UIPlacementVisibility.Hidden),\n    Overview(')
        before = {path: read(path), CHROME: 'val optional = buildMap {}'}
        after = {path: kotlin, CHROME: 'val optional = buildMap { put(HeaderAction.Extra, JAction(label, onClick = run)) }'}
        self.assertEqual(guard.compare(before, after), [])
        self.assertTrue(guard.compare(after, {**after, CHROME: after[CHROME] + app_bar('IconButton(onClick = run) {}')}))

    def test_changed_blobs_use_merged_sources_and_recheck_unchanged_consumers(self):
        change = Mock(touched=['unrelated.kt'])
        self.assertEqual(guard.check(change, CATALOG), [])
        change.repo.blobs.assert_not_called()
        placement = parity.HARMONY_CHAT
        change.touched = [placement]
        change.repo.blobs.return_value = {
            placement: b"const HEADER_ACTIONS = [{ id:'core/conversation.extra', menuID:'extra', defaultVisibility:'hidden' }]",
            INDEX: collection("sheets.push({title: label, identity: 'extra', action: run})").encode(),
        }
        change.as_merged.return_value = {placement: b'const HEADER_ACTIONS = []'}
        self.assertIn(INDEX, '\n'.join(guard.check(change, CATALOG)))
        self.assertIn(INDEX, change.repo.blobs.call_args.args[1])
        self.assertNotIn(CHAT, change.repo.blobs.call_args.args[1])
        change.as_merged.return_value = {placement: object()}
        with self.assertRaisesRegex(ValueError, 'conflict'):
            guard.check(change, CATALOG)

    def test_stable_identity_in_existing_clickable_and_positional_controls(self):
        self.blocked(CHROME, app_bar('JIconButton(icon, label, onOld)'),
                     app_bar('JIconButton(icon, label, onNew)'), 'onNew')
        self.blocked(SHORTCUTS, "build() { Text(name).id('old').onClick(run) }",
                     "build() { Text(name).id('new').onClick(run) }", 'new')
        self.blocked(CHAT, toolbar('Menu(content: { Button(action: old) {} }, label: label)'),
                     toolbar('Menu(content: { Button(action: new) {} }, label: label)'), 'new')

    def test_real_navigation_factories(self):
        self.mutate('apple/Persona/DesignSystem/ShellTabBar.swift', 'let pins = TabPins.shown(model: model)',
                    '\nTab("Extra", value: .extra) { Extra() }', 'Tab')
        self.mutate('android/app/src/main/java/persona/android/ui/Root.kt', 'List<NavItem> = listOf(',
                    'NavItem(AppTab.Extra.name, name, icon, 0),', 'NavItem')
        self.mutate(INDEX, '@Builder shellMenu() {', 'Button(label).onClick(run)', 'Button')

    def test_cosmetics_callbacks_reformatting_and_debt_removal(self):
        for path, wrap, button in [
            (CHAT, toolbar, 'Button { old() } label: { Label("Old", systemImage: icon) }.tint(color)'),
            (SCREEN, app_bar, 'IconButton(onClick = { old() }) { Icon(icon, "Old", tint = color) }'),
            (INDEX, collection, 'sheets.push({title: "Old", identity: "stable", symbol: icon, action: () => { old() }})'),
        ]:
            with self.subTest(path=path):
                original = wrap(button)
                updated = original.replace('Old', 'New').replace('icon', 'other').replace('color', 'newColor')
                updated = updated.replace('old()', 'log(); old()').replace('{', '{\n    ')
                self.assertEqual(guard.compare({path: original}, {path: '\n' * 50 + updated}), [])
                self.assertEqual(guard.compare({path: original}, {path: wrap('')}), [])

    def test_lexical_noise_and_nested_delimiters(self):
        for path, wrap, noise in [
            (CHAT, toolbar, '/* a /* } */ Button {} */ let name = #"ToolbarItem { Button() }"#'),
            (CHAT, toolbar, 'let title = #"""\n#/ Button() }\n"""#'),
            (CHAT, toolbar, """let regex = #/['"`({]Button()/#"""),
            (CHAT, toolbar, 'let name = #""""#'),
            (CHAT, toolbar, r'let regex = line.wholeMatch(of: /["`}]Button()\(x\/y/)'),
            (CHAT, toolbar, r'let name = "\(line.contains(/["}]/))"'),
            (CHAT, toolbar, 'let regex = ##/prefix/#Button()[}]/##'),
            (CHAT, toolbar, 'let regex = #/\nButton()\n[")]\n/#'),
            (SCREEN, app_bar, 'val title = """ }\nIconButton(onClick = {}) { } """ // }\n'),
            (INDEX, collection, "let title = `} \n Button().onClick(f)`; /* sheets.push({ action: f }) */"),
            (INDEX, collection, r"""const p = /['"`({]Button()\/[^/]*\/\*|$/g; /* glob foo/* Button() */"""),
            (INDEX, collection, r'''const q = `x ${/["`}]Button()/.test(y) ? a / b : /^[a-z]:\//i.test(z)}`;'''),
            (CHAT, toolbar, r'let title = "\(localized("Button { action() }") )"'),
            (SCREEN, app_bar, 'val title = "${localized("IconButton(onClick = run)")}"'),
            (INDEX, collection, 'const copy = `text ${format(`Button().onClick(run)`)}`;'),
        ]:
            with self.subTest(path=path, noise=noise):
                self.assertEqual(guard.compare({path: wrap('')}, {path: wrap(noise)}), [])
                self.blocked(path, wrap(''), wrap(noise + '\nButton() {}'), 'Button')
        with self.assertRaisesRegex(ValueError, 'ChatScreen'):
            guard.compare({}, {SCREEN: 'TopAppBar(actions = { IconButton() }) {'})
        with self.assertRaisesRegex(ValueError, 'unterminated regex'):
            guard.Source('let regex = ##/missing/#', 'swift')

    def test_harmony_sources_parse_with_js_regex_literals_and_non_nested_comments(self):
        # Division stays division while regex literals in expression positions skip quotes, backticks,
        # escaped slashes, character-class slashes, and /* sequences cleanly.
        division = guard.Source('const ratio = total / count + (a + b) / c;', 'ets')
        self.assertEqual(division.words.count('/'), 2)
        for sample in (
            r'''const tok = /(?:[\w./]+|'[^']*'|"[^"\\$`]*")+/gy;''',
            r"const path = !v.startsWith('//') && (/^[a-z]:\//i.test(v) || !/^[^/]+:/.test(v));",
            r"/* matches glob foo/* cleanly */ const cleaned = raw.replace(/^\.\//, '');",
            r"if (ok) { run(); } /[\"'`]/.test(text);",
        ):
            with self.subTest(sample=sample):
                guard.Source(sample, 'ets')
        root = ROOT / 'harmony' / 'entry' / 'src' / 'main' / 'ets'
        failures = []
        count = 0
        for path in sorted(root.rglob('*')):
            if path.suffix in ('.ts', '.ets'):
                count += 1
                try:
                    guard.Source(path.read_text(encoding='utf-8'), path.suffix.lstrip('.'))
                except ValueError as error:
                    failures.append(f'{path.relative_to(ROOT)}: {error}')
        self.assertGreater(count, 0)
        self.assertEqual(failures, [])

    def test_conditional_content_controls_31079_and_31324(self):
        form = ETS + 'components/InteractionDecisionForm.ets'
        tray = parity.ANDROID_CHAT + 'AssistantParkedTray.kt'
        self.assertIn('this.canClarify()', read(form))
        self.assertIn('wait.watch', read(tray))
        for path, source in {
            form: read(form), tray: read(tray),
            INDEX: '@Builder approval() { if (this.canClarify()) Button(label).onClick(ask) }',
            SCREEN: 'fun Tray() { wait.watch?.let { IconButton(onClick = check) {} } }',
            CHAT: 'var card: some View { Button(action: inspect) { Text(label) } }',
        }.items():
            self.blocked(path, '', source, 'Button')
        self.assertEqual(guard.compare({}, {CHAT: '.toolbar { ToolbarItem(placement: .cancellationAction) { Button("Cancel") {} } }'}), [])

    def test_real_equal_count_rebinding_and_filter_bypasses(self):
        for path, old, new in [
            (TASKS + 'CoreTaskDetailScreen.kt', 'TaskQuiet to JAction', 'null to JAction'),
            (TASKS + 'CoreTaskDetailScreen.kt', '.filter(placement::pinned)', ''),
            (guard.VIEWS + 'Chat/MessageMenu.swift', 'if shows(.quote)', 'if true'),
            (guard.VIEWS + 'Chat/MessageMenu.swift', 'compactMap { byID[$0] }', 'compactMap { byID[$0] } + all'),
            ('apple/Mac/Sources/PersonaMac/StatusMenu.swift', '#selector(showCompatibilityGuide)', '#selector(showWindow)'),
            (SHORTCUTS, "visibility !== 'hidden'", 'true'),
        ]:
            with self.subTest(path=path, old=old):
                source = read(path)
                self.assertIn(old, source)
                self.blocked(path, source, source.replace(old, new, 1), path)

    def test_message_menu_can_retire_direct_passes_but_must_keep_eligibility(self):
        path = ETS + 'components/Conversation.ets'
        gate = "if (id === 'core/message.translate' ? !this.showMenuTranslation(message) : !this.messageMore(id)) return false;"
        bypass = "if (id === 'ask-side' || id === 'send-to-main' || id === 'read-aloud') return true;"
        filtered = read(path).replace(bypass, '')
        self.assertIn(gate, filtered)
        before = filtered.replace(gate, bypass + gate)
        for branch in ('', "if (id === 'read-aloud') { return true; }"):
            self.assertEqual(guard.compare({path: before}, {path: before.replace(bypass, branch)}), [])
        self.blocked(path, before, before.replace(bypass, bypass.replace("'ask-side'", "'extra'")), 'extra')
        self.blocked(path, filtered, before, 'direct pass')
        self.blocked(path, filtered, filtered.replace(gate, ''), 'filter')
        self.blocked(path, filtered, filtered.replace('!this.messageMore(id)', 'false'), 'filter')
        self.blocked(path, filtered, filtered.replace("this.messagePlacements.visibility.get(id) === 'more'", 'true'),
                     'messageMore')
        self.blocked(path, filtered, filtered.replace('this.messageMenuIds(message, entry === undefined)', 'ids'),
                     'messageMenuIds')

    def test_secondary_menu_keeps_existing_null_actions_and_accepts_dismiss_only(self):
        path = TASKS + 'CoreTaskDetailScreen.kt'
        source = read(path)
        anchor = 'val actions = placement.menu(buildList {'
        self.assertIn(anchor, source)
        # Managed shell hosts keep only the dismiss-only name exemption; a dismiss call that closes
        # the sheet is still a harmless surface operation.
        for action in ('JAction(label, onClick = { sheet.dismiss() })',
                       'JAction(label, onClick = ::close)'):
            after = source.replace(anchor, anchor + ' add(null to ' + action + ')')
            self.assertEqual(guard.compare({path: source}, {path: after}), [])
        # The broader verb family is rename-washable in a shell and must now be counted as a real action.
        for action in ('JAction(label, onClick = onRetry)', 'JAction(title, icon) { onCopy() }',
                       'JAction(label, onClick = ::cancel)', 'JAction(title, icon) { openTerminal() }',
                       'JAction(label, onClick = onExport)', 'JAction(title, onClick = { export() })',
                       'JAction(label, onClick = onCopyReport)'):
            self.mutate(path, anchor, ' add(null to ' + action + ')', 'null to JAction')
        before = 'add(null to JAction(label, icon) { openTerminal() })'
        self.blocked(path, before, before.replace('openTerminal', 'openFiles'), 'openFiles')
        after = 'add(null to JAction(other, onClick = ::openTerminal))'
        self.assertEqual(guard.compare({path: before}, {path: after}), [])
        before = 'add(null to JAction(title, onClick = { onDismissCardMenu(); onDeleteColumn(col) }))'
        self.blocked(path, before, before.replace('onDeleteColumn', 'onExportColumn'), 'onExportColumn')
        for action in ('openTerminal', 'onCopy'):
            before = 'add(SecondaryAction.LinkOpen to JAction(title) { ' + action + '() })'
            self.blocked(path, before, before.replace('SecondaryAction.LinkOpen', 'null'), 'null to JAction')

    def test_android_post_order_menu_appends(self):
        path = TASKS + 'CoreTaskDetailScreen.kt'
        for expr in ('placement.menu(buildList { add(item) })', 'directory.menu(entries)',
                     'placement.order(listOf(TaskQuiet)).filter(placement::pinned).map { actions[it] }'):
            for appended in (' + listOf(extra)', '.plus(extra)'):
                self.blocked(path, expr, expr + appended, 'after ordering')
            assigned = 'val actions = ' + expr + '\nreturn actions'
            self.blocked(path, assigned, assigned + ' + extras', 'after ordering')
        self.assertEqual(guard.compare({}, {path: 'val text = title + suffix\nval options = rows + extra'}), [])
        independent = 'fun menu() { val rows = placement.menu(items) } fun labels() { return rows + extra }'
        self.assertEqual(guard.compare({path: independent}, {path: independent.replace('extra', 'suffix')}), [])

    def test_composer_choices_and_visible_tools(self):
        path = ETS + 'components/ConversationComposerTools.ets'
        source = read(path)
        choice = "new ComposerChoice(session, 'knowledge', tr('knowledge'), Symbols.document)"
        self.assertIn(choice, source)
        self.assertEqual(guard.compare({path: source}, {path: source.replace(choice, choice.replace(
            "tr('knowledge'), Symbols.document", "tr('new_title'), Symbols.apps"))}), [])
        self.blocked(path, source, source.replace(choice, choice + ", new ComposerChoice(session, 'extra', title)"),
                     'extra')
        self.mutate(path, 'return choices;', 'choices.push(existing); ', 'choices', before=True)
        self.mutate(path, 'const choices: ComposerChoice[] = [];', "groups.set('extra', local); ", 'extra', before=True)
        self.mutate(path, "case 'core/composer.open-attachments': return true;",
                    "case 'extra': return true;", 'extra')
        self.blocked(path, source, source.replace('default: return false;', 'default: return true;'), 'default')
        self.blocked(path, source, source.replace('this.ordered.filter', 'this.ordered.map'), 'filter')
        self.blocked(path, source, source.replace('switch (id)', 'if (true) return true; switch (id)'), 'direct pass')
        self.blocked(path, source, source.replace('ForEach(this.visibleTools,', 'ForEach(this.ordered,'), 'visibleTools')
        for check in ("inMore(layout, 'core/composer.model')", "choice.placed(layout)"):
            self.blocked(path, f'if ({check}) choices.push(choice)', 'if (true) choices.push(choice)', check.split('(')[0])

    def test_composer_can_filter_all_candidates_instead_of_individual_groups(self):
        path = ETS + 'components/ConversationComposerTools.ets'
        old = "if (inMore(layout, 'core/composer.model')) groups.set('core/composer.model', [choice]);"
        new = '''for (const choice of candidates) {
          if (!choice.placed(layout)) continue;
          groups.set(choice.placementID, [choice]);
        }'''
        self.assertEqual(guard.compare({path: old}, {path: new}), [])
        self.blocked(path, new, new.replace('!choice.placed(layout)', 'false'), 'choice.placed')

    def test_body_controls_and_essential_paths(self):
        # Registered shell app bars keep only the dismiss-only name exemption.
        for operation in ('close', 'dismiss', 'onClose', 'handleDismiss'):
            self.assertFalse(guard.compare({}, {SCREEN: app_bar('Button(onClick = ' + operation + ') {}')}))
        # The broad verb family used to be exempt; a shell callback named onConfirm/onStop/... is a
        # rename-washed business action and must be counted as a new controlled entry.
        for operation in ('onConfirm', 'cancel', 'onCancel', 'onRetry', 'onCopy', 'sendMessage',
                           'onApprove', 'pairDevice', 'expand', 'onStop'):
            failures = guard.compare({}, {SCREEN: app_bar('Button(onClick = ' + operation + ') {}')})
            self.assertTrue(any(operation in failure for failure in failures),
                            f"{operation} should be blocked in a shell: {failures}")
        self.blocked(CHAT, toolbar('Button { open() }'), toolbar('Button { export() }'), 'export')
        self.blocked(SCREEN, 'if (enabled) { Switch(checked, onCheckedChange = setMode) }',
                     'Switch(checked, onCheckedChange = setMode)', 'Switch')

    def test_shell_rename_alias_cannot_wash_a_business_action(self):
        # `val expand = onOpen` then `IconButton(onClick = expand)` is the SpacePro-style alias
        # laundering: the guard must key on the shell-only rule and count `expand` as a real target.
        alias = ('val expand = onOpen\n'
                 'TopAppBar(title = { Text(name) }, actions = { '
                 'IconButton(onClick = expand) { Icon(image) } })')
        failures = guard.compare({}, {SCREEN: alias})
        self.assertTrue(any('expand' in f for f in failures), failures)
        # The same alias inside the registered SpacePro host path is strict too.
        spacepro = 'android/spacepro/src/main/kotlin/persona/spacepro/ui/SpatialQuickSwitcher.kt'
        spacepro_snippet = (
            'fun Probe(onOpen: () -> Unit) {\n'
            '    val expand = onOpen\n'
            '    Row { IconButton(onClick = expand) { Icon(image) } }\n'
            '}')
        failures = guard.compare({}, {spacepro: spacepro_snippet})
        self.assertTrue(any('expand' in f for f in failures), failures)
        # Even a dismiss-shaped alias is not name-atomic unless its final segment is exactly
        # close/dismiss: `val dismissSheet = ::dismiss` renames the target and is counted as a real
        # action so the alias cannot launder it either. Only a direct close/dismiss target stays clean.
        dismiss = ('val dismissSheet = ::dismiss\n'
                   'TopAppBar(title = { Text(name) }, actions = { '
                   'IconButton(onClick = dismissSheet) { Icon(image) } })')
        self.assertTrue(any('dismissSheet' in f for f in guard.compare({}, {SCREEN: dismiss})))
        direct_dismiss = ('TopAppBar(title = { Text(name) }, actions = { '
                          'IconButton(onClick = { sheet.dismiss() }) { Icon(image) } })')
        self.assertEqual(guard.compare({}, {SCREEN: direct_dismiss}), [])

    def test_extra_control_camel_case_regex(self):
        # An extra control is an uppercase-leading class name ending in a known
        # control suffix. LowerCamel call sites and ordinary views do not match.
        for word in ('CapsuleControl', 'FooButton', 'BarToggle'):
            with self.subTest(word=word):
                self.assertTrue(guard.extra_control(word))
        for word in ('fooButton', 'NormalView'):
            with self.subTest(word=word):
                self.assertFalse(guard.extra_control(word))

    def _positional_entries(self, source):
        parsed = guard.Source(source, 'kt')
        return list(guard.actions('android/platform/capsule/Probe.kt', parsed, 0,
                                  len(parsed.words), 'probe'))

    def test_positional_actions_extract_key_and_dispatch_by_position(self):
        self.assertEqual(guard.POSITIONAL_ACTIONS['CapsuleControl'], (1, 2))
        self.assertEqual(guard.POSITIONAL_ACTIONS['setOnClickPendingIntent'], (0, 1))
        # CapsuleControl(label, stableTag, onClick): the stable ID is argument 1
        # and the dispatch is argument 2; the presentation label is ignored.
        capsule = (
            'fun probe() {\n'
            '    CapsuleControl(label, "capsule.more", { showMenu(CapsuleMenu.More) })\n'
            '}'
        )
        self.assertEqual(self._positional_entries(capsule),
                         [('probe', 'CapsuleControl', 'capsule.more', 'showMenu')])
        capsule_atomic = 'fun probe() { CapsuleControl(label, "capsule.close", onClose) }'
        self.assertEqual(self._positional_entries(capsule_atomic),
                         [('probe', 'CapsuleControl', 'capsule.close', 'onClose')])
        # setOnClickPendingIntent(viewId, pendingIntent): the view ID is argument
        # 0 and the PendingIntent dispatch is argument 1.
        pending = (
            'fun probe() {\n'
            '    setOnClickPendingIntent(R.id.quota_card, '
            'PendingIntent.getActivity(context, 0, open, 0))\n'
            '}'
        )
        self.assertEqual(self._positional_entries(pending),
                         [('probe', 'setOnClickPendingIntent', 'R.id.quota_card', 'getActivity')])
        pending_bare = 'fun probe() { setOnClickPendingIntent(R.id.refresh, pendingIntent) }'
        self.assertEqual(self._positional_entries(pending_bare),
                         [('probe', 'setOnClickPendingIntent', 'R.id.refresh', 'pendingIntent')])

    def test_positional_actions_reject_short_and_lookalike_sources(self):
        for source in (
            # Fewer arguments than the key/target positions require.
            'fun probe() { CapsuleControl(label, "capsule.more") }',
            'fun probe() { setOnClickPendingIntent(R.id.only) }',
            # Membership is exact and case-sensitive, not a substring or lowerCamel match.
            'fun probe() { capsuleControl(label, "tag", { go() }) }',
            'fun probe() { setOnClickPendingIntentExtra(R.id.x, y) }',
        ):
            with self.subTest(source=source):
                self.assertEqual(self._positional_entries(source), [])


if __name__ == '__main__':
    unittest.main()
