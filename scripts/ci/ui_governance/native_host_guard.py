"""Compare actions in native Core shell, message and task hosts.

The slot catalog names containers, action builders and their bindings. Anonymous controls are counted by surface and kind. Named targets,
IDs and placement keys distinguish substitutions without comparing closure bodies.
compare() takes two path-to-text snapshots. check() reads the relevant Git blobs
for a changed_ratchets.Change, including the result of merging onto the base.
"""
from collections import Counter
from functools import lru_cache
import re

from . import discovery, loom, parity, slots
from .lexical import closing_tokens, literal


VIEWS = 'apple/Persona/Views/'
STATUS_MENU = 'apple/Mac/Sources/PersonaMac/StatusMenu.swift'
INDEX = 'harmony/entry/src/main/ets/pages/Index.ets'
CONVERSATION = 'harmony/entry/src/main/ets/components/Conversation.ets'
COMPOSER = 'harmony/entry/src/main/ets/components/ConversationComposerTools.ets'
CHROME = parity.ANDROID_CHAT + 'ChatChrome.kt'
AGENT_MENU = VIEWS + 'Chats/AgentActionMenu.swift'


TOKEN = re.compile(r'[\w$]+|::|==|!=|=>|\S')
COMMENT = re.compile(r'/\*|\*/')
REGEX_PREFIX = set('([{,:;=+-*/%&|^!?~<>') | {
    '==', '!=', '=>', 'return', 'throw', 'case', 'in', 'where', 'if', 'guard', 'while', 'switch', 'try', 'await', 'yield',
}
JS_REGEX_PREFIX = REGEX_PREFIX | {'}', 'of', 'instanceof', 'typeof', 'void', 'delete', 'new', 'else', 'do'}
BARE_REGEX = re.compile(r'(?![\s/*)])(?:\\[^\r\n]|[^\\/\r\n])+(?<![ \t])/')
JS_REGEX = re.compile(r'(?:\\[^\r\n]|\[(?:\\[^\r\n]|[^\\\]\r\n])*\]|[^\\/\r\n\[])+/[a-zA-Z]*')
JS_LANGUAGES = frozenset({'ets', 'ts'})


@lru_cache(maxsize=None)
def span_pattern(language, interpolated):
    if language in JS_LANGUAGES:
        # TypeScript / ArkTS has no triple-quoted or #-raw strings, and supports /.../ regex literals.
        pattern = r'//[^\n]*|/\*|(?P<quote>["\'`])|(?P<regex>/)'
        return re.compile(pattern + (r'|[(){}]' if interpolated else ''))
    # Swift's opening triple quote requires a newline. A raw string can itself start with quotes.
    triple = r'"""(?=[\r\n])' if language == 'swift' else '"""'
    pattern = r'//[^\n]*|/\*|(?P<quote>#*(?:' + triple + r'|["\'`]))'
    if language == 'swift':
        pattern += r'|(?P<regex>#*/)'
    return re.compile(pattern + (r'|[(){}]' if interpolated else ''))


@lru_cache(maxsize=16)
def literal_pattern(quote, raw, language):
    interpolation = '\\' + raw + '(' if language in ('swift', 'loom') else '${'
    pattern = re.compile('|'.join([re.escape(quote + raw), re.escape(interpolation), re.escape('\\' + raw) + '.']))
    return pattern, interpolation


def literal_end(text, match, language):
    quote = match['quote'].lstrip('#')
    raw = match['quote'].removesuffix(quote)
    pattern, interpolation = literal_pattern(quote, raw, language)
    offset = match.end()
    while marker := pattern.search(text, offset):
        if marker[0] == quote + raw:
            end = marker.end()
            if raw == '' and quote == '"""':
                # A raw string that ends with a literal quote joins that quote to the
                # closing delimiter (e.g. Kotlin's """" ): the whole quote run is the
                # end, with its last three quotes closing the literal.
                while end < len(text) and text[end] == '"':
                    end += 1
            return end
        offset = marker.end()
        if marker[0] == interpolation and (language in ('swift', 'loom', 'kt') or quote == '`'):
            _, offset = scan(text, language, offset, interpolated=True)
    raise ValueError('unterminated literal')


def scan(text, language, offset=0, *, interpolated=False):
    """Split code between literals, stopping at the matching delimiter inside an interpolation."""
    words = []
    pattern = span_pattern(language, interpolated)
    nesting = 1
    while match := pattern.search(text, offset):
        words.extend(TOKEN.findall(text, offset, match.start()))
        offset = match.end()
        if match[0].startswith('//'):
            continue
        if match[0] == '/*':
            if language in JS_LANGUAGES:
                end = text.find('*/', offset)
                if end < 0:
                    raise ValueError('unterminated comment')
                offset = end + 2
                continue
            depth = 1
            while depth:
                marker = COMMENT.search(text, offset)
                if not marker:
                    raise ValueError('unterminated comment')
                depth += 1 if marker[0] == '/*' else -1
                offset = marker.end()
            continue
        if match['quote']:
            offset = literal_end(text, match, language)
        elif match[0] == '/':
            # A slash after a value is division, even if another slash follows on this line.
            prefixes = JS_REGEX_PREFIX if language in JS_LANGUAGES else REGEX_PREFIX
            regex_pattern = JS_REGEX if language in JS_LANGUAGES else BARE_REGEX
            if (not words or words[-1] in prefixes) and (regex := regex_pattern.match(text, offset)):
                offset = regex.end()
        elif match.lastgroup == 'regex':
            delimiter = '/' + match[0][:-1]
            end = text.find(delimiter, offset)
            if end < 0:
                raise ValueError('unterminated regex literal')
            offset = end + len(delimiter)
        elif match[0] in ('(', '{'):
            nesting += 1
        elif match[0] in (')', '}'):
            nesting -= 1
            if not nesting:
                return words, offset
        words.append(text[match.start():offset])
    words.extend(TOKEN.findall(text, offset))
    return words, len(text)


