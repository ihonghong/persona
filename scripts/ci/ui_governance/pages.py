"""Exact, audited page bodies. Ownership and directory names grant no exemptions."""
import json
from pathlib import PurePosixPath
import re

from . import slots
from .lexical import tokens


PATH = "spec/ui-governance/page-exemptions.json"
# Use the production root as the client. Only page implementation files are eligible.
SUFFIXES = {
    "web": (".tsx", ".jsx"), "apple": (".swift", ".loom"), "android": (".kt",),
    "harmony": (".ets",), "desktop": (".tsx", ".jsx"), "browser-extension": (".html", ".jsx", ".tsx"),
}
# Applied only to proposed exceptions, never to discover controls across the tree.
SHARED = re.compile(r"chat|conversation|message|timeline|composer|sidebar|navigation|navigator|"
                    r"tabbar|router|shell|root|spacepro|^nav|^appbar|^mainactivity|"
                    r"^settings(home|categor|entries)")
SHARED_SYMBOLS = {"ConversationContent", "ChatView", "ConversationTimeline", "MessageStream",
                  "MessageList", "RootView", "AppShell", "NavigationRoot", "ShellHeaderSlots"}
WILDCARD = re.compile(r"[*?\[\]{}]")
# A directory root always ends in "/"; an exclude may name one file or a directory prefix.
ROOT_KEYS = {"client", "root", "rationale"}
ROOT_EXCLUDE_KEYS = ROOT_KEYS | {"exclude"}
# Concrete launcher/entry stems no page record or directory root may exempt.
PROTECTED_STEMS = {"app", "main", "index"}


def protected_source(path):
    """Whether a concrete source path is itself a shell, conversation or launcher surface.

    Exact ``pages`` records and the files a ``page_root`` discovers share this rule: a protected
    name cannot become a page merely by living under an audited directory.
    """
    file = PurePosixPath(path)
    if file.stem.lower() in PROTECTED_STEMS:
        return True
    return any(SHARED.search(re.sub("[-_.]", "", part.lower())) for part in file.parts)


class PageRoot:
    """One audited directory prefix and the shell/slot/special paths carved out of it."""

    __slots__ = ("client", "root", "excludes", "rationale")

    def __init__(self, client, root, excludes, rationale):
        self.client = client
        self.root = root
        # Excludes are normalized paths without a trailing slash; each excludes the path and its subtree.
        self.excludes = tuple(excludes)
        self.rationale = rationale

    def is_excluded(self, path):
        return any(path == item or path.startswith(item + "/") for item in self.excludes)

    def in_scope(self, path):
        """Prefix and explicit-exclude decision, before the protected-name rule."""
        return path.startswith(self.root) and not self.is_excluded(path)

    def covers(self, path):
        return self.in_scope(path) and not protected_source(path)


class Policy(set):
    """The exact per-file ``pages`` set plus the validated ``page_roots``.

    It stays a ``set`` of exact page paths so existing callers that iterate or compare it keep working;
    ``roots`` and ``covers`` add the directory-level policy.
    """

    def __init__(self, pages=(), roots=()):
        super().__init__(pages)
        self.roots = tuple(roots)

    def covers(self, path):
        return path in self or any(root.covers(path) for root in self.roots)


def reject_protected_root_members(roots, paths):
    """Fail closed when a protected-named source survives inside a root without an explicit exclude.

    ``paths`` must be the concrete sources present in the tree being validated (the merge tree for
    the PR gate); sources the merge removes are absent and therefore not reported.
    """
    for root in roots:
        suffixes = SUFFIXES.get(root.client, ())
        for path in sorted(paths):
            if not root.in_scope(path) or not path.endswith(suffixes) or not slots.valid_source(path):
                continue
            if protected_source(path):
                raise ValueError(
                    f"{PATH}: protected UI source {path} under page_root {root.root!r}; "
                    "exclude it explicitly or keep it out of the root")


def _strict_path(value, *, directory):
    """A POSIX relative path with no wildcard, traversal, whitespace or absolute prefix."""
    if not isinstance(value, str) or not value.strip() or value.startswith("/") or "\\" in value \
            or "\x00" in value or re.search(r"\s", value) or WILDCARD.search(value):
        raise ValueError(f"{PATH}: invalid relative path {value!r}")
    if directory and not value.endswith("/"):
        raise ValueError(f"{PATH}: page_root must be a directory prefix ending in '/': {value!r}")
    body = value[:-1] if value.endswith("/") else value
    parts = body.split("/")
    if not body or any(part in ("", ".", "..") for part in parts):
        raise ValueError(f"{PATH}: invalid relative path {value!r}")
    return body


