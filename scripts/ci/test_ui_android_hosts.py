"""Android shell suppliers must be verifiable from their declared slots alone."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import native_host_guard as guard, parity


ROOT = Path(__file__).resolve().parents[2]
SIDEBAR = 'android/app/src/main/java/persona/android/ui/ShellSidebarNavigation.kt'
MENUS = 'android/core/moduleapi/src/main/kotlin/persona/core/moduleapi/ModuleActions.kt'
SHELL = parity.ANDROID_CHAT + 'ConversationShell.kt'
STATUS = parity.ANDROID_CHAT + 'ChatStatusPanel.kt'


class AndroidShellHosts(unittest.TestCase):
    def compare(self, path, old, new):
        text = (ROOT / path).read_text(encoding='utf-8')
        self.assertEqual(text.count(old), 1, old)
        return guard.compare({path: text}, {path: text.replace(old, new)}, discover=set())

    def test_rebinding_existing_suppliers_is_detected(self):
        for path, old, new, expected in [
            (SIDEBAR, 'key = "inbox"', 'key = "extra"', 'SidebarOrganizerPage extra'),
            (MENUS, 'MenuSlot.SessionActions, ModuleActionTarget', 'MenuSlot.MessageActions, ModuleActionTarget',
             'actions MenuSlot.MessageActions'),
            (SHELL, 'MessageFooterAction.region', 'ComposerTool.region', 'ChatActionPlacement ComposerTool.region'),
            (SHELL, 'SecondaryPlacementRegion.Delivery', 'SecondaryPlacementRegion.InboxList',
             'SecondaryPlacement SecondaryPlacementRegion.InboxList'),
            (STATUS, 'onClick = { onDetails() }', 'onClick = { openExtra() }', 'StatusLine openExtra'),
        ]:
            with self.subTest(path=path, old=old):
                self.assertIn('1 new ' + expected, '\n'.join(self.compare(path, old, new)))

    def test_swapping_placements_between_properties_is_detected(self):
        text = (ROOT / SHELL).read_text(encoding='utf-8')
        for left, right, first, second in [
            ('messages', 'composer', 'MessageFooterAction.region', 'ComposerTool.region'),
            ('sidebar', 'delivery', 'SecondaryPlacementRegion.SidebarConversations', 'SecondaryPlacementRegion.Delivery'),
        ]:
            with self.subTest(left=left, right=right):
                swapped = text.replace(first, 'TEMP').replace(second, first).replace('TEMP', second)
                errors = guard.compare({SHELL: text}, {SHELL: swapped}, discover=set())
                self.assertEqual(len(errors), 2, errors)
                for owner, target in [(left, second), (right, first)]:
                    self.assertTrue(any(f'ConversationShell.{owner}:' in e and target in e for e in errors), errors)

    def test_presentation_and_inactive_status_do_not_add_controls(self):
        self.assertEqual(self.compare(SIDEBAR, 'icon = PersonaIcons.home', 'icon = PersonaIcons.todo'), [])
        self.assertEqual(self.compare(STATUS, 'sayState = false)', 'sayState = true)\n    StatusLine(state)'), [])
        self.assertEqual(self.compare(STATUS, 'onClick = { onDetails() }', 'onClick = null'), [])
        self.assertEqual(self.compare(SHELL, 'form, ComposerTool.region', 'form, region = ComposerTool.region'), [])
