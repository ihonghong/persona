#!/usr/bin/env python3
"""Check Apple SwiftUI and Mac Loom shell module and import boundaries (#33969).

Uses the shared native governance Swift/Loom lexer and slot catalog so comments,
localized copy, raw strings, and regex literals never trigger false positives.
"""
import argparse
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
from changed_ratchets import Repository  # noqa: E402
from ui_governance import native_host_guard as native, slots  # noqa: E402

CATALOG = slots.local()
APPLE = "apple/"
MODULE_COMPOSITION_ROOT = "apple/Persona/App/Modules.swift"
SKIP_PARTS = {"PersonaTests", "PersonaUITests", "PersonaVisionUITests", "PersonaWatchTests", "Tests", "verify", ".build"}

SHELL_SURFACES = {
    "navigation",
    "root-tabs",
    "drawer",
    "conversation-row",
    "conversation-header",
    "message-actions",
    "context-menu",
    "agent-list",
    "conversation-tools",
    "application-menu",
    "status-menu",
    "keyboard-shortcuts",
}

# Registered Apple/iOS/macOS shell hosts from spec/ui-governance/slots.json plus Mac shell controllers/screens.
SHELL_HOSTS = {
    path
    for (path, _), roles in CATALOG.locations.items()
    if path.startswith(APPLE) and any(surface in SHELL_SURFACES for _, surface, _, _ in roles)
} | {
    "apple/Mac/Sources/PersonaMac/AppController.swift",
    "apple/Mac/Sources/PersonaMac/HostLibraries.swift",
    "apple/Mac/Sources/PersonaMac/MainWindow.swift",
    "apple/Mac/Sources/PersonaMac/ScreenHost.swift",
    "apple/Mac/Sources/PersonaMacLoom/Screens/session.loom",
    "apple/Mac/Sources/PersonaMacLoom/Screens/persona.loom",
}

HEADLESS_ROOTS = (
    "apple/Packages/PersonaWire/Sources/",
    "apple/Packages/PersonaCore/Sources/",
    "apple/Packages/PersonaKit/Sources/",
    "apple/Packages/PersonaModuleAPI/Sources/",
    "apple/Packages/PersonaNavigationSchedules/Sources/",
    "apple/Packages/PersonaAgentSwitch/Sources/",
    "apple/Packages/TasksKernel/Sources/",
    "apple/Mac/Sources/PersonaMacKit/",
    "apple/Mac/Sources/PersonaMacLoom/",
)

SHARED_ROOT = "apple/Shared/"
BUSINESS_MODULE_ROOT = "apple/Modules/"
STANDALONE_FEATURE_ROOTS = (
    "apple/Persona/Features/",
    "apple/Persona/Views/Todos/",
    "apple/Persona/Views/Inbox/",
    "apple/Persona/Views/Spaces/",
    "apple/Persona/Views/WebPublishing/",
    "apple/Persona/Views/AgentConsole/",
    "apple/Persona/Views/Workspace/",
    "apple/Persona/Views/Link/",
    "apple/Persona/Views/Agents/",
    "apple/Persona/Views/Mail/",
    "apple/Persona/Views/Feishu/",
    "apple/Persona/Views/Knowledge/",
)

FORBIDDEN_HEADLESS_IMPORTS = {"Persona", "PersonaMac"}

# Shared layout, embedding, and presentation symbols declared inside mixed shell files.
# Reading these does not grant access to shell containers, menus, or navigation hosts, and
# extending any shell host type from a module or standalone feature is still forbidden.
SHARED_EXPORTS = {
    "ChatView",
    "ChatComposerKind",
    "ComposerSurface",
    "ComposerModelLabel",
    "SidebarRoute",
}
SHARED_MEMBERS = {
    "AgentActionItem": {"screenTitle"},
    "AssistantTopBar": {"room"},
}

DECL_KEYWORDS = {"struct", "class", "enum", "protocol", "actor", "typealias"}
DECL_MODIFIERS = {
    "public", "internal", "fileprivate", "private", "open", "final",
    "nonisolated", "indirect", "package", "distributed", "async",
}