class Source:
    def __init__(self, text, language):
        self.language = language
        self.words, _ = scan(text, language)
        self.ends = closing_tokens(self.words)
        if 2 * len(self.ends) != sum(map(self.words.count, '()[]{}')):
            raise ValueError('unbalanced delimiters')

    def direct(self, start):
        index = start + 1
        while index < self.ends[start]:
            yield index
            index = self.ends.get(index, index) + 1

    def arguments(self, start, stop=None):
        first = start + 1
        for index in self.direct(start):
            if self.words[index] in (',', stop):
                if first < index:
                    yield first, index
                if self.words[index] == stop:
                    return
                first = index + 1
        if first < self.ends[start]:
            yield first, self.ends[start]

    def fields(self, start):
        return {self.words[first]: self.words[first + 2:end] for first, end in self.arguments(start)
                if first + 2 < end and self.words[first + 1] in (':', '=')}

    def after(self, index, symbol):
        return self.ends[index] + 1 if self.words[index:index + 1] == [symbol] else index

    def body(self, index):
        index = self.after(index + 1, '(')
        while index < len(self.words):
            if self.words[index] == '{':
                return index
            if self.words[index:index + 3] == ['=', 'buildList', '{']:
                return index + 2
            if self.words[index] in ('=', ';', '}', 'func', 'var', 'fun'):
                return None
            index = self.ends.get(index, index) + 1


def placements(path, source):
    """Yield (local binding, wire ID, explicitly hidden) for header declarations only."""
    words = source.words
    if path == parity.ANDROID_HEADER:
        start = source.body(words.index('ConversationHeaderAction'))
        for first, end in source.arguments(start, ';'):
            args = [words[left:right] for left, right in source.arguments(first + 1)]
            named = source.fields(first + 1)
            visibility = named.get('defaultVisibility', args[3] if len(args) > 3 else [])
            yield words[first], literal(named.get('placementName', args[0])), visibility in (
                ['UIPlacementVisibility', '.', 'Hidden'], ['Hidden'])
    elif path == parity.HARMONY_CHAT:
        start = words.index('[', words.index('=', words.index('HEADER_ACTIONS')))
        constants = {}
        for index, word in enumerate(words[:start]):
            if word == 'const':
                value = words.index('=', index) + 1
                constants[words[index + 1]] = literal(words[value:value + 1])
        for first, end in source.arguments(start):
            fields = source.fields(first)
            identifier = fields['id']
            yield (literal(fields['menuID']), literal(identifier) or constants.get(identifier[0]),
                   literal(fields.get('defaultVisibility', [])) == 'hidden')
    else:
        start = source.body(words.index('ConversationHeaderPlacement'))
        defaults = next((source.body(index) for index in source.direct(start) if words[index] == 'defaultVisibility'), None)
        if defaults is None:
            raise ValueError('missing Apple header defaults')
        hidden = set()
        for index in range(defaults, source.ends[defaults]):
            if words[index] == 'case':
                colon = words.index(':', index)
                value = colon + 1 + (words[colon + 1] == 'return')
                if words[value:value + 2] == ['.', 'hidden']:
                    hidden.update(words[index + 2:colon:3])
        for index in source.direct(start):
            if words[index] == 'case':
                yield words[index + 1], literal(words[index + 3:index + 4]), words[index + 1] in hidden


def task_toolbar(source, start, scope):
    """Only the inline action row, excluding Harmony task content, forms and retry states."""
    layout, marker = ('Row', 'boardPlacement') if scope == 'listPane' else ('Flex', 'topTaskActions')
    for pos in range(start + 1, source.ends[start]):
        if source.words[pos] == layout:
            body = source.after(pos + 1, '(')
            if source.words[body] == '{' and marker in source.words[body:source.ends[body]]:
                yield body + 1, source.ends[body], scope


def regions(path, source, builders):
    """Only declarations and actual action slots, never the body of a chat screen."""
    words = source.words
    language = path.rsplit('.', 1)[-1]
    slot_owners = {name.partition('.')[0] for name in builders if '.' in name}
    bars = {'TopAppBar', 'CenterAlignedTopAppBar', 'JTopBar', 'ChatTopBar', 'ChatActionsSheet'}
    candidates = builders | slot_owners | bars | {'ToolbarItem', 'ToolbarItemGroup', 'toolbar'}
    for index, word in enumerate(words[:-1]):
        if word not in candidates:
            continue
        previous = words[index - 1] if index else ''
        if word in builders and (previous in ('struct', 'enum', 'func', 'fun', 'var', 'get', 'function', 'component') or
                                 language == 'kt' and previous == 'class' or
                                 previous == '.' and index >= 3 and words[index - 3] == 'fun' or
                                 language == 'ets' and previous != '.' and words[index + 1] == '('):
            if word == 'navigationItems':
                start = words.index('listOf', index) + 1
            else:
                start = source.body(index)
            if start is None:
                continue
            if word in ('listPane', 'detailBody'):
                yield from task_toolbar(source, start, word)
            else:
                yield start + 1, source.ends[start], word
        if language == 'swift' and ('toolbar' in builders and word in ('ToolbarItem', 'ToolbarItemGroup', 'toolbar')
                                        or word == 'pageToolbar' and word in builders):
            start = source.after(index + 1, '(')
            if words[start:start + 1] == ['{']:
                yield index, source.ends[start] + 1, 'pageToolbar' if word == 'pageToolbar' else 'toolbar'
        if language != 'kt':
            continue
        if 'optional' in builders and words[index:index + 4] == ['optional', '=', 'buildMap', '{']:
            yield index + 4, source.ends[index + 3], 'optional'
        app_bar = word in bars
        if previous == 'fun' or not (app_bar or word in slot_owners):
            continue
        if words[index + 1] == '(':
            for first, end in source.arguments(index + 1):
                slot = word + '.' + words[first]
                if words[first + 1] == '=' and (slot in builders or
                                                app_bar and words[first] in ('actions', 'navigationIcon')):
                    yield first + 2, end, slot
        start = source.after(index + 1, '(')
        if word in ('ChatTopBar', 'JTopBar') and words[start:start + 1] == ['{']:
            yield start + 1, source.ends[start], word + '.actions'


