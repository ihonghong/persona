"""Check ArkUI ownership and compare component mounts with the branch point.

Use the native slot inventory and its ArkTS lexer. The Git parent supplies existing
mounts, so there is no second list of feature exceptions to maintain.
"""
import argparse
from collections import Counter
from pathlib import Path
import posixpath
import sys

ROOT = Path(__file__).resolve().parents[2]
ETS = 'harmony/entry/src/main/ets/'
sys.path.insert(0, str(ROOT / 'scripts/ci'))
from changed_ratchets import Repository
from ui_governance import native_host_guard as native, slots

CATALOG = slots.local()
SURFACES = {'navigation', 'conversation-row', 'conversation-header', 'hover-deck', 'message-actions', 'conversation-tools'}
HOSTS = {path.removeprefix(ETS).removesuffix('.ets') for (path, _), roles in CATALOG.locations.items()
         if path.startswith(ETS) and any(surface in SURFACES for _, surface, _, _ in roles)}
# Composition and controller files with no independent action slots of their own.
HOSTS.update({'pages/IndexRouteHelpers', 'components/ShellOverlayHost', 'components/ConversationControllers',
              'components/ConversationVoiceHost', 'components/ConversationFallbackSlot', 'components/AssistantWelcome',
              'components/ShellNeedsYou', 'components/ConversationArchivedBanner', 'components/ConversationAsideProvenanceBanner',
              'components/ConversationDesktopWaitCard', 'components/ConversationSpaceCategoriesStrip'})

# Mixed files also export ordinary controls and helpers. A named import of these
# never grants access to the menu builders or the sidebar itself.
SHARED = {
    'components/RemovalActions': {'canDeleteConversationRecord', 'confirmAndDeleteAssistantConversation',
                                   'MachineRemoveSection', 'LookSheetScope'},
    'components/SidebarConversationGroups': {'sidebarGroupColor'},
    'components/WorkspacePlacementTabs': {'WorkspacePlacementTabs'},
}


def imports(source):
    """Yield relative dependencies and original/local names, including re-exports."""
    w = source.words
    for i, token in enumerate(w[:-1]):
        if token not in ('import', 'export', 'require') or (i and w[i - 1] == '.'):
            continue
        j = i + 1
        names = {}
        if w[j] == '(':
            j += 1
        elif w[j][0] not in "'\"`":
            j += w[j] == 'type'
            if token == 'import' and w[j] not in ('{', '*'):
                names[w[j]] = 'default'
                j += 1
                j += w[j] == ','
            if w[j] == '{':
                for a, b in source.arguments(j):
                    names[w[b - 1]] = w[a + 1] if w[a] == 'type' and a + 1 < b else w[a]
                j = source.ends[j] + 1
            elif w[j] == '*':
                j += 3 if w[j + 1] == 'as' else 1
            if w[j:j + 1] != ['from']:
                continue
            j += 1
        target = native.literal(w[j:j + 1])
        if target and target.startswith('.'):
            yield target, names


def dependencies(path, source):
    for specifier, names in imports(source):
        target = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
        yield target.removesuffix('.ets').removesuffix('.ts'), names


def violations(path, source):
    owner = path.rsplit('.', 1)[0]
    for target, names in dependencies(path, source):
        if owner.startswith('core/') and target.startswith(('components/', 'pages/', 'modules/', 'features/')):
            yield f'{path}: Core cannot import UI from {target}'
        elif owner not in HOSTS and target in HOSTS:
            if not names or not set(names.values()) <= SHARED.get(target, set()):
                yield f'{path}: {target} is a shell implementation. Use a Core contract or a callback.'
        elif owner in HOSTS and target not in HOSTS and target.startswith(('pages/', 'features/', 'modules/')):
            yield f'{path}: route {target} through Core instead of importing a feature into the shell'
        elif owner in HOSTS and target in ('core/ConversationPlacements', 'core/SecondaryPlacements', 'core/UIPlacementProjection'):
            if not names or set(names.values()) & {'conversationHeaderLayout', 'conversationActionLayout',
                                                  'secondaryPlacementLayout', 'projectUIPlacements', 'nativePlacementActions'}:
                yield f'{path}: use ShellHosts for the owner and window placement projection'


def mounts(path, source):
    """Count calls by provider and slot, even when the file already imports that component elsewhere."""
    providers = {}
    for target, names in dependencies(path, source):
        if not target.startswith(('components/', 'pages/')):
            continue
        yield 'import', target, 'named' if names else '*'
        for local, original in names.items():
            providers[local] = target, original
    scopes = CATALOG.builders.get(ETS + path, set())
    regions = list(native.regions(ETS + path, source, scopes))
    words = source.words
    for i, name in enumerate(words[:-1]):
        if name in providers and words[i + 1] == '(' and words[i - 1] not in ('.', 'new'):
            target, original = providers[name]
            # The catalog already owns nested hosts. Count those mounts once per file
            # even if their caller is promoted to a named slot in the same change.
            scope = 'shell' if target in HOSTS else next((s for a, b, s in regions if a <= i < b), 'shell')
            yield scope, target, original


def check(files, before):
    for path, text in files.items():
        source = native.Source(text, path.rsplit('.', 1)[1])
        yield from violations(path, source)
        if path.removesuffix('.ets') not in HOSTS or text == before.get(path):
            continue
        old = native.Source(before.get(path, ''), 'ets')
        for scope, target, name in Counter(mounts(path, source)) - Counter(mounts(path, old)):
            yield f'{path}: new {target}.{name} in {scope}. Supply shell entries through Core.'
        full = ETS + path
        yield from native.compare({full: before.get(path, '')}, {full: text}, CATALOG)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', help='Compare mounts from the merge base with this ref (default origin/main)')
    args = parser.parse_args()
    repo = Repository(ROOT)
    # The native HAP job checks out a single commit. Still enforce ownership
    # across the whole tree and compare working tree edits with that commit.
    if not args.base and repo.run(['rev-parse', '--is-shallow-repository']).strip() == b'true':
        print('Shallow checkout: checking imports and local mounts against HEAD')
        base = 'HEAD'
    else:
        base = repo.merge_base(args.base or 'origin/main', 'HEAD')
    parent = repo.blobs(base, [ETS + name + '.ets' for name in HOSTS])
    before = {path.removeprefix(ETS): data.decode() for path, data in parent.items()}
    root = ROOT / ETS
    files = {path.relative_to(root).as_posix(): path.read_text(encoding='utf-8')
             for path in root.rglob('*') if path.suffix in ('.ets', '.ts')}
    failures = list(check(files, before))
    for error in failures:
        print(error, file=sys.stderr)
    print(f'ArkUI shell boundaries: {len(files)} files, {len(failures)} violations')
    return int(bool(failures))


if __name__ == '__main__':
    sys.exit(main())
