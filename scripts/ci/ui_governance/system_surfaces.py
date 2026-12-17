"""Compare install-time native registrations in two Git snapshots (#33969)."""
import json
import plistlib
import posixpath
import re
from xml.etree import ElementTree
from xml.parsers.expat import ExpatError

from . import slots


ANDROID = "{http://schemas.android.com/apk/res/android}"
TOOLS = "{http://schemas.android.com/tools}"
COMPONENTS = {"activity", "activity-alias", "service", "receiver", "provider"}


def android_shortcuts(path, files, resource):
    prefix = posixpath.join(posixpath.dirname(path), "res/xml")
    filename = resource.removeprefix("@xml/") + ".xml" if resource.startswith("@xml/") else None
    resolved = False
    for source, data in files.items():
        folder, name = posixpath.split(source)
        if name != filename or not (folder == prefix or folder.startswith(prefix + "-")):
            continue
        resolved = True
        root = ElementTree.fromstring(data)
        if root.tag != "shortcuts":
            raise ValueError(f"{source}: expected shortcuts")
        for shortcut in root.findall("shortcut"):
            if shortcut.get(ANDROID + "enabled") != "false":
                yield "shortcut", shortcut.attrib[ANDROID + "shortcutId"]
    if not resolved:
        # Keep the declaration visible when the source set cannot resolve it.
        yield "resource", resource


def android(path, files):
    manifest = ElementTree.fromstring(files[path])
    if manifest.tag != "manifest":
        raise ValueError("expected a manifest")
    for app in manifest.findall("application"):
        if app.get(ANDROID + "enabled") == "false":
            continue
        for node in app:
            if (node.tag not in COMPONENTS or node.get(ANDROID + "enabled") == "false"
                    or node.get(TOOLS + "node") in ("remove", "removeAll")):
                continue
            component = node.tag, node.attrib[ANDROID + "name"]
            filters = node.findall("intent-filter")
            exported = node.get(ANDROID + "exported")
            public = exported != "false" if exported is not None else bool(filters) and node.tag != "provider"
            if public:
                yield *component, "exported"
                if node.tag == "provider":
                    for authority in node.get(ANDROID + "authorities", "").split(";"):
                        if authority:
                            yield *component, "authority", authority
            for intent in filters:
                for action in intent.findall("action"):
                    name = action.attrib[ANDROID + "name"]
                    # The system can address an unexported widget receiver.
                    if not public and name != "android.appwidget.action.APPWIDGET_UPDATE":
                        continue
                    yield *component, name
                    for category in intent.findall("category"):
                        yield *component, name, category.attrib[ANDROID + "name"]
                    for route in intent.findall("data"):
                        for key in ("scheme", "host", "port", "path", "pathPrefix", "pathPattern",
                                    "pathSuffix", "pathAdvancedPattern", "mimeType"):
                            if value := route.get(ANDROID + key):
                                yield *component, name, key, value
            for meta in node.findall("meta-data"):
                name = meta.get(ANDROID + "name")
                if name == "android.appwidget.provider":
                    yield *component, name
                if name == "android.app.shortcuts" and exported != "false":
                    for shortcut in android_shortcuts(path, files, meta.get(ANDROID + "resource", "")):
                        yield *component, name, *shortcut


def apple_properties(info):
    for item in info.get("CFBundleURLTypes", []):
        for scheme in item.get("CFBundleURLSchemes", []):
            yield "URL scheme", scheme.lower()
    for action in info.get("UIApplicationShortcutItems", []):
        yield "Quick Action", action["UIApplicationShortcutItemType"]
    extension = info.get("NSExtension", {})
    if point := extension.get("NSExtensionPointIdentifier"):
        yield "extension", point
    attributes = extension.get("NSExtensionAttributes", {})
    rule = attributes.get("NSExtensionActivationRule", {})
    if isinstance(rule, dict):
        for key, value in rule.items():
            if key.startswith("NSExtensionActivationSupports") and value:
                yield "share", key
    elif rule == "TRUEPREDICATE":
        yield "share", "all"
    for source in (info, attributes):
        for key in ("NSUserActivityTypes", "INIntentsSupported", "IntentsSupported", "AppIntents", "AppShortcuts"):
            for item in source.get(key, []):
                if isinstance(item, dict):
                    item = item.get("identifier") or item["intent"]
                yield key, item
    scenes = info.get("UIApplicationSceneManifest", {}).get("UISceneConfigurations", {})
    for role, configs in scenes.items():
        if role.startswith("CPTemplateApplication") and configs:
            yield "CarPlay", role
    for key, value in info.items():
        if value and (key in ("NSSupportsLiveActivities", "MWDAT", "com.apple.developer.siri")
                      or key.startswith("com.apple.developer.carplay-")):
            yield "capability", key
    for domain in info.get("com.apple.developer.associated-domains", []):
        if domain.startswith("applinks:"):
            yield "Universal Link", domain


