"""Compare shared Web actions in Git objects, without loading the Web application.

Run with --base <commit> --head <commit> after npm ci --ignore-scripts in the trusted checkout's web/.
The head can be a topic branch or a precomputed merge commit. Exit 1 means new entries,
2 means the snapshots could not be verified. The incremental runner can call check(change, config).
"""
import argparse
from collections import Counter
from contextlib import contextmanager
from dataclasses import dataclass, field, replace
from functools import lru_cache
import json
import os
from pathlib import Path
import posixpath
import re
import shutil
import subprocess
import sys
import tempfile
from threading import Timer

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import ui_placement_parity as parity
from ui_governance import discovery, slots
from ui_governance.lexical import source_without_comments


PARSER = Path(__file__).with_name("web_ast.mjs")
LOCK = "web/package-lock.json"
SIDEBAR = "web/src/views/sidebar-placements.ts"
CHROME = "web/src/views/chat/conversation-chrome-placements.ts"
TYPESCRIPT = PARSER.resolve().parents[3] / "web/node_modules/typescript/lib/typescript.js"
EXTENSIONS = (".tsx", ".ts", ".jsx", ".js")
MAX_DEPTH = 6
CHAT_PREVIEW = "web/src/views/settings-v2/layout-workbench/preview/scenes/ChatScene.tsx"


@dataclass(frozen=True)
class Entry:
    surface: str
    identity: str
    guarded: bool
    path: str = field(compare=False)
    line: int = field(compare=False)
    registered: bool = field(default=False, compare=False)
    hint: str = field(default="", compare=False)
    target: str = ""
    condition: str = ""
    via: tuple[str, ...] = field(default=(), compare=False)


def violations(before, after, moved=()):
    """Match identical occurrences first. Hiding a permanent entry is not an addition."""
    base, head = Counter(before), Counter(after)
    removed = base - head
    offered = {entry.identity for entry in base if entry.surface == "offers"}
    mounted = {(entry.surface, entry.identity) for entry in base if entry.registered}
    failures = []
    if moved:
        # A moved caller also owns the controls reached through its imports.
        previous, current = (Counter((e.path, e) for e in entries
                                     if e.path in moved or any(p in moved for p in e.via))
                             for entries in (before, after))
        failures.extend(f"{path}: migration loses {entry.identity} on {entry.surface}" for path, entry in previous - current)
    for entry, count in (head - base).items():
        if entry.guarded:
            for old in removed:
                if not count:
                    break
                if (entry == replace(old, guarded=True, condition=entry.condition) and
                        (not old.guarded or old.condition and set(old.condition.split(" && ")).issubset(entry.condition.split(" && ")))):
                    used = min(count, removed[old])
                    removed[old] -= used
                    count -= used
        if entry.registered and entry.identity not in offered and (entry.surface, entry.identity) not in mounted:
            count -= 1
            mounted.add((entry.surface, entry.identity))
        if count > 0:
            description = f"{entry.identity} {entry.target} {entry.hint}".strip()
            failures.append(f"{entry.path}:{entry.line}: {entry.surface}: {count} new "
                            f"{'conditional' if entry.guarded else 'permanent'} {description}. "
                            "Use the registered placement for this slot.")
    return failures


def fetch_typescript(package, target):
    """Read only the compiler from the verified npm tarball. No npm or project configuration."""
    import base64
    import hashlib
    from http.client import HTTPException
    import io
    import tarfile
    from urllib.request import urlopen

    try:
        url = f"https://registry.npmjs.org/typescript/-/typescript-{package['version']}.tgz"
        with urlopen(url, timeout=30) as response:
            archive = response.read()
    except (OSError, HTTPException) as error:
        raise ValueError(f"Cannot download pinned TypeScript: {error}") from error
    digest = base64.b64encode(hashlib.sha512(archive).digest()).decode("ascii")
    if package["integrity"] != "sha512-" + digest:
        raise ValueError(f"TypeScript integrity mismatch against the base {LOCK}")
    try:
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as bundle:
            target.write_bytes(bundle.extractfile("package/lib/typescript.js").read())
    except (tarfile.TarError, KeyError) as error:
        raise ValueError(f"Cannot unpack the pinned TypeScript compiler: {error}") from error