def identity(value):
    """A stable ID or named target, never a label, icon or callback implementation."""
    if len(value) > 2 and value[1] == '+' and literal(value[:1]):
        return literal(value[:1]) + '*'
    return literal(value) or (''.join(value) if all(re.fullmatch(r'[\w$]+|\.|::', part) for part in value) else '')


def jaction(source, start):
    """Kotlin puts onClick in the arguments or in a trailing lambda."""
    w = source.words
    end = source.ends[start] + 1
    target = (w[end + 1:source.ends[end]] if w[end:end + 1] == ['{']
              else source.fields(start).get('onClick', []))
    # Some menus dismiss the sheet before dispatching. Retain both calls, never the label.
    return operation(target, multiple=True).removeprefix('::')


def control(source, index, strict=False):
    words = source.words
    atomic = discovery.shell_atomic if strict else discovery.atomic
    start = index + 1
    after = source.after(start, '(')
    fields = source.fields(start) if after != start else {}
    if words[start:start + 2] == ['(', '{']:
        fields.update(source.fields(start + 1))
    name = identity(fields.get('identity') or fields.get('id') or fields.get('value') or fields.get('navKey') or [])
    target = (fields.get('onClick') or fields.get('action') or fields.get('onCheckedChange') or
              fields.get('isOn') or fields.get('destination') or fields.get('intent') or fields.get('onToggle') or [])
    if not target and words[index] in ('Button', 'MenuRow', 'onTapGesture', 'clickable') and words[after:after + 1] == ['{']:
        target = words[after + 1:source.ends[after]]
    if words[index] in ('NavItem', 'JIconButton', 'IconButton', 'onClick', 'clickable', 'widgetURL',
                        'setContentIntent', 'startActivityAndCollapse', 'addAction') and after != start:
        args = [words[left:right] for left, right in source.arguments(start)]
        if words[index] == 'NavItem':
            name = ''.join(args[0])
        else:
            position = 2 if words[index] == 'JIconButton' else 0
            if len(args) > position and not target:
                target = args[position]
    if words[index] == 'onClick' and words[index - 6:index - 3] == ['.', 'id', '(']:
        name = literal(words[index - 3:index - 2]) or name
    after = source.after(after, '{')
    if words[after:after + 2] == ['label', ':']:
        after = source.after(after + 2, '{')
    while words[after:after + 1] == ['.'] and words[after + 2:after + 3] == ['(']:
        end = source.ends[after + 2]
        if words[after + 1] == 'id':
            name = name or identity(words[after + 3:end])
        if words[after + 1] == 'onClick':
            target = words[after + 3:end]
        after = end + 1
    action = jaction(source, start) if words[index] == 'JAction' and words[start] == '(' else operation(target)
    if words[index] == 'Button' and not action and words[start:start + 1] == ['(']:
        if 'role' in fields and identity(fields['role']) == '.cancel':
            return after, None
    if atomic(action or words[index]):
        return after, None
    return after, ' '.join(filter(None, (name, action)))


CONTROLS = {
    'Button', 'NavigationLink', 'Tab', 'ShellCircleButton', 'ShellPersonaButton', 'IconButton', 'IconToggleButton',
    'JIconButton', 'JButton', 'TextButton', 'CompactSidebarIconButton', 'DropdownMenuItem', 'JAction', 'NavItem',
    'NavigationBarItem', 'PhoneIconButton', 'MenuItem', 'onClick', 'QuickActionIconButton', 'barButton',
    'messageShortcut', 'secondaryAction', 'taskPlacementButton',
}
FILTERED = {'collectChatActions', 'buildWave40ChatActions'}
COLLECTIONS = FILTERED | {'menus', 'destinationMenuItems', 'pinnedChatActions', 'placedChatMenuActions',
                          'pinnedConversationActions', 'overflowConversationActions', 'guardConversationLayoutActions'}

# These wrappers are meaningful inside a declared host. Keep searching their content for nested controls.
POSITIONAL_ACTIONS = {'hoverDeckPill': (2, 3), 'shortcut': (1, 4), 'setOnClickPendingIntent': (0, 1),
                      'CapsuleControl': (1, 2)}
HOST_CONTROLS = {'MenuRow', 'SidebarPageEntry', 'SidebarPageRow', 'SidebarMoreToggleRow', 'JMenu',
                 'selectable', 'AssistPickerChip', 'startActivityAndCollapse', 'setContentIntent', 'addAction'}


def kotlin_argument(source, start, name, position):
    """Kotlin callers can name and reorder arguments after the positional ones."""
    for number, (first, end) in enumerate(source.arguments(start)):
        if source.words[first + 1] == '=':
            if source.words[first] == name:
                return source.words[first + 2:end]
        elif number == position:
            return source.words[first:end]
    return []