# These includes require an explicit build option. Evaluate the shipping
# defaults independently of the machine running the checker.
OPT_IN = {
    "${PERSONA_CARPLAY_VOICE}", "${PERSONA_SIRI_CALLS}", "${PERSONA_META_WEARABLES}",
    "${PERSONA_META_UNIVERSAL_LINK}", "${PERSONA_HOMEKIT}", "${PERSONA_HEALTH_BACKGROUND_DELIVERY}",
    "${PERSONA_LEAN_DEV_BUILD}", "${PERSONA_CORE_ONLY}",
}
PRODUCTS = {"application", "application.watchapp2", "app-extension", "watch2-app", "watch2-extension",
            "extensionkit-extension", "app-clip", "on-demand-install-capable-application"}


def project_targets(path, files, seen, active=True):
    import yaml

    if (path, active) in seen or not active and path not in files:
        return
    seen.add((path, active))
    try:
        project = yaml.safe_load(files[path])
    except yaml.YAMLError as error:
        raise ValueError(f"{path}: {error}") from error
    for include in project.get("include", []):
        if isinstance(include, str):
            include = {"path": include}
        enabled = include.get("enable", True)
        disabled = enabled in OPT_IN or str(enabled).lower() in ("no", "false", "0")
        child = posixpath.normpath(posixpath.join(posixpath.dirname(path), include["path"]))
        yield from project_targets(child, files, seen, active and not disabled)
    for name, target in project.get("targets", {}).items():
        yield name, target, active


def apple_project(path, files, bound):
    targets = list(project_targets(path, files, set()))
    products = {name for name, target, active in targets if active and target.get("type") in PRODUCTS}
    for name, target, active in targets:
        # A new extension can have a checked-in plist even when its
        # XcodeGen include is off. Shared plists can have several owners.
        settings = target.get("settings", {})
        for ref in (target.get("info", {}).get("path"), target.get("entitlements", {}).get("path"),
                    settings.get("base", settings).get("INFOPLIST_FILE")):
            if ref and ref.endswith((".plist", ".entitlements")):
                source = posixpath.normpath(posixpath.join(posixpath.dirname(path), ref))
                bound.add(source)
                if active and name in products and source in files:
                    for entry in apple_properties(plistlib.loads(files[source])):
                        yield name, *entry
        if not active or name not in products:
            continue
        if kind := target.get("type"):
            yield name, kind
        for section in ("info", "entitlements"):
            for entry in apple_properties(target.get(section, {}).get("properties", {})):
                yield name, *entry
        for dep in target.get("dependencies", []):
            if dep.get("target") in products and dep.get("embed") is not False:
                yield name, "embed", dep["target"]
            # The gated overlay registers Wearables in a post-build step.
            if dep.get("package") == "MWDAT" and dep.get("product") == "MWDATCore":
                yield name, "Wearables"


# HarmonyOS manifests use JSON with comments, trailing commas, bare keys
# and single-quoted strings. Tokenize strings first so URLs and punctuation
# inside them are never reinterpreted. Only the JSON decoder reads values.
JSON5_TOKEN = re.compile(r'''"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|//[^\r\n]*|/\*.*?\*/|[\w$]+|\S''', re.S)


