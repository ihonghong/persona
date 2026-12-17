"""Regressions for install-time declarations. No simulator or generated project needed."""
import json
from pathlib import Path
import plistlib
import subprocess
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import discovery, system_surfaces as surfaces

ROOT = Path(__file__).resolve().parents[2]
PROJECT = "apple/project.yml"
INFO = "apple/Persona/Resources/Info.plist"
ANDROID = "android/app/src/main/AndroidManifest.xml"
MODULE = "harmony/entry/src/main/module.json5"
SHORTCUTS = "harmony/entry/src/main/resources/base/profile/shortcuts_config.json"


def manifest(nodes, attributes=""):
    return (f'<manifest xmlns:a="http://schemas.android.com/apk/res/android"><application {attributes}>'
            f'{nodes}</application></manifest>').encode()


def module(**fields):
    return json.dumps({"module": fields}).encode()


class SystemSurfacesTests(unittest.TestCase):
    def test_production_discovery(self):
        for path in (PROJECT, INFO, "apple/siri-calls.yml", "apple/Persona/Resources/Persona.entitlements",
                     ANDROID, "android/platform/shortcuts/src/main/AndroidManifest.xml", MODULE, SHORTCUTS):
            self.assertTrue(discovery.system_manifest(path) and discovery.production(path), path)
        for path in ("apple/PersonaTests/Info.plist", "android/app/src/androidTest/AndroidManifest.xml",
                     "android/app/src/debug/AndroidManifest.xml", "harmony/entry/src/ohosTest/module.json5",
                     "harmony/entry/src/main/resources/base/element/penkit_widgets_shortcuts.json"):
            self.assertFalse(discovery.system_manifest(path), path)

    def test_shipped_graphs_and_non_public_edits(self):
        tracked = subprocess.check_output(["git", "-C", str(ROOT), "ls-files", "apple", "android", "harmony"],
                                          encoding="utf-8")
        files = {p: (ROOT / p).read_bytes() for p in tracked.splitlines() if discovery.system_manifest(p)}
        self.assertEqual(surfaces.failures(files, files), [])
        info = plistlib.loads(files[INFO])
        info.update(CFBundleVersion="42", CFBundleIdentifier="example.app", NSCameraUsageDescription="New copy")
        info["CFBundleURLTypes"][0]["CFBundleURLSchemes"].reverse()
        edited = {
            PROJECT: files[PROJECT].replace(b"$(MARKETING_VERSION)", b"2.1").replace(b"Automatic", b"Manual"),
            INFO: plistlib.dumps(info),
            ANDROID: files[ANDROID].replace(b"${appLabel}", b"New label").replace(
                b"</manifest>", b'<uses-permission android:name="android.permission.VIBRATE"/></manifest>'),
            MODULE: files[MODULE].replace(b"phone_pair_camera_reason", b"revised_copy").replace(b"1.0.0", b"1.1.0"),
            SHORTCUTS: files[SHORTCUTS].replace(b"shortcut_ask_persona", b"new_label"),
        }
        for path, data in edited.items():
            self.assertNotEqual(files[path], data)
        self.assertEqual(surfaces.failures(files, {**files, **edited}), [])

        # Keep the same counts while replacing shipped products and registrations.
        widgets = "android/platform/shortcuts/src/main/AndroidManifest.xml"
        for path, entry in ((PROJECT, "PersonaVisionWidgets"), (widgets, "SafePauseWidgetReceiver"),
                            (MODULE, "PersonaShareExtensionAbility"), (SHORTCUTS, "new_chat")):
            with self.subTest(path=path):
                earlier = {**files, path: files[path].replace(entry.encode(), b"EarlierEntry")}
                self.assertIn(entry, str(surfaces.failures(earlier, files)))

    def test_android_exported_components_and_default_off(self):
        for kind in ("activity", "activity-alias", "receiver", "service", "provider"):
            node = f'<{kind} a:name=".Public" a:exported="true"/>'
            public = {ANDROID: manifest(node)}
            for closed in (manifest(node.replace("true", "false")), manifest(node, 'a:enabled="false"'),
                           manifest(node.replace("/>", ' a:enabled="false"/>'))):
                with self.subTest(kind=kind, closed=closed):
                    self.assertFalse(surfaces.failures({}, {ANDROID: closed}))
                    self.assertFalse(surfaces.failures(public, {ANDROID: closed}))
                    self.assertIn(".Public", str(surfaces.failures({ANDROID: closed}, public)))
            self.assertFalse(surfaces.failures(public, {ANDROID: None}))

    def test_new_filters_and_metadata_on_existing_components(self):
        for kind, extra in (
            ("activity-alias", '<intent-filter><action a:name="android.intent.action.MAIN"/>'
             '<category a:name="android.intent.category.LAUNCHER"/></intent-filter>'),
            ("service", '<intent-filter><action a:name="android.service.quicksettings.action.QS_TILE"/></intent-filter>'),
            ("receiver", '<intent-filter><action a:name="android.appwidget.action.APPWIDGET_UPDATE"/></intent-filter>'),
            ("activity", '<meta-data a:name="android.app.shortcuts" a:resource="@xml/shortcuts"/>'),
        ):
            with self.subTest(kind=kind):
                node = f'<{kind} a:name=".Existing" a:exported="true">{{}}</{kind}>'
                base = {ANDROID: manifest(node.format(""))}
                added = {ANDROID: manifest(node.format(extra))}
                self.assertTrue(surfaces.failures(base, added))
                self.assertFalse(surfaces.failures(added, base))
                self.assertFalse(surfaces.failures({}, {ANDROID: manifest(node.format(extra).replace(
                    'a:name=".Existing"', 'a:name=".Existing" a:enabled="false"'))}))

    def test_android_new_paths_on_an_existing_view_filter(self):
        route = '<data a:scheme="example" a:host="open" {}/>'
        node = ('<activity a:name=".Main" a:exported="true"><intent-filter>'
                '<action a:name="android.intent.action.VIEW"/>{}</intent-filter></activity>')
        old = route.format('a:path="/existing"')
        base = {ANDROID: manifest(node.format(old))}
        for key in ("pathSuffix", "pathAdvancedPattern"):
            with self.subTest(key=key):
                extra = route.format(f'a:{key}="/new"')
                added = {ANDROID: manifest(node.format(old + extra))}
                self.assertIn(key, str(surfaces.failures(base, added)))
                self.assertFalse(surfaces.failures(added, base))
                self.assertFalse(surfaces.failures(added, {ANDROID: manifest(node.format(extra + old))}))

    def test_android_shortcuts_bind_to_their_public_host(self):
        source = "android/app/src/main/res/xml/actions.xml"
        host = ('<activity a:name=".Home" a:exported="true">'
                '<meta-data a:name="android.app.shortcuts" a:resource="@xml/actions"/></activity>')
        xml = (b'<shortcuts xmlns:android="http://schemas.android.com/apk/res/android">'
               b'<shortcut android:shortcutId="archive"/></shortcuts>')
        base = {ANDROID: manifest(host), source: xml}
        self.assertIn("archive", str(surfaces.failures({source: xml}, base)))
        other = {**base, "android/other/src/main/res/xml/actions.xml": xml.replace(b"archive", b"save")}
        self.assertFalse(surfaces.failures(base, other))
        disabled = xml.replace(b"/>", b' android:enabled="false"/>')
        self.assertFalse(surfaces.failures({ANDROID: manifest('<activity a:name=".Home" a:exported="true"/>')},
                                           {**base, source: disabled}))
        self.assertFalse(surfaces.failures(base, {**base, source: disabled}))
        for closed in (host.replace("true", "false"), host.replace("<activity", '<activity a:enabled="false"')):
            self.assertFalse(surfaces.failures({}, {ANDROID: manifest(closed), source: xml}))
        with self.assertRaisesRegex(ValueError, "expected shortcuts"):
            surfaces.failures(base, {**base, source: b"<wrong/>"})

    def test_harmony_linked_agent_cards_and_skills(self):
        path = "harmony/entry/src/main/resources/base/profile/agent_config.json"
        original = {p: (ROOT / p).read_bytes() for p in (MODULE, path)}
        profile = json.loads(original[path])
        card = profile["agentCards"][0]
        card.update(version="2.0.0", description="Updated copy")
        card["skills"].reverse()
        self.assertFalse(surfaces.failures(original, {**original, path: json.dumps(profile).encode()}))
        card["skills"].append({"id": "export_notes"})
        profile["agentCards"].append({"agentId": "other_card", "skills": []})
        added = {**original, path: json.dumps(profile).encode()}
        findings = surfaces.failures(original, added)
        for entry in ("export_notes", "other_card"):
            self.assertIn(entry, str(findings))
        self.assertFalse(surfaces.failures(added, original))
        self.assertFalse(surfaces.failures({path: original[path]}, {path: added[path]}))
        private = module(extensionAbilities=[{"name": "Internal", "type": "agent", "exported": False,
                                             "metadata": [{"name": "ohos.extension.agent",
                                                           "resource": "$profile:agent_config"}]}])
        self.assertFalse(surfaces.failures({}, {MODULE: private, path: added[path]}))

    def test_apple_public_products_includes_and_unrelated_dependencies(self):
        base = {PROJECT: b"targets:\n  App:\n    type: application\n"}
        private = base[PROJECT] + (b"    dependencies: [{package: Helper}]\n    settings: {SWIFT_VERSION: 6}\n"
                                   b"  Kit: {type: framework}\n  Unit: {type: bundle.unit-test}\n")
        self.assertFalse(surfaces.failures(base, {PROJECT: private}))
        widget = {PROJECT: private + b"  Face: {type: app-extension, platform: watchOS}\n"}
        self.assertIn("Face", str(surfaces.failures(base, widget)))
        self.assertFalse(surfaces.failures(widget, base))
        for flag, file, entry in (("CARPLAY_VOICE", "carplay-voice-entitlements.yml", "carplay-voice"),
                                  ("META_WEARABLES", "meta-wearables.yml", "Wearables"),
                                  ("SIRI_CALLS", "siri-calls.yml", "PersonaCallIntents")):
            with self.subTest(flag=flag):
                project = f"include:\n  - path: {file}\n"
                app = "targets: {Persona: {type: application}}"
                overlay = "apple/" + file
                off = {PROJECT: (project + "    enable: ${PERSONA_" + flag + "}\n" + app).encode(),
                       overlay: (ROOT / overlay).read_bytes()}
                on = {**off, PROJECT: (project + app).encode()}
                self.assertFalse(surfaces.failures({PROJECT: app.encode()}, off))
                self.assertIn(entry, str(surfaces.failures(off, on)))
                self.assertFalse(surfaces.failures(on, off))

    def test_apple_plist_and_inline_properties(self):
        for props in (
            {"CFBundleURLTypes": [{"CFBundleURLSchemes": ["example"]}]},
            {"NSUserActivityTypes": ["Export"]}, {"INIntentsSupported": ["ExportIntent"]},
            {"UIApplicationShortcutItems": [{"UIApplicationShortcutItemType": "export"}]},
            {"AppShortcuts": [{"intent": "ExportIntent"}]},
            {"NSSupportsLiveActivities": True},
            {"NSExtension": {"NSExtensionPointIdentifier": "com.apple.widgetkit-extension"}},
            {"NSExtension": {"NSExtensionPointIdentifier": "com.apple.share-services"}},
            {"NSExtension": {"NSExtensionAttributes": {"IntentsSupported": ["ExportIntent"]}}},
        ):
            with self.subTest(props=props):
                self.assertTrue(surfaces.failures({}, {INFO: plistlib.dumps(props)}))
                app = {"type": "application", "info": {"properties": {}}}
                before = json.dumps({"targets": {"App": app}}).encode()
                app["info"]["properties"] = props
                after = json.dumps({"targets": {"App": app}}).encode()
                self.assertTrue(surfaces.failures({PROJECT: before}, {PROJECT: after}))

    def test_optional_apple_target_owns_its_plist_only_when_enabled(self):
        extension = "apple/Widget/Info.plist"
        files = {
            PROJECT: b"include: [{path: options.yml, enable: false}]",
            "apple/options.yml": b"targets: {Widget: {type: app-extension, info: {path: Widget/Info.plist}}}",
            extension: plistlib.dumps({"NSExtension": {"NSExtensionPointIdentifier": "com.apple.widgetkit-extension"}}),
        }
        self.assertFalse(surfaces.failures({}, files))
        on = {**files, PROJECT: b"include: [options.yml]"}
        self.assertIn("com.apple.widgetkit-extension", str(surfaces.failures(files, on)))
        self.assertFalse(surfaces.failures(on, {PROJECT: b"targets: {}", extension: files[extension]}))

    def test_harmony_skills_profiles_and_visibility(self):
        source = b"""// A URL inside a string stays intact.
        {module: {abilities: [{name:'Home', exported:true, label:"https://example.com/a,}",
          skills:[{actions:['ohos.want.action.home'], entities:['entity.system.home',],},],}, /* end */ ],},}"""
        home = {"name": "Home", "exported": True}
        base = {MODULE: module(abilities=[home])}
        self.assertIn("entity.system.home", str(surfaces.failures(base, {MODULE: source})))
        self.assertFalse(surfaces.failures({MODULE: source}, base))
        for value in (module(abilities=[home, {"name": "Other", "exported": True}]),
                      module(extensionAbilities=[{"name": "Card", "type": "form", "exported": True}]),
                      module(skillProfiles=[{"name": "Open", "visibility": "public"}]),
                      module(shortcuts=[{"shortcutId": "compose"}])):
            self.assertTrue(surfaces.failures(base, {MODULE: value}))
        closed = module(abilities=[{"name": "Internal", "exported": False}],
                        extensionAbilities=[{"name": "Service", "type": "service", "exported": False}],
                        shortcuts=[{"shortcutId": "compose", "visible": False}])
        self.assertFalse(surfaces.failures(base, {MODULE: closed}))

    def test_only_linked_visible_profile_entries_ship(self):
        hidden = {SHORTCUTS: b'{"shortcuts":[{"shortcutId":"compose","visible":false}]}'}
        visible = {SHORTCUTS: hidden[SHORTCUTS].replace(b"false", b"true")}
        link = {MODULE: module(metadata=[{"name": "ohos.ability.shortcuts", "resource": "$profile:shortcuts_config"}])}
        self.assertFalse(surfaces.failures({}, visible))
        self.assertFalse(surfaces.failures({}, {**link, **hidden}))
        self.assertIn("compose", str(surfaces.failures(visible, {**link, **visible})))
        self.assertFalse(surfaces.failures({**link, **visible}, {**link, **hidden}))

    def test_malformed_declarations_fail_with_path(self):
        for path, contents in ((PROJECT, b"targets: ["), (INFO, b"<plist>"), (ANDROID, b"<manifest>"),
                               (MODULE, b"{module: run()}"), (MODULE, b"{module:{},module:{}}")):
            with self.subTest(path=path), self.assertRaisesRegex(ValueError, path):
                surfaces.failures({}, {path: contents})