def actions(path, source, start, end, scope, binding='', strict=False):
    words = source.words
    atomic = discovery.shell_atomic if strict else discovery.atomic
    index = start
    while index < end:
        word = words[index]
        if word == '{' and path.endswith('.ts'):
            fields = source.fields(index)
            if 'shortcutId' in fields:
                yield scope, 'shortcut', identity(fields['shortcutId']), identity(fields.get('visible') or fields.get('dest', []))
        if word == '{' and scope in COLLECTIONS:
            fields = source.fields(index)
            if 'action' in fields and fields.keys() & {'identity', 'title', 'value'}:
                name = identity(fields.get('identity', []))
                target = operation(fields['action'])
                if not atomic(target):
                    yield scope, 'action', (name + ' ' + target).strip(), name if scope in FILTERED else ''
                index = source.ends[index] + 1
                continue
        if words[index + 1:index + 2] not in (['('], ['{']):
            index += 1
            continue
        if path == INDEX and word in ('TitleSessionActionsMenu', 'ConversationHeaderShortcuts'):
            if words[index + 2] == '{':
                feed = source.fields(index + 2).get('actions', [])
                if 'chatMenuActions' in feed or 'collectChatActions' in feed:
                    yield scope, 'unfiltered actions', word, ''
        elif word in ('ToolbarItem', 'ToolbarItemGroup', 'Menu', 'DropdownMenu'):
            body = source.after(index + 1, '(')
            fields = source.fields(index + 1) if body != index + 1 else {}
            slot = identity(fields.get('placement', []))
            if slot in ('.confirmationAction', '.cancellationAction', '.keyboard'):
                index = source.after(body, '{')
                continue
            if word != 'DropdownMenu':
                yield scope, word, slot + identity(fields.get('id', [])), binding
            inner = scope + '/' + word + slot
            if 'content' in fields:
                for first, last in source.arguments(index + 1):
                    if words[first] == 'content':
                        yield from actions(path, source, first + 2, last, inner, strict=strict)
                index = body
                continue
            if words[body:body + 1] == ['{']:
                yield from actions(path, source, body + 1, source.ends[body], inner, binding, strict)
                index = source.ends[body] + 1
                continue
        elif word == 'headerVisibility' and words[index + 2] == '.':
            name = words[index + 3]
            after = source.ends[index + 1] + 1
            if words[after:after + 2] == ['==', '.'] and words[after + 2] in ('more', 'pinned'):
                body = after + 3
                if words[body:body + 1] == [',']:
                    body = source.body(body)
                if body is not None and words[body:body + 1] == ['{']:
                    yield from actions(path, source, body + 1, source.ends[body], scope + '.' + words[after + 2], name,
                                       strict=strict)
                    index = source.ends[body] + 1
                    continue
        elif path.startswith('apple/Mac/') and word in ('add', 'addItem', 'Shortcut'):
            args = [words[left:right] for left, right in source.arguments(index + 1)]
            if args and args[0][:2] != ['.', 'separator']:
                target = source.fields(index + 1).get('action')
                if word == 'Shortcut':
                    target = args[-2]
                elif word == 'add' and len(args) > 1:
                    target = args[1]
                yield scope, word, ''.join(target or []), binding
        elif path.endswith('.swift') and word in ('Action', 'AgentActionItem', 'init'):
            fields = source.fields(index + 1)
            if word != 'init' or 'placement' in fields or 'id' in fields:
                target = operation(fields.get('perform', []))
                name = identity(fields.get('placement') or fields.get('id') or [])
                yield scope, 'action', (name + ' ' + target).strip(), binding
        elif scope == 'sideButtons' and word == 'append' and words[index + 2] == '.':
            yield scope, 'pane', words[index + 3], binding
        elif path == AGENT_MENU and word == 'add' and words[index + 2] == '.':
            yield scope, 'add', words[index + 3], binding
        elif word in ('put', 'more') and words[index + 2] in ('HeaderAction', 'ConversationHeaderAction'):
            name = words[index + 4]
            yield scope, word, name, name
            index = source.ends[index + 1] + 1
            continue
        elif scope == 'ChatPageTopBar' and word in ('ChatHeader', 'ChatSlimHeader'):
            for prop, value in source.fields(index + 1).items():
                if prop.startswith('on') and not atomic(prop):
                    yield scope, word, prop, operation(value)
        elif word in POSITIONAL_ACTIONS and words[index + 1] == '(':
            # Match the ID and dispatch, never the title, icon or other presentation arguments.
            args = [words[left:right] for left, right in source.arguments(index + 1)]
            key, target = POSITIONAL_ACTIONS[word]
            if len(args) > max(key, target):
                yield scope, word, identity(args[key]), operation(args[target])
        elif word in CONTROLS:
            index, name = control(source, index, strict)
            if name is not None:
                yield scope, word, name, binding
            continue
        elif word in HOST_CONTROLS or extra_control(word):
            _, name = control(source, index, strict)
            if name is not None:
                yield scope, word, name, binding
        elif source.language == 'kt' and words[index + 1] == '(':
            # These suppliers forward existing actions. Compare the dispatch key even at equal counts.
            if word == 'SidebarOrganizerPage':
                yield scope, word, operation(kotlin_argument(source, index + 1, 'key', 0)), binding
            elif word == 'actions' and words[index - 4:index] == ['LocalModuleActions', '.', 'current', '.']:
                yield scope, word, identity(kotlin_argument(source, index + 1, 'slot', 0)), binding
            elif word == 'StatusLine':
                click = kotlin_argument(source, index + 1, 'onClick', 2)
                if click and click != ['null']:
                    yield scope, word, operation(click), binding
            elif scope == 'ConversationShell' and word in ('ChatActionPlacement', 'SecondaryPlacement'):
                # Only class properties own placements, even when a lazy initializer has local variables.
                owner = scope
                for i in source.direct(start - 1):
                    if i >= index:
                        break
                    if words[i] in ('val', 'var'):
                        owner = f'{scope}.{words[i + 1]}'
                field = 'region' if word == 'ChatActionPlacement' else 'surface'
                yield owner, word, identity(kotlin_argument(source, index + 1, field, 2)), binding
        index += 1