@contextmanager
def locked_parser(change, config):
    if not shutil.which("node"):
        raise ValueError("Web host requires Node.js for TypeScript; install node on PATH")
    try:
        lock = change.repo.blobs(change.base, [LOCK])[LOCK]
        package = json.loads(lock)["packages"]["node_modules/typescript"]
        version = package["version"]
        if not re.fullmatch(r"\d+\.\d+\.\d+", version) or not package["integrity"]:
            raise ValueError("missing exact version or integrity")
    except (KeyError, TypeError, ValueError) as error:
        raise ValueError(f"Cannot read the TypeScript pin in the base {LOCK}: {error}") from error
    with tempfile.TemporaryDirectory(prefix="ui-typescript-") as directory:
        compiler = Path(os.environ.get("PERSONA_UI_TYPESCRIPT", TYPESCRIPT))
        if os.environ.get("PERSONA_UI_FETCH_TYPESCRIPT") == "1":
            compiler = Path(directory) / "typescript.js"
            fetch_typescript(package, compiler)
        if not compiler.is_absolute() or not compiler.is_file():
            raise ValueError(f"Missing TypeScript {version}; run npm ci --ignore-scripts in the trusted web directory")
        with parser(compiler, version, config) as parse:
            yield parse


@contextmanager
def parser(compiler=TYPESCRIPT, version="", config=None):
    """One trusted TypeScript process for both trees; never execute code from either tree."""
    if config is None:
        catalog = slots.local()
        config = {**catalog.web, "rowHosts": catalog.row_hosts, "bannerHosts": catalog.banner_hosts}
    config = {**config, "sidebarPlacements": SIDEBAR, "chromePlacements": CHROME}
    with subprocess.Popen(["node", str(PARSER), str(compiler), version], cwd=PARSER.parent,
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          text=True, encoding="utf-8") as process:
        @lru_cache(maxsize=None)
        def parse(path, text, optional=False):
            request = {"config": config, "files": {path: text}, "optional": optional}
            print(json.dumps(request), file=process.stdin, flush=True)
            response = process.stdout.readline()
            if not response:
                raise ValueError(f"{path}: TypeScript parser stopped; run npm ci --ignore-scripts in the trusted web directory")
            result = json.loads(response)
            if "error" in result:
                raise ValueError(result["error"])
            return result["files"][path]

        timeout = Timer(120, process.kill)
        timeout.start()
        try:
            yield parse
        finally:
            timeout.cancel()
            process.stdin.close()


def candidates(owner, specifier):
    if not specifier.startswith("."):
        return []
    path = posixpath.normpath(posixpath.join(posixpath.dirname(owner), specifier))
    if not path.startswith("web/src/") or any(char in path for char in "*?[\\"):
        return []
    stem, extension = posixpath.splitext(path)
    if extension in (".tsx", ".ts"):
        return [path]
    if extension in (".jsx", ".js"):
        path = stem
    return [base + suffix for base in (path, path + "/index") for suffix in EXTENSIONS]


def caller_path(path):
    return (path.startswith("web/src/") and path.endswith((".tsx", ".jsx"))
            and not path.endswith((".test.tsx", ".test.jsx", ".spec.tsx", ".spec.jsx")))


def header_ids(text):
    header = "core/conversation.header"
    return {entry for region, entry in parity.web_registry(source_without_comments(text), {header}) if region == header}


def relevant(before, changed, config):
    """Route existing roots and their local dependencies by path; discover new JSX callers in edited blobs."""
    if slots.web_paths(config).intersection(changed):
        return True
    if parity.WEB in changed:
        original, merged = before.get(parity.WEB), changed[parity.WEB]
        if not original or not merged or header_ids(original.decode()) != header_ids(merged.decode()):
            return True
    host = config["container"]["path"]
    for files in (before, changed):
        for path, data in files.items():
            if not data or not caller_path(path):
                continue
            source = source_without_comments(data.decode("utf-8"))
            if re.search(r"\b(?:headerActions|panel|actions)\s*=", source):
                imports = re.findall(r'''["'](\.[^"'\n]*)["']''', source)
                if any(host in candidates(path, specifier) for specifier in imports):
                    return True
    return False


