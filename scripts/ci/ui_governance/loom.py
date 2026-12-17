"""PersonaMacLoom screen controls and their bindings, independent of layout and copy."""

from .discovery import atomic
from .lexical import literal


CONTROLS = {'Button', 'Menu', 'MenuItem', 'Toggle', 'Switch', 'Segments', 'Picker',
            'SwitchRow', 'PermissionRow', 'NavItem', 'onTap', 'onChange'}


def row_symbols(source, hosts):
    """A caller can turn the existing symbol into a badge without adding a view."""
    w = source.words
    helpers = {w[i + 1]: source.ends[i + 2] + 2 for i, word in enumerate(w[:-2])
               if word == 'func' and w[i + 2] == '(' and w[source.ends[i + 2] + 1] == '='}
    for i, name in enumerate(w[:-1]):
        if name not in hosts or w[i - 1] == 'component' or w[i + 1] != '(':
            continue
        symbol = source.fields(i + 1).get('symbol', [])
        if symbol and symbol[0] in helpers:
            start = helpers[symbol[0]]
            end = next(j for j in range(start, len(w)) if w[j] in ('?', 'func', 'component'))
            symbol = w[start:end + 1]
        predicate = ''.join(symbol[:symbol.index('?')]) if '?' in symbol else ''
        yield name, 'symbol', predicate


def dispatch(source, body):
    """Loom uses emit(event, ...) and app operations. The first argument can be a route."""
    w = source.words
    for i in range(body + 1, source.ends[body]):
        if w[i + 1] != '(' or not (w[i] == 'emit' or w[i - 2:i] == ['app', '.']):
            continue
        arg = literal(w[i + 2:i + 3]) or ''
        yield arg if w[i] == 'emit' else w[i] + (arg if w[i].startswith('open') else '')


def actions(source, is_atomic=atomic):
    """Yield ``(kind, name)`` controls.

    ``is_atomic`` decides which callback/dispatch names are harmless enough to omit. The broad
    :func:`atomic` predicate is the historical default for undiscovered Loom screens; registered
    core shell hosts pass the narrow ``shell_atomic`` predicate so a renamed ``retry``/``confirm``
    action cannot wash through the name exemption.
    """
    w = source.words
    for i, kind in enumerate(w[:-1]):
        if kind not in CONTROLS or w[i + 1] not in ('(', '{') or w[i - 1] in ('component', 'func', 'on'):
            continue
        body = source.after(i + 1, '(')
        fields = source.fields(i + 1) if body != i + 1 else {}
        name = next((''.join(fields[k]) for k in ('name', 'route', 'kind', 'isOn', 'binding', 'value', 'action')
                     if k in fields), '')
        if kind in ('Button', 'MenuItem', 'onTap', 'onChange') and w[body:body + 1] == ['{']:
            # A custom button's first block draws the label. Its onTap is inspected separately.
            if w[source.ends[body] + 1:source.ends[body] + 3] == ['.', 'onTap']:
                continue
            name = ' '.join(dispatch(source, body)) or name
            if is_atomic(name):
                continue
        yield kind, name