# Inspect only display operations, never arbitrary callback bodies or labels.
def operation(words, *, multiple=False):
    if direct := identity(words):
        return direct
    if 'selector' in words and '#' in words:
        return ''.join(words)
    calls = [words[i - 1] for i, token in enumerate(words) if i and token == '(' and
             re.fullmatch(r'[\w$]+', words[i - 1]) and words[i - 1] not in ('log', 'if')]
    return '+'.join(calls) if multiple or len(calls) == 1 else ''


def status_menu_targets(source):
    """Match the same row across revisions as well as counting targets across the menu."""
    w = source.words
    for i, word in enumerate(w[:-1]):
        if word in ('Selector', 'NSSelectorFromString') and w[i + 1] == '(' and w[i - 1] == '=':
            yield w[i - 2], ''.join(w[i:source.ends[i + 1] + 1])
        if word in ('NSMenuItem', 'add', 'addItem') and w[i + 1] == '(' and w[i - 1] != 'func':
            args = [w[a:b] for a, b in source.arguments(i + 1)]
            fields = source.fields(i + 1)
            action = args[1] if word == 'add' and len(args) > 1 else fields.get('action')
            if action:
                row = w[i - 2] if w[i - 1] == '=' else ''.join(args[0])
                yield row, ''.join(action) + ' on ' + ''.join(fields.get('target', ['self']))
        if word in ('action', 'target') and w[i - 1] == '.' and w[i + 1] == '=':
            end = i + 3
            while w[end:end + 1] == ['.'] or w[end:end + 2] == ['?', '?']:
                end += 2 if w[end] == '.' else 3
            end = source.after(end + (w[i + 2] == '#'), '(')
            yield w[i - 2] + '.' + word, ''.join(w[i + 2:end])
        if word == 'func' and 'objc' in w[max(0, i - 3):i]:
            body = source.body(i + 1)
            for j in range(body, source.ends[body]):
                if w[j:j + 2] == ['controller', '.'] and w[j + 3:j + 4] == ['(']:
                    yield w[i + 1], ''.join(w[j + 2:source.ends[j + 3] + 1])


def composer_edges(source):
    """Track attachment keys independently of labels and of how the choices are grouped."""
    w = source.words
    aliases = {}
    for i, word in enumerate(w[:-1]):
        if word.endswith('Key') and w[i + 1] == '=' and (key := literal(w[i + 2:i + 3])):
            aliases[word] = key
        if word == 'ComposerChoice' and w[i - 1] == 'new' and w[i + 1] == '(':
            args = [w[a:b] for a, b in source.arguments(i + 1)]
            key = identity(args[1])
            yield word, aliases.get(key, key)
        if w[i:i + 4] == ['groups', '.', 'set', '('] and (key := literal(w[i + 4:i + 5])):
            yield 'attachment group', key
        if word == 'choices' and w[i + 1] == '.' and w[i + 2] in ('push', 'concat') and w[i + 3] == '(':
            for first, end in source.arguments(i + 3):
                if 'ComposerChoice' not in w[first:end]:
                    yield 'choices', identity(w[first:end])
        if w[i - 2:i + 2] == ['ordered', '.', 'filter', '(']:
            # Collect fall-through cases as well as an unconditional return before the switch.
            cases = []
            for pos in range(i + 2, source.ends[i + 1]):
                if w[pos] in ('case', 'default'):
                    cases.append(w[pos + 1] if w[pos] == 'case' else 'default')
                if w[pos] == 'return':
                    if w[pos + 1] == 'true':
                        for case in cases or ['unconditional']:
                            yield 'direct pass', case
                    cases.clear()