def snapshot(read, parse, touched=(), config=None, optional=False, *, locate=candidates):
    """Keep existing prop suppliers as roots for child-only edits and discover new callers in the diff."""
    config = slots.local().web if config is None else config
    host = config["container"]["path"]
    bindings = config["bindings"]
    callers = set(config["builders"]["callers"]) | {path for path in touched if caller_path(path)}
    roots = callers | {host, bindings["placements"], parity.WEB}
    sources = read(sorted(roots))
    modules = {path: sources.get(path) for path in roots}

    def load(paths):
        if not paths:
            return None
        missing = [path for path in paths if path not in modules]
        if missing:
            texts = read(missing)
            for path in missing:
                modules[path] = texts.get(path)
        for path in paths:
            text = modules[path]
            if text is not None:
                return path, parse(path, text)
        return None

    def resolve(path, module, name, seen=()):
        if (path, name) in seen or len(seen) >= MAX_DEPTH:
            return None
        seen = (*seen, (path, name))
        specifier, target = module["exports"].get(name, (None, name))
        if not specifier and target in module["components"]:
            return path, module, target
        if not specifier and target in module["imports"]:
            specifier, target = module["imports"][target]
        for source in [specifier] if specifier else module["stars"]:
            imported = load(locate(path, source))
            if imported:
                found = resolve(*imported, target, seen)
                if found:
                    return found
        return None

    entries = []

    @lru_cache(maxsize=1)
    def registered_offers():
        binding = load([bindings["placements"]])
        registry = modules[parity.WEB]
        if not binding or not registry:
            return {}
        live = header_ids(registry)
        return {name: value for name, value in binding[1]["registered"].items() if value in live}

    def visit(path, module, mounts, owner="", seen=(), conditional=False, caller="", via=()):
        for mount in mounts:
            name = mount["name"]
            guarded = conditional or mount["guarded"]
            row = mount.get("surface")
            primitive = mount.get("primitive")
            component = not row and name[0].isupper() and not primitive
            boundaries = ("Dialog", "Modal", "Form")
            child = None
            if component and not name.endswith(boundaries) and len(seen) < MAX_DEPTH:
                child = resolve(path, module, mount["local"])
                if child:
                    name = child[2]
                    if name == "default":
                        name = Path(child[0]).stem
                        if name == "index":
                            name = Path(child[0]).parent.name
            if row or mount["interactive"] or (not owner and (primitive or not mount.get("wrapper"))):
                identity = (name + " " + mount["id"]).strip()
                if mount["id"].startswith(("id=", "key=", "data-ui-placement=", "placementId=")):
                    identity = "action " + mount["id"]
                offer = mount.get("offer")
                registered = None
                if offer and bindings["placements"] in locate(path, offer[0]):
                    registered = registered_offers().get(offer[1])
                    if registered:
                        identity = f"action id={registered}"
                surface = row or mount["bucket"]
                if caller:
                    surface += " from " + caller
                if owner:
                    surface += " via " + owner
                target = mount.get("target", "")
                if not discovery.atomic(target or name):
                    entries.append(Entry(surface, identity, guarded, path, mount["line"], bool(registered),
                                         mount.get("hint", ""), target,
                                         mount.get("condition", "") if name != bindings["menu"] else "", via=via))
            if child:
                child_path, child_module, symbol = child
                edge = (child_path, symbol)
                if edge not in seen and not symbol.endswith(boundaries):
                    visit(child_path, child_module, child_module["components"][symbol], owner or name,
                          (*seen, edge), bool(owner) and guarded, caller, (*via, path))

    header = load([host])
    if not header:
        raise ValueError(f"{host}: missing conversation header host")
    visit(*header, header[1]["slot"])
    for path in config["container"]["shellHeaders"]:
        shell = load([path])
        if shell:
            visit(*shell, shell[1]["slot"], caller=path)
    for path, names in (*bindings["renderers"].items(), *config["builders"]["arrays"].items()):
        renderer = load([path])
        if renderer:
            for name in names:
                components = renderer[1]["components"]
                if optional and name not in components:
                    continue
                if name not in components:
                    raise ValueError(f"{path}: missing slot renderer {name}")
                visit(*renderer, components[name], owner=name)
    for path in sorted(callers | {host}):
        text = modules[path]
        # Resolve each supplied JSX binding in its own tree. Neither the filename
        # nor the local import alias has to survive a host move.
        if not text:
            continue
        module = parse(path, text)
        for supplied in module["supplied"]:
            binding = module["imports"].get(supplied["local"])
            if (path == host and not binding) or (binding and host in locate(path, binding[0])):
                visit(path, module, supplied["mounts"], caller=path, via=(host,))
    return entries