def json5(path, data):
    parts = []
    for match in JSON5_TOKEN.finditer(data.decode("utf-8-sig")):
        token = match[0]
        if token.startswith(("//", "/*")):
            continue
        if token.startswith("'"):
            token = '"' + token[1:-1].replace("\\'", "'").replace('"', '\\"') + '"'
        if token == ":" and parts and not parts[-1].startswith('"'):
            parts[-1] = json.dumps(parts[-1])
        if token in ("}", "]") and parts and parts[-1] == ",":
            parts.pop()
        parts.append(token)
    return json.loads("".join(parts), object_pairs_hook=lambda pairs: slots.unique(pairs, path))


def shortcuts(config):
    for item in config.get("shortcuts", []):
        if item.get("visible") is not False:
            yield "shortcut", item["shortcutId"]


def profile_entries(name, content):
    if name == "ohos.ability.shortcuts":
        yield from shortcuts(content)
    elif name == "ohos.extension.form":
        for form in content["forms"]:
            yield "form", form["name"]
    elif name == "ohos.extension.agent":
        for card in content["agentCards"]:
            yield "agent", card["agentId"]
            for skill in card.get("skills", []):
                yield "agent", card["agentId"], "skill", skill["id"]


def harmony(path, files):
    module = json5(path, files[path])["module"]
    owners = [(("module",), module)]
    for group in ("abilities", "extensionAbilities"):
        for ability in module.get(group, []):
            if ability.get("exported") is False:
                continue
            kind = ability.get("type", "")
            owner = group, ability["name"], kind
            if ability.get("exported") or kind in ("form", "service", "share"):
                yield owner
            owners.append((owner, ability))
            for skill in ability.get("skills", []):
                for action in skill.get("actions") or [""]:
                    if action:
                        yield *owner, "action", action
                    for entity in skill.get("entities", []):
                        yield *owner, action, "entity", entity
                    for uri in skill.get("uris", []):
                        for key in ("scheme", "host", "port", "path", "pathStartWith", "pathRegex", "type", "utd"):
                            if value := uri.get(key):
                                yield *owner, action, key, value
    for skill in module.get("skillProfiles", []):
        if skill.get("visibility") == "public":
            yield "skill", skill["name"], skill.get("abilityName", "")
    for owner, config in owners:
        for entry in shortcuts(config):
            yield *owner, *entry
        for meta in config.get("metadata", []):
            name = meta["name"]
            if name not in ("ohos.ability.shortcuts", "ohos.extension.form", "ohos.extension.agent"):
                continue
            resource = meta.get("resource", "")
            if resource.startswith("$profile:"):
                profile = posixpath.join(posixpath.dirname(path), "resources/base/profile", resource[9:] + ".json")
                if profile in files:
                    for entry in profile_entries(name, json5(profile, files[profile])):
                        yield *owner, *entry
                    continue
            yield *owner, name, resource


def snapshot(files):
    result = {}
    bound = set()
    for path, data in files.items():
        try:
            if path.endswith("/AndroidManifest.xml"):
                entries = android(path, files)
            elif path.endswith(("/project.yml", "/project.yaml")):
                entries = apple_project(path, files, bound)
            elif path.endswith((".plist", ".entitlements")):
                entries = apple_properties(plistlib.loads(data))
            elif path.endswith("/module.json5"):
                entries = harmony(path, files)
            else:
                continue  # Overlays and profiles contribute only through a manifest.
            result[path] = set(entries)
        except (ElementTree.ParseError, ExpatError, plistlib.InvalidFileException, ImportError,
                ValueError, KeyError, TypeError, AttributeError) as error:
            raise ValueError(f"{path}: {error}") from error
    return result, bound


def failures(before, after):
    base, previous = snapshot(before)
    merged, current = snapshot({p: data for p, data in after.items() if data is not None})
    # Checked-in and generated properties share one identity per product.
    # Count standalone plists (Persona Link) only outside both project graphs.
    bound = previous | current
    return [f"{path}: new public system entry {' / '.join(filter(None, entry))}. "
            "Keep optional entries disabled until explicitly enabled."
            for path, entries in sorted(merged.items()) if path not in bound
            for entry in sorted(entries - base.get(path, set()))]