def display_edges(source):
    """Inputs to visibility, ordering and direct-pass branches, including helpers outside the named slots."""
    w = source.words
    starts = {end: start for start, end in source.ends.items()}
    ordered = {}
    for i, word in enumerate(w[:-1]):
        following = w[i + 1]
        if following not in ('(', '=') and word not in {'+', 'concat', 'append', 'push', 'plus', 'addAll', 'to'}:
            continue
        if word == 'selector' and following == '(' and i and w[i - 1] == '#':
            yield 'selector', ''.join(w[i + 2:source.ends[i + 1]])
        if word == 'target' and following == '=' and w[i - 1] == '.':
            yield 'target', ''.join(w[i - 2:i + 3])
        if word == 'to' and following == 'JAction' and w[i + 2:i + 3] == ['(']:
            yield w[i - 1] + ' to JAction', jaction(source, i + 2)
        if (source.language == 'kt' and word in ('menu', 'order') and following == '(' and
                i >= 5 and w[i - 1] == '.' and w[i - 3] == '=' and w[i - 5] in ('val', 'var')):
            ordered[w[i - 4]] = min((b for a, b in source.ends.items() if a < i < b and w[a] == '{'), default=len(w))
        if word in ('push', 'append', 'add') and following == '(' and i >= 2 and w[i - 1] == '.':
            owner = w[i - 2]
            if re.search('(?:actions|filters|tools|menuItems|shortcuts|options|buttons|tabs|ids)$', owner, re.I):
                for first, end in source.arguments(i + 1):
                    if w[first] == '{':
                        fields = source.fields(first)
                        key = identity(fields.get('identity') or fields.get('id') or [])
                        name = (key + ' ' + operation(fields.get('action', []))).strip()
                    else:
                        name = identity(w[first:end])
                    if name and not discovery.atomic(name):
                        yield owner, name
        if word == 'if' and following == '(' and ('id' in w[i + 2:source.ends[i + 1]] or
                                                  'identity' in w[i + 2:source.ends[i + 1]]):
            end = source.ends[i + 1]
            if w[end + 1:end + 3] == ['return', 'true'] or w[end + 1:end + 4] == ['{', 'return', 'true']:
                for token in w[i + 2:end]:
                    if literal([token]):
                        yield 'direct pass', token
        if word in ('+', 'concat', 'append', 'push', 'plus', 'addAll') and i:
            prior = i - 2 if w[i - 1] == '.' else i - 1
            while prior in starts:
                prior = starts[prior] - 1
                if w[prior] in ('compactMap', 'map', 'mapNotNull', 'flatMap', 'filter', 'sortedBy'):
                    prior -= 2
            if (i < ordered.get(w[prior], 0) or
                    source.language == 'kt' and w[prior:prior + 2] == ['menu', '('] or
                    re.fullmatch(r'(?:nativeActionOrder|ordered|arranged|sorted\w*|pinnedDeviceEntries|order)', w[prior])):
                yield 'after ordering', ''.join(w[i:i + 3])
        if following == '=' and re.search(r'(?:actions|menuItems|filters|options|tabs|shortcuts|tools)$', word, re.I):
            start = i + 2
            if w[start:start + 1] in (['listOf'], ['arrayOf']):
                start += 1
            if w[start:start + 1] in (['['], ['(']):
                for first, end in source.arguments(start):
                    if name := identity(w[first:end]):
                        yield word, name


def message_filter(source, start):
    """Direct passes are additions checked by display_edges. Only preserve the eligibility predicate."""
    w = source.words
    index = start + 1
    while index < source.ends[start]:
        if w[index:index + 2] == ['if', '(']:
            body = source.ends[index + 1] + 1
            condition = ''.join('ID' if literal([t]) else t for t in w[index + 2:body - 1])
            if re.fullmatch(r'id===ID(?:\|\|id===ID)*', condition):
                end = source.after(body, '{')
                branch = w[body + 1:end - 1] if end != body else w[body:body + 2]
                if branch in (['return', 'true'], ['return', 'true', ';']):
                    index = end if end != body else body + 2
                    index += w[index] == ';'
                    continue
        yield w[index]
        index += 1


def projections(path, source, *, row_host=False):
    """Keep the provenance of a display filter even when its action count stays constant."""
    w = source.words
    for i, word in enumerate(w[:-1]):
        if path in (CONVERSATION, COMPOSER) and word == 'ForEach' and w[i + 1] == '(':
            first, end = next(source.arguments(i + 1))
            for feed in ('messageMenuIds', 'visibleTools'):
                if feed in w[first:end]:
                    yield 'ForEach', feed
        if (path == CONVERSATION and word == 'messageMore' and w[i - 1] == 'private' or
                path == COMPOSER and word == 'inMore' and w[i - 1] == 'function' or
                path == COMPOSER and word == 'placed' and w[i - 1] != '.' and w[i + 1] == '('):
            body = source.body(i)
            yield word + ' eligibility', ''.join(w[body + 1:source.ends[body]])
        if path == COMPOSER:
            if word == 'inMore' and w[i - 1] != 'function' and w[i + 1] == '(':
                yield word, ''.join(w[i + 2:source.ends[i + 1]])
            if w[i:i + 4] == ['choice', '.', 'placed', '(']:
                end = source.ends[i + 3]
                if w[i - 3:i] == ['if', '(', '!'] and w[end + 1:end + 3] == [')', 'continue']:
                    yield 'choice.placed filter', ''.join(w[i + 4:end])
                else:
                    yield 'choice.placed', ''.join(w[i + 4:end])
            if w[i - 2:i + 2] == ['ordered', '.', 'filter', '(']:
                predicate = w[i + 2:source.ends[i + 1]]
                yield 'filter', 'ordered switch' if 'switch' in predicate else 'ordered'
        if row_host and w[i:i + 3] == ['pinned', '(', 'SecondaryAction']:
            yield 'secondary placement', identity(w[i + 2:source.ends[i + 1]])
        if word in ('showDirectionBadges', 'showDirectionMark', 'showsDirectionBadge',
                    'shows', 'headerVisibility', 'deviceVisibility', 'messageMore', 'choice', 'nativeActionOrder',
                    'pinnedDeviceEntries', 'placedChatMenuActions', 'guardConversationLayoutActions') or (
                word in ('order', 'menu', 'visibility', 'pinned', 'more') and i >= 2 and
                w[i - 1] in ('.', '::') and re.search('placement|layout', w[i - 2], re.I)):
            value = w[i + 2:source.ends[i + 1]] if w[i + 1] == '(' else []
            yield word, identity(value)
        if word in ('filter', 'filterNot', 'takeIf', 'sortedBy', 'sorted') and w[i + 1] in ('(', '{'):
            predicate = w[i + 2:source.ends[i + 1]]
            if path == CONVERSATION and 'messageMore' in predicate:
                predicate = list(message_filter(source, i + 1))
            if any(re.search(r'placement|visibility|pinned|hidden|messageMore|choice|visible', t, re.I)
                   for t in predicate + w[max(0, i - 2):i]):
                yield word, ''.join(predicate)


EXTRA_CONTROLS = {'Link', 'Toggle', 'Switch', 'Badge', 'Picker', 'SegmentedButton', 'RadioButton',
                  'MenuButton', 'AppShortcut', 'OpenURLIntent', 'StaticConfiguration', 'AppIntentConfiguration',
                  'NSMenuItem', 'clickable', 'onTapGesture', 'widgetURL', 'ActionButton', 'FilterChip'}