# Avoid starting Node for copy, model-only files and plain layout changes. The
# parser decides whether a signal is real and compares both complete blobs.
JSX = re.compile(rb"<(?:[A-Z]|button\b|option\b|a\b|input\b)")
SIGNAL = re.compile(rb"on(?:Click|Select|Press)|\b(?:click|role|action|run|command)\s*[:(]|"
                    rb"contextMenus|addEventListener|createElement|\.concat\(|\.visibility\s*[!=]=|"
                    rb"\b(?:clients|hosts|surfaces|positions|formFactors|platforms)\s*:\s*\[|"
                    rb"\.\.\.(?:ordered|sorted)|\.(?:push|unshift)\(|"
                    rb"(?i:actions?|tools?|buttons?|filters?|options?|tabs?|shortcuts?|menus?|commands?|categories|"
                    rb"badges?|features?|toolbar|overflow|items|out)\s*(?:[=:]\s*\[|\.(?:push|concat|unshift|filter))")


def signals(path, data):
    return data and (SIGNAL.search(data) or path.endswith((".jsx", ".tsx")) and JSX.search(data))


def row_placements(read, parse):
    """Only IDs in both the sidebar binding and the public Web registry can authorize a mark."""
    sources = read([SIDEBAR, parity.WEB])
    if SIDEBAR not in sources or parity.WEB not in sources:
        return {}
    region = "core/navigation.sidebar-conversations"
    live = {entry for area, entry in parity.web_registry(source_without_comments(sources[parity.WEB]), {region})
            if area == region and entry.startswith("core/navigation.conversation-row-")}
    return {name: entry for name, entry in parse(SIDEBAR, sources[SIDEBAR])["registered"].items() if entry in live}


def banner_placements(read, parse):
    """A banner needs a Web registration, a hidden default and a projected switch."""
    sources = read([CHROME, parity.WEB])
    if CHROME not in sources or parity.WEB not in sources:
        return {}
    region = "core/conversation.chrome"
    live = set(parity.web_registry(source_without_comments(sources[parity.WEB]), {region}))
    text = source_without_comments(sources[CHROME])
    for size in ("regular", "compact"):
        live.intersection_update((area, entry) for area, entry, default in parity.web_runtime({CHROME: text}, size)
                                 if default.default_visibility == "hidden")
    return {switch: (entry["id"], entry["symbol"]) for switch, entry in parse(CHROME, sources[CHROME])["registered"].items()
            if (region, entry["id"]) in live}