def _parse_page(row, hosts):
    if (not isinstance(row, dict) or set(row) != {"client", "path", "rationale"} or
            any(not isinstance(field, str) or not field.strip() for field in row.values())):
        raise ValueError(f"{PATH}: invalid page, expected client, path and rationale")
    path, client = row["path"], row["client"]
    if (not slots.valid_source(path) or WILDCARD.search(path) or client != path.partition("/")[0]
            or not path.endswith(SUFFIXES.get(client, ()))):
        raise ValueError(f"{PATH}: invalid page source for {client}: {path!r}")
    if path in hosts or protected_source(path):
        raise ValueError(f"{PATH}: protected UI source {path}")
    return path


def _parse_root(row, hosts, index):
    if not isinstance(row, dict) or set(row) not in (ROOT_KEYS, ROOT_EXCLUDE_KEYS):
        raise ValueError(f"{PATH}: invalid page_root #{index}: expected client, root and rationale, "
                         "with optional exclude")
    client, root, rationale = row["client"], row["root"], row["rationale"]
    if not all(isinstance(field, str) and field.strip() for field in (client, root, rationale)):
        raise ValueError(f"{PATH}: invalid page_root #{index}: client, root and rationale must be nonempty")
    if client not in SUFFIXES:
        raise ValueError(f"{PATH}: invalid page_root client {client!r}")
    body = _strict_path(root, directory=True)
    parts = body.split("/")
    if client != parts[0]:
        raise ValueError(f"{PATH}: page_root {root!r} does not match client {client!r}")
    for part in parts:
        if SHARED.search(re.sub("[-_.]", "", part.lower())):
            raise ValueError(f"{PATH}: protected shell, conversation or navigation directory in {root!r}")
    raw_excludes = row.get("exclude", [])
    if not isinstance(raw_excludes, list) or any(not isinstance(item, str) or not item.strip()
                                                 for item in raw_excludes):
        raise ValueError(f"{PATH}: page_root {root!r} exclude must be a list of nonempty paths")
    excludes, seen = [], set()
    for item in raw_excludes:
        normalized = _strict_path(item, directory=False)
        if not item.startswith(root):
            raise ValueError(f"{PATH}: exclude {item!r} must stay under page_root {root!r}")
        if normalized in seen:
            raise ValueError(f"{PATH}: duplicate exclude {item!r} under {root!r}")
        seen.add(normalized)
        excludes.append(normalized)
    parsed = PageRoot(client, root, excludes, rationale)
    # Every registered host under the root is a shell/slot surface: it must be carved out explicitly.
    for host in hosts:
        if host.startswith(root) and not parsed.is_excluded(host):
            raise ValueError(f"{PATH}: registered host {host} falls under page_root {root!r}; "
                             "exclude it explicitly or keep it out of the root")
    return parsed


def parse(text, hosts):
    try:
        data = json.loads(text, object_pairs_hook=lambda pairs: slots.unique(pairs, PATH))
    except json.JSONDecodeError as error:
        raise ValueError(f"{PATH}: {error}") from error
    if (not isinstance(data, dict) or "pages" not in data or not isinstance(data["pages"], list)
            or set(data) - {"pages", "page_roots"}):
        raise ValueError(f"{PATH}: expected a pages array and optional page_roots array")
    paths = set()
    for row in data["pages"]:
        path = _parse_page(row, hosts)
        if path in paths:
            raise ValueError(f"{PATH}: duplicate page {path}")
        paths.add(path)
    raw_roots = data.get("page_roots", [])
    if not isinstance(raw_roots, list):
        raise ValueError(f"{PATH}: expected page_roots to be an array")
    roots = []
    seen_roots = set()
    for index, row in enumerate(raw_roots):
        root = _parse_root(row, hosts, index)
        if root.root in seen_roots:
            raise ValueError(f"{PATH}: duplicate page_root {root.root}")
        for earlier in roots:
            if root.root.startswith(earlier.root) or earlier.root.startswith(root.root):
                raise ValueError(f"{PATH}: page_roots overlap: {earlier.root} and {root.root}")
        seen_roots.add(root.root)
        roots.append(root)
    return Policy(paths, roots)


def check_source(path, data):
    words = tokens(data.decode()) if data else []
    if not words:
        raise ValueError(f"{PATH}: missing or empty page {path}")
    # A shared body cannot become a page by renaming its file.
    if any(SHARED_SYMBOLS.intersection(word[0].split(".")) for word in words):
        raise ValueError(f"{PATH}: protected UI content in {path}")