def is_production_apple_source(rel):
    parts = Path(rel).parts
    if not rel.startswith(APPLE) or SKIP_PARTS.intersection(parts):
        return False
    if any(part.endswith("Tests") for part in parts):
        return False
    if rel.endswith(".swift"):
        return not rel.endswith(("Tests.swift", "Test.swift"))
    return rel.startswith("apple/Mac/Sources/PersonaMacLoom/Screens/") and rel.endswith(".loom") and not rel.endswith(".test.loom")


def swift_imports(source):
    """Return imported module names from a tokenized Swift source."""
    w = source.words
    found = []
    i = 0
    while i < len(w) - 1:
        if w[i] == "import" and (i == 0 or w[i - 1] != "."):
            j = i + 1
            if w[j] in ("typealias", "struct", "class", "enum", "protocol", "let", "var", "func"):
                j += 1
            if j < len(w) and w[j][0].isalpha():
                found.append(w[j])
        i += 1
    return found


def top_level_declarations(source):
    """Non-private top-level Swift type declarations (depth 0)."""
    w = source.words
    declared = set()
    i = 0
    while i < len(w):
        token = w[i]
        if token in ("{", "(", "["):
            i = source.ends[i] + 1
            continue
        if token in DECL_KEYWORDS and i + 1 < len(w) and w[i + 1][0].isupper():
            # Walk backward past modifiers and attributes (@MainActor, @Observable, ...).
            j = i - 1
            private = False
            while j >= 0:
                prev = w[j]
                if prev in ("private", "fileprivate"):
                    private = True
                    j -= 1
                elif prev in DECL_MODIFIERS:
                    j -= 1
                elif prev == ")":
                    # Skip attribute arguments such as @available(...) or @MainActor(...)
                    start = next((k for k, end in source.ends.items() if end == j), None)
                    if start is None:
                        break
                    j = start - 1
                elif prev.startswith("@") or (j > 0 and w[j - 1] == "@"):
                    j -= 1
                else:
                    break
            if not private:
                declared.add(w[i + 1])
            i += 2
            continue
        i += 1
    return declared


def local_type_declarations(source):
    """All Swift type names declared at any depth in a file (shadows external symbols)."""
    w = source.words
    return {
        w[i + 1]
        for i in range(len(w) - 1)
        if w[i] in DECL_KEYWORDS and w[i + 1][0].isupper() and (i == 0 or w[i - 1] != ".")
    }


def extended_types(source):
    """Top-level `extension <TypeName>` targets in a Swift source."""
    w = source.words
    found = set()
    i = 0
    while i < len(w) - 1:
        if w[i] in ("{", "(", "["):
            i = source.ends[i] + 1
            continue
        if w[i] == "extension" and (i == 0 or w[i - 1] != ".") and w[i + 1][0].isupper():
            found.add(w[i + 1])
            i += 2
            continue
        i += 1
    return found


def symbol_references(source, symbols):
    """Yield (symbol, member_or_none) for unambiguous whole-token references in tokenized Swift."""
    w = source.words
    local = local_type_declarations(source)
    active = symbols - local
    if not active:
        return
    for i, token in enumerate(w):
        if token not in active:
            continue
        prev = w[i - 1] if i > 0 else ""
        if prev in (".", "import", "case", "func", "var", "let", "extension") or prev in DECL_KEYWORDS:
            continue
        # Skip parameter labels (`foo(bar: x)`).
        if i + 1 < len(w) and w[i + 1] == ":" and prev in ("(", ","):
            continue
        member = w[i + 2] if i + 2 < len(w) and w[i + 1] == "." else None
        yield token, member


def collect_symbols(sources):
    """Collect (shell_host_types, moved_module_types) from parsed Swift files."""
    shell_types = {}
    module_types = {}
    core_types = set()

    for path, source in sources.items():
        if not path.endswith(".swift"):
            continue
        decls = top_level_declarations(source)
        if path in SHELL_HOSTS:
            for name in decls:
                shell_types.setdefault(name, path)
        if path.startswith(BUSINESS_MODULE_ROOT):
            for name in decls:
                module_types.setdefault(name, path)
        else:
            core_types.update(decls)

    # Disambiguate module types that share a name with a core declaration.
    for name in list(module_types):
        if name in core_types:
            del module_types[name]

    return shell_types, module_types