def page_entries(files, parse, owners, catalog, read=None, previous=None, *,
                 locate=candidates, prior_locate=candidates, row_ids=None, banner_ids=None):
    """Unregistered siblings still count when one slot in the file is registered."""
    def binding(path, module, local, resolve):
        if local not in module["imports"]:
            return ()
        specifier, symbol = module["imports"][local]
        if resolve is not candidates:
            paths = resolve(path, specifier)
            if paths:
                specifier = paths[0]
        return specifier, symbol

    row_ids = row_ids or {}
    summaries = {path: parse(path, text) for path, text in files.items()}
    entries, filters = [], Counter()
    # Attribute a direct extraction to its sole caller, so moving a button
    # across a file boundary cannot pay for a second mount or a different target.
    mounts = {}
    for path, module in summaries.items():
        for item in module["entries"]:
            local = item["local"]
            if local in module["imports"]:
                specifier, _ = module["imports"][local]
                paths = locate(path, specifier)
                child = next((p for p in paths if p in summaries), None)
                if child and child != path and not owners.internal(child):
                    mounts.setdefault(child, []).append((path, item))

    extracted = {child: refs[0] for child, refs in mounts.items()
                 if len(refs) == 1 and summaries[child]["entries"]}
    frames = {child: ref for child, ref in extracted.items()
              if child in catalog.banner_hosts and ref[1].get("banner")}
    for path, module in summaries.items():
        existing = Counter()
        previews = set()
        if previous and path in previous:
            prior = parse(path, previous[path])
            existing.update((item["local"], binding(path, prior, item["local"], prior_locate), item["condition"])
                            for item in prior["entries"] if item["kind"] == "mount")
            if path == CHAT_PREVIEW and read:
                regions = {item["preview"][0] for item in module["entries"] if item.get("preview")}
                registry = read([parity.WEB]).get(parity.WEB) if regions else None
                if registry:
                    previews = set(parity.web_registry(source_without_comments(registry), regions))
                    previews.difference_update(tuple(e["preview"]) for e in prior["entries"] if e.get("preview"))
        filters.update((path, value) for value in module["filters"])
        for item in module["entries"]:
            kind, local, target = item["kind"], item["local"], item["target"]
            if discovery.atomic(target or kind):
                continue
            if (banner := item.get("banner")) and not any(ref is item for _, ref in frames.values()):
                # Keep looking for ordinary controls below. Passive banners also count, even
                # when the component has no local import or actionable children.
                owner, mount = frames[path] if path in frames and previous is not None and path not in previous else (path, {})
                surface = catalog.location(owner, mount.get("banner", banner))
                imported = item.get("bannerImport")
                identity, registered = local, False
                for gate in item["bannerGates"]:
                    if not banner_ids or gate not in banner_ids:
                        continue
                    wire, symbol = banner_ids[gate]
                    if (item["id"] == "data-ui-placement=" + wire or
                            imported and imported[1] == symbol and CHROME in locate(path, imported[0])):
                        identity, registered = wire, True
                        break
                condition = item["condition"]
                if path in frames:
                    condition = " && ".join(filter(None, [frames[path][1]["condition"], condition]))
                entries.append(Entry(surface, f"banner {identity}", bool(condition), path, item["line"],
                                     registered=registered, target=local if registered else "", condition=condition))
            if mark := item.get("mark"):
                placement = mark["placement"]
                imported = module["imports"].get(placement)
                wire = None
                if mark["literal"] and placement in row_ids.values():
                    wire = placement
                elif imported and SIDEBAR in locate(path, imported[0]):
                    wire = row_ids.get(imported[1])
                surface = catalog.location(path, mark["owner"])
                condition = item["condition"]
                label = f"row mark {wire or placement or local}"
                # Removing a text span's ID leaves plain text and no new mount to compare.
                if local == "span":
                    filters[path, f"{label} in {mark['owner']}"] = 1
                entries.append(Entry(surface, label, bool(condition), path,
                                     item["line"], registered=bool(wire), condition=condition))
                continue
            if local in module["imports"]:
                specifier, symbol = module["imports"][local]
                paths = locate(path, specifier)
                if any(p in extracted and extracted[p][1] is item for p in paths):
                    continue
                if kind == "mount":
                    if any(p in owners.pages or owners.internal(p) for p in paths):
                        kind = "external " + local
                    elif any(p in catalog.roles for p in paths):
                        kind = "slot " + local
                    elif read and paths:
                        # Only follow newly mounted direct imports, never a project-wide graph.
                        key = local, binding(path, module, local, locate), item["condition"]
                        if existing[key]:
                            existing[key] -= 1
                            continue
                        child = next(iter(read(paths).items()), None)
                        if not child:
                            continue
                        child_module = parse(*child)
                        exported = child_module["exports"].get(symbol, (None, symbol))[1]
                        if not any(e["owner"] == exported and e["kind"] != "mount" and
                                   not discovery.atomic(e["target"] or e["kind"]) for e in child_module["entries"]):
                            continue
                        kind = "control " + local
                    else:
                        continue
                if symbol == "default":
                    kind = binding(path, module, local, locate)[0]
            elif kind == "mount":
                if not any(e["owner"] == local and e["kind"] != "mount" for e in module["entries"]):
                    continue
                kind = "control " + local
            registered = kind == "opt-in preference"
            if path == CHAT_PREVIEW and item.get("preview"):
                kind = "preview choice"
                registered = tuple(item["preview"]) in previews
            owner, mount = extracted.get(path, (path, {}))
            condition = " && ".join(filter(None, [mount.get("condition"), item["condition"]]))
            position = item["position"] or mount.get("position")
            label = " ".join(filter(None, (kind, item["id"], target, position)))
            surface = (catalog.location(path, item["owner"]) or catalog.location(owner, mount.get("owner"))
                       or "Core UI in " + owner)
            entries.append(Entry(surface, label, bool(condition), path, item["line"],
                                 registered=registered, condition=condition, via=(owner,)))
    return entries, filters


def compare(base, head):
    """Compare two in-memory path-to-source mappings."""
    with parser() as parse:
        paths = base.keys() | head.keys()
        return violations(snapshot(lambda requested: base, parse, paths), snapshot(lambda requested: head, parse, paths))