@lru_cache(maxsize=4096)
def extra_control(word):
    return word in EXTRA_CONTROLS or re.fullmatch(
        r'[A-Z]\w*(?:Button|Toggle|Shortcut|MenuItem|Badge|Widget|LiveActivity|Control|Complication)', word)


def page_actions(source, covered, strict=False):
    """Continue through the rest of a registered file. Exact slots own controls they already inspected."""
    w = source.words
    guards = []
    for i, word in enumerate(w[:-1]):
        if word != 'if' and w[i + 1] not in ('(', '{'):
            continue
        while guards and guards[-1][0] <= i:
            guards.pop()
        if word == 'if':
            body = source.after(i + 1, '(')
            if body == i + 1 and w[body:body + 2] and w[body + 1:body + 2] == ['{']:
                body += 1
            if w[body:body + 1] == ['{']:
                guards.append((source.ends[body], ''.join(w[i + 1:body])))
        if w[i + 1] not in ('(', '{') or w[i - 1] in ('fun', 'func', 'class', 'struct'):
            continue
        if word in CONTROLS:
            if i in covered:
                continue
        elif not extra_control(word):
            continue
        _, name = control(source, i, strict)
        if name is not None:
            yield 'page', word, name, ' && '.join(g for _, g in guards)


def row_marks(source, block, visibility, condition=''):
    """Count leaf views in a row builder. Skip arguments, layout wrappers and styling modifiers."""
    w = source.words
    guards = {}
    for i in source.direct(block):
        word = w[i]
        guard = guards.get(i, condition)
        if word == 'if':
            body = source.after(i + 1, '(')
            if body == i + 1:  # Swift and Loom use an unparenthesized condition.
                body = w.index('{', body, source.ends[block])
            predicate = ''.join(w[i + 1:body])
            predicate = visibility.get(predicate, predicate)
            guards[body] = ' && '.join(filter(None, (guard, predicate)))
            # The next branch runs only if every earlier test in this chain failed.
            following = source.after(body, '{') if w[body] == '{' else source.after(body + 1, '(')
            if w[following] == 'else':
                guards[following + 1] = ' && '.join(filter(None, (guard, f'!({predicate})')))
        elif word == '{':
            if w[i - 2:i] != ['.', 'background']:
                yield from row_marks(source, i, visibility, guard)
        elif word[0].isupper() and w[i + 1] == '(' and w[i - 1] not in ('.', '='):
            end = source.ends[i + 1]
            # Named Compose slots live inside the row call's argument list.
            for first, last in source.arguments(i + 1):
                if (w[first] in ('accessory', 'titleAccessory', 'leading', 'trailing', 'trailingAccessory')
                        and w[first + 1:first + 3] == ['=', '{']):
                    yield from row_marks(source, first + 2, visibility, guard)
                if w[first:first + 2] == ['symbol', ':'] or source.language == 'ets' and first == i + 2:
                    if '?' in w[first:last]:
                        guard += ''.join(w[first:w.index('?', first, last)])
            if w[end + 1] == '{' or word in ('Text', 'Span', 'Spacer', 'EmptyView', 'Divider') or word in CONTROLS:
                continue
            yield word, guard


def row_entries(path, source, hosts):
    w = source.words
    for start, _, name in regions(path, source, hosts):
        if name not in hosts:
            continue
        block = start - 1
        visibility = {}
        if source.language == 'swift':
            # A SwiftUI Button's label contains the whole row. Its action and menus are separate.
            for i in source.direct(block):
                if w[i] == 'let' and w[i + 2] == '=' and w[i + 4:i + 7] == ['.', 'isVisible', '(']:
                    visibility[w[i + 1]] = ''.join(w[i + 3:source.ends[i + 6] + 1])
                if w[i - 2:i + 1] == ['label', ':', '{']:
                    block = i
                    break
        elif source.language == 'ets':
            block = next((source.body(i) for i in source.direct(block) if w[i] == 'build'), block)
        for view, guard in row_marks(source, block, visibility):
            yield name, view, guard
    if source.language == 'loom':
        yield from loom.row_symbols(source, hosts)


def snapshot(files, catalog, parse, discover):
    entries = Counter()
    hidden = set()
    offered = set()
    builders = catalog.builders
    consumers = {client: catalog.consumers(client) | {path} for client, path in catalog.placements.items()}
    paths = (catalog.native_paths | discover).intersection(files)
    for path in sorted(paths, key=lambda path: (path not in catalog.placements.values(), path)):
        platform = next((client for client, hosts in consumers.items() if path in hosts), None)
        try:
            source = parse(files[path], path.rsplit('.', 1)[1])
            # Registered core shell hosts reject the broad verb-name exemption; ordinary discover
            # pages keep it because their bodies are covered by the page policy/page_roots. Compute
            # this before every language branch, including Loom, which otherwise `continue`s early.
            strict = path in catalog.native_paths
            if path in catalog.row_hosts:
                for owner, view, guard in row_entries(path, source, set(catalog.row_hosts[path])):
                    entries[path, catalog.location(path, owner), 'row mark', view, guard] += 1
            if source.language == 'loom':
                is_atomic = discovery.shell_atomic if strict else discovery.atomic
                for kind, name in loom.actions(source, is_atomic=is_atomic):
                    entries[path, 'macos/screen/loom', kind, name, ''] += 1
                continue
            if path in catalog.placements.values():
                for name, wire, is_hidden in placements(path, source):
                    if not name or not wire:
                        raise ValueError('missing header ID or binding')
                    if is_hidden:
                        hidden.add((platform, name))
                    else:
                        entries[path, 'default must be hidden', name, wire, ''] += 1
                continue
            for kind, name in display_edges(source):
                entries[path, 'display', kind, name, ''] += 1
            if path == STATUS_MENU:
                for _, target in status_menu_targets(source):
                    entries[path, 'display', 'menu target', target, ''] += 1
            if path == COMPOSER:
                for kind, name in composer_edges(source):
                    entries[path, 'display', kind, name, ''] += 1
            covered = 0
            inspected = set()
            for start, end, scope in regions(path, source, builders.get(path, set())):
                if start < covered:
                    continue
                covered = end
                inspected.update(range(start, end))
                for surface, kind, name, binding in actions(path, source, start, end, scope, strict=strict):
                    offer = ('harmony', 'overflow', binding) if surface in FILTERED else (path, surface, binding)
                    if (platform, binding) in hidden and offer not in offered:
                        offered.add(offer)
                        continue
                    location = catalog.location(path, scope)
                    entries[path, f'{location} {surface}', kind, name, binding] += 1
            if path in discover:
                for surface, kind, name, binding in page_actions(source, inspected, strict=strict):
                    entries[path, surface, kind, name, binding] += 1
        except (IndexError, KeyError, ValueError, StopIteration) as error:
            raise ValueError(f'{path}: cannot verify native host: {error}') from error
    return entries