def violations(path, source, shell_types, module_types):
    """Yield static boundary violations for one parsed Apple source."""
    if not path.endswith(".swift"):
        return

    imports = swift_imports(source)
    shell_names = set(shell_types)
    module_names = set(module_types)

    # 1. Headless packages and Mac core kits must never import or reference app shell hosts.
    if path.startswith(HEADLESS_ROOTS):
        for mod in imports:
            if mod in FORBIDDEN_HEADLESS_IMPORTS:
                yield f"{path}: headless/core package cannot import app shell module {mod}"
        for sym, _ in symbol_references(source, shell_names - {"Shortcuts"}):
            owner = shell_types[sym]
            if owner != path:
                yield f"{path}: headless/core package cannot reference shell host {sym} ({owner})"
        return

    # 2. Shared/ compiles into watchOS, widgets, and extensions and must stay decoupled from PersonaModuleAPI and app shell hosts.
    if path.startswith(SHARED_ROOT):
        if "PersonaModuleAPI" in imports:
            yield f"{path}: Shared/ cannot import PersonaModuleAPI (watchOS, widgets, and extensions must not link it)"
        for sym, _ in symbol_references(source, shell_names):
            yield f"{path}: Shared/ cannot reference app shell host {sym} ({shell_types[sym]})"
        return

    # 3. Business modules and standalone feature pages cannot couple into or extend shell hosts.
    if path.startswith(BUSINESS_MODULE_ROOT) or path.startswith(STANDALONE_FEATURE_ROOTS):
        if path in SHELL_HOSTS:
            return
        for target in sorted(extended_types(source) & shell_names):
            yield f"{path}: cannot extend shell host {target} ({shell_types[target]}); route through PersonaModuleAPI"
        seen = set()
        for sym, member in symbol_references(source, shell_names):
            if sym in SHARED_EXPORTS:
                continue
            if member and member in SHARED_MEMBERS.get(sym, set()):
                continue
            if sym not in seen:
                seen.add(sym)
                yield (
                    f"{path}: {sym} ({shell_types[sym]}) is a shell host implementation; "
                    f"use PersonaModuleAPI or a Core shell contract instead"
                )
        return

    # 4. Shell hosts reach moved business modules only through PersonaModuleAPI / Modules.registry.
    if path in SHELL_HOSTS and path != MODULE_COMPOSITION_ROOT:
        seen = set()
        for sym, _ in symbol_references(source, module_names):
            if sym not in seen:
                seen.add(sym)
                yield (
                    f"{path}: shell host cannot directly reference module type {sym} ({module_types[sym]}); "
                    f"use PersonaModuleAPI / Modules.registry"
                )


def check(files, before=None, *, catalog=CATALOG):
    """Run static ownership/import boundary checks plus incremental shell mount/action checks."""
    before = before or {}
    parsed = {}
    for path, text in sorted(files.items()):
        if not is_production_apple_source(path):
            continue
        lang = path.rsplit(".", 1)[1]
        parsed[path] = native.Source(text, lang)

    shell_types, module_types = collect_symbols(parsed)
    for path, source in parsed.items():
        yield from violations(path, source, shell_types, module_types)

    for path in sorted(SHELL_HOSTS & parsed.keys()):
        if path not in before or files[path] == before[path]:
            continue
        yield from native.compare({path: before[path]}, {path: files[path]}, catalog)


def load_apple_files(root=ROOT):
    files = {}
    apple_dir = root / "apple"
    for path in sorted(apple_dir.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(root).as_posix()
        if is_production_apple_source(rel):
            files[rel] = path.read_text(encoding="utf-8", errors="replace")
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", help="Compare modified shell hosts against merge base with this ref (default origin/main)")
    args = parser.parse_args()
    repo = Repository(ROOT)
    if not args.base and repo.run(["rev-parse", "--is-shallow-repository"]).strip() == b"true":
        base = "HEAD"
    else:
        base = repo.merge_base(args.base or "origin/main", "HEAD")
    parent = repo.blobs(base, sorted(SHELL_HOSTS))
    before = {path: data.decode("utf-8") for path, data in parent.items()}
    files = load_apple_files(ROOT)
    failures = list(check(files, before))
    for error in failures:
        print(error, file=sys.stderr)
    print(f"Apple shell boundaries: {len(files)} files, {len(failures)} violations")
    return int(bool(failures))


if __name__ == "__main__":
    sys.exit(main())