def check(change, config, discover=(), owners=None, catalog=None, *, exact=True, extended=False, moves=None):
    """Read just the two reachable graphs. A child-only edit can affect an unchanged host."""
    touched = set(change.touched)
    if not discover and not any(caller_path(path) or path.endswith(".ts") for path in touched):
        return []

    # Each pass uses one catalog spelling for the caller and its surface. Resolve
    # imports in the actual Git tree, then use that spelling for their targets.
    moves = moves or {}
    reverse = {new: old for old, new in moves.items()}
    moved, aliases = (reverse, moves) if extended else (moves, reverse)
    callers = touched - aliases.keys()

    def read(paths, merged=False):
        actual = {moved.get(p, p) if merged != extended else p: p for p in paths}
        updated = touched.intersection(actual) if merged else set()
        blobs = change.repo.blobs(change.base, [path for path in actual if path not in updated])
        if updated:
            blobs.update(change.as_merged(sorted(updated)))
        texts = {}
        for path, data in blobs.items():
            if data is not None:
                if not isinstance(data, bytes):
                    raise ValueError(f"{path}: resolve the merge conflict before checking the header")
                texts[actual[path]] = data.decode("utf-8")
        return texts

    def resolver(merged):
        if not moved:
            return candidates

        @lru_cache(maxsize=None)
        def locate(owner, specifier):
            if merged == extended:
                paths = candidates(owner, specifier)
            else:
                real = candidates(moved.get(owner, owner), specifier)
                paths = [aliases.get(p, p) for p in real if p not in moved]
            # Only the first live module identifies this import.
            files = read(paths, merged)
            return [p for p in paths if p in files][:1]

        return locate

    prior_locate, locate = resolver(False), resolver(True)
    if catalog:
        config = {**config, "rowHosts": catalog.row_hosts, "bannerHosts": catalog.banner_hosts}
    with locked_parser(change, config) as parse:
        failures = []
        if exact:
            binding = config["bindings"]["placements"]
            if binding in moved:
                old, new = (parse(binding, read([binding], merged)[binding])["registered"] for merged in (False, True))
                if not old or old != new:
                    failures.append(f"{binding}: migration changes header placement bindings")
            original = (lambda p, t: parse(p, t, True)) if extended else parse
            before = snapshot(read, original, callers, config, optional=extended, locate=prior_locate)
            after = snapshot(lambda paths: read(paths, merged=True), parse, callers, config, locate=locate)
            failures.extend(violations(before, after, moved))
        if discover:
            def merged(paths):
                return read(paths, merged=True)

            prior = read(discover)
            rows = catalog.row_hosts.keys() & set(discover)
            banners = catalog.banner_hosts.keys() & set(discover)
            old, filters = page_entries(prior, parse, owners, catalog, locate=prior_locate,
                                        banner_ids=banner_placements(read, parse) if banners else None,
                                        row_ids=row_placements(read, parse) if rows else None)
            new, kept = page_entries(merged(discover), parse, owners, catalog, merged, prior,
                                     locate=locate, prior_locate=prior_locate,
                                     banner_ids=banner_placements(merged, parse) if banners else None,
                                     row_ids=row_placements(merged, parse) if rows else None)
            failures.extend(violations(old, new, moved))
            failures.extend(f"{path}: lost action visibility filter {value[:80]}" for path, value in filters - kept)
        return failures


def main():
    import changed_ratchets

    arguments = argparse.ArgumentParser(description=__doc__)
    arguments.add_argument("--root", type=Path, default=Path.cwd())
    arguments.add_argument("--base", required=True)
    arguments.add_argument("--head", required=True)
    args = arguments.parse_args()
    try:
        repo = changed_ratchets.Repository(args.root.resolve())
        change = changed_ratchets.Change(repo, args.base, args.head)
        failures = check(change, slots.Catalog(repo.blobs(change.base, [slots.PATH])[slots.PATH]).web)
    except (OSError, ValueError, changed_ratchets.CheckError) as error:
        print(f"Cannot verify Web host: {error}", file=sys.stderr)
        return 2
    if failures:
        print(*failures, sep="\n", file=sys.stderr)
        return 1
    print("Web host guard: no new shared actions")
    return 0


if __name__ == "__main__":
    sys.exit(main())