def compare(base, head, catalog=None, discover=None, *, moved=()):
    catalog = catalog or slots.local()
    # A binding-only change compares unchanged consumers with two different sets of defaults.
    parse = lru_cache(maxsize=None)(Source)
    if discover is None:
        discover = {p for p in base.keys() | head.keys() if slots.native_source(p) or discovery.loom_screen(p)}
    for path in sorted(set(catalog.placements.values()).intersection(moved)):
        # Hidden entries do not appear in the visible action count. Keep their local-to-wire bindings too.
        language = path.rsplit('.', 1)[1]
        try:
            old, new = (Counter(placements(path, parse(files[path], language))) for files in (base, head))
        except (IndexError, KeyError, ValueError, StopIteration) as error:
            raise ValueError(f'{path}: cannot verify migrated header placements: {error}') from error
        if not old or old != new:
            return [f'{path}: migration changes header placement bindings']
    if base == head:
        # Validate the catalog anchors once even when the trees are identical.
        snapshot(base, catalog, parse, discover)
        return []
    after_entries = snapshot(head, catalog, parse, discover)
    before_entries = snapshot(base, catalog, parse, discover)
    added = after_entries - before_entries
    removed = before_entries - after_entries
    failures = [f'{path}: migration loses {kind} {name} {binding} in {scope}'
                for path, scope, kind, name, binding in sorted(removed) if path in moved]
    for path in sorted((base.keys() & head.keys()) & (catalog.native_paths | discover)):
        if base[path] == head[path] or discovery.loom_screen(path):
            continue
        lang = path.rsplit('.', 1)[1]
        if path == STATUS_MENU:
            old = Counter(status_menu_targets(parse(base[path], lang)))
            new = Counter(status_menu_targets(parse(head[path], lang)))
            # A label edit has no matching old row. Swapping two selectors keeps both rows.
            changed = {row for row, _ in old - new}
            for row, target in new - old:
                if row in changed:
                    failures.append(f'{path}: {row} changed menu target to {target}')
        row_host = path in catalog.row_hosts
        before = Counter(projections(path, parse(base[path], lang), row_host=row_host))
        after = Counter(projections(path, parse(head[path], lang), row_host=row_host))
        for name, key in before - after:
            # A shared candidate filter can replace the per-group attachment checks.
            if name == 'inMore' and ('choice.placed filter', 'layout') in after - before:
                continue
            failures.append(f'{path}: lost visibility or ordering source {name} {key[:80]}')
    for (path, scope, kind, name, binding), count in sorted(added.items()):
        # Even a required operation cannot lose an existing placement binding. Managed shell hosts
        # only honour the narrow dismiss-only name set here too, so a renamed `onConfirm`/`onStop`
        # cannot ride this display-edge suppression.
        is_atomic = discovery.shell_atomic if path in catalog.native_paths else discovery.atomic
        if kind == 'null to JAction' and is_atomic(name):
            if not any(p == path and k.endswith(' to JAction') and n == name for p, _, k, n, _ in removed):
                continue
        if scope == 'page' and binding:
            old = path, scope, kind, name, ''
            used = min(count, removed[old])
            removed[old] -= used
            count -= used
            if not count:
                continue
        entry = ' '.join(dict.fromkeys(filter(None, (kind, name, binding))))
        failures.append(f'{path}: {scope}: {count} new {entry}. Check the native placement binding.')
    return failures


def check(change, catalog, discover=(), *, moved=()):
    touched = catalog.native_paths.intersection(change.touched) | set(discover)
    if not touched:
        return []
    paths = set(touched)
    for platform, placement in catalog.placements.items():
        consumers = catalog.consumers(platform)
        if placement in touched:
            paths.update(consumers)
        elif touched & consumers:
            paths.add(placement)
    before = change.repo.blobs(change.base, sorted(paths))
    after = {**before, **change.as_merged(sorted(touched))}
    for path in touched.intersection(moved):
        before[path], after[path] = moved[path]

    def decode(blobs):
        for path, data in blobs.items():
            if data is not None and not isinstance(data, bytes):
                raise ValueError(f'{path}: resolve the merge conflict before checking native hosts')
        return {path: data.decode('utf-8') for path, data in blobs.items() if data is not None}

    return compare(decode(before), decode(after), catalog, set(discover), moved=moved)
