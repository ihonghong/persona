"""The shared shell boundaries used by the trusted Git comparison."""
import json
from pathlib import Path
import re

from . import discovery
from .lexical import tokens

PATH = "spec/ui-governance/slots.json"
ROLES = {"containers", "builders", "bindings"}


def unique(pairs, path=PATH):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"{path}: duplicate key {key}")
        result[key] = value
    return result


def declarations(value, prefix=()):
    """Keep the role and source of each declaration, independent of list order."""
    if isinstance(value, dict) and value:
        for key, child in value.items():
            yield from declarations(child, (*prefix, key))
    elif isinstance(value, list) and value:
        for name in value:
            if not isinstance(name, str) or not name:
                raise ValueError(f"{PATH}: invalid slot in {prefix}")
            yield (*prefix, "[]", name)
    elif isinstance(value, str) and value:
        yield (*prefix, value)
    else:
        raise ValueError(f"{PATH}: empty or invalid slot at {prefix}")


def native_source(path):
    return path.endswith((".swift", ".kt", ".ets")) or path.startswith("harmony/") and path.endswith(".ts")


def valid_source(path):
    return (discovery.production(path) and not re.search(r"[\s\x00\\]", path)
            and all(part not in ("", ".", "..") for part in path.split("/")))


def web_paths(web):
    """Source paths in the Web header graph, including its callers and children."""
    if web is None:
        return set()
    container, builders, bindings = web["container"], web["builders"], web["bindings"]
    return {container["path"], *container["shellHeaders"], *builders["arrays"], *builders["callers"],
            bindings["placements"], *bindings["children"], *bindings["renderers"]}


def rows(data):
    if (not isinstance(data, dict) or data.keys() - {"slots", "migrations"} or
            not isinstance(data.get("slots"), list) or not data["slots"]):
        raise ValueError(f"{PATH}: expected a nonempty slots array and optional migrations")
    keys = ("client", "surface", "adapter")
    for row in data["slots"]:
        if (not isinstance(row, dict) or set(row) != {*keys, "binding"} or
                any(not isinstance(row[k], str) or not row[k].strip() for k in keys)):
            raise ValueError(f"{PATH}: expected client, surface, adapter and binding")
        yield row["client"], row["surface"], row["adapter"], row["binding"]


def migrations(records, paths):
    """Each endpoint belongs to one move. Disjoint endpoints rule out chains and cycles."""
    if not isinstance(records, list):
        raise ValueError(f"{PATH}: expected a migrations array")
    moves = {}
    endpoints = set()
    for record in records:
        if (not isinstance(record, dict) or set(record) != {"from", "to"} or
                any(not isinstance(p, str) or not p.strip() for p in record.values())):
            raise ValueError(f"{PATH}: expected migration from and to source paths")
        old, new = record["from"], record["to"]
        if old == new or endpoints.intersection((old, new)):
            raise ValueError(f"{PATH}: duplicate or cyclic migration {old} -> {new}")
        endpoints.update((old, new))
        if old in paths or new not in paths:
            raise ValueError(f"{PATH}: migration must retire {old} and register {new}")
        moves[old] = new
    return moves


class Catalog:
    def __init__(self, text):
        self.entries = set()
        self.web = None
        self.roles = {}
        self.row_hosts = {}
        self.banner_hosts = {}
        self.message_hosts = {}
        self.action_hosts = {}
        self.display_hosts = {}
        self.composer_hosts = {}
        self.root_hosts = {}
        self.module_hosts = {}
        self.essential_controls = {}
        self.placements = {}
        self.locations = {}
        data = json.loads(text, object_pairs_hook=unique)
        for client, surface, adapter, binding in rows(data):
            if not isinstance(binding, dict) or not binding:
                raise ValueError(f"{PATH}: invalid binding for {client}")
            prefix = client, surface, adapter
            # Keep the existing Web graph intact, including caller props and array names.
            if client == "web" and "container" in binding:
                if self.web is not None:
                    raise ValueError(f"{PATH}: ambiguous Web header graph")
                self.web = binding
                self.entries.update(declarations(binding, prefix))
                continue
            for path, roles in binding.items():
                if (not isinstance(roles, dict) or not roles or roles.keys() - ROLES or
                        any(not isinstance(group, list) or not group for group in roles.values())):
                    raise ValueError(f"{PATH}: unknown slot role for {path}")
                if client == "web" and surface == "root-overlays":
                    self.root_hosts[path] = roles
                if client == "web" and surface == "module-contributions":
                    self.module_hosts[path] = roles
                for role, names in roles.items():
                    for name in names:
                        if not isinstance(name, str) or not name:
                            raise ValueError(f"{PATH}: invalid {role} for {path}")
                        entry = (*prefix, path, role, name)
                        if entry in self.entries:
                            raise ValueError(f"{PATH}: duplicate managed slot {entry}")
                        self.entries.add(entry)
                        if name == "headerPlacements":
                            if role != "bindings" or self.placements.setdefault(client, path) != path:
                                raise ValueError(f"{PATH}: ambiguous placement binding for {client}")
                            continue
                        self.locations.setdefault((path, name), set()).add((*prefix, role))
                        self.roles.setdefault(path, {}).setdefault(role, set()).add(name)
                        if surface == "conversation-row":
                            self.row_hosts.setdefault(path, {})[name] = role
                        if client == "web" and surface == "conversation-banners":
                            self.banner_hosts.setdefault(path, {})[name] = role
                        if client == "web" and surface in ("message-stream", "message-body"):
                            self.message_hosts.setdefault(path, []).append(name)
                        if client == "web" and surface == "message-display-mode":
                            self.display_hosts.setdefault(path, {})[name] = role
                        if client == "web" and surface == "composer":
                            self.composer_hosts.setdefault(path, []).append(name)
                        if client == "web" and surface == "composer-essential":
                            self.essential_controls.setdefault(path, {})[name] = role
                        if client == "web" and surface == "message-actions":
                            self.action_hosts.setdefault(path, []).append(name)
        if self.roles.keys() & set(self.placements.values()):
            raise ValueError(f"{PATH}: ambiguous placement binding")
        self.migrations = migrations(data.get("migrations", []), self.source_paths)

    def location(self, path, symbol):
        """Distinguish two suppliers with the same name in different declared roles."""
        return ", ".join("/".join((*prefix, symbol))
                         for prefix in sorted(self.locations.get((path, symbol), ())))

    def consumers(self, client):
        return {path for (path, _), bindings in self.locations.items()
                if native_source(path) and any(prefix[0] == client for prefix in bindings)}

    @property
    def builders(self):
        """Symbols used for lexical lookup only. Coverage keeps all three roles."""
        return {path: set().union(*roles.values()) for path, roles in self.roles.items()
                if native_source(path) or discovery.loom_screen(path)}

    @property
    def native_paths(self):
        return self.builders.keys() | set(self.placements.values())

    @property
    def source_paths(self):
        return set(self.roles) | set(self.placements.values()) | web_paths(self.web)

    def moves_from(self, base):
        """A declaration already in the parent cannot authorize another retirement."""
        return dict(sorted(self.migrations.items() - base.migrations.items()))

    def host_entries(self, path, replacement):
        """Substitute only the source field, never a role, symbol, caller prop or client."""
        for entry in self.entries:
            if entry[3] == path:
                yield (*entry[:3], replacement, *entry[4:])
            elif entry[3:5] in (("builders", "callers"), ("bindings", "children")):
                if entry[5:] == ("[]", path):
                    yield (*entry[:6], replacement)
            elif entry[3:5] in (("container", "path"), ("container", "shellHeaders"), ("builders", "arrays"),
                                ("bindings", "placements"), ("bindings", "renderers")) and entry[5] == path:
                yield (*entry[:5], replacement, *entry[6:])

    def losses(self, candidate, *, before=None, after=None):
        """Only a verified move can account for a removed declaration."""
        removed = self.entries - candidate.entries
        problems = []
        paths = self.source_paths
        for old, new in candidate.moves_from(self).items():
            prior = (before or {}).get(old)
            source = (after or {}).get(new)
            label = f"{PATH}: migration {old} -> {new}"
            if old not in paths or new in paths:
                problems.append(f"{label} needs a registered source and a fresh destination")
            elif (not valid_source(old) or not valid_source(new) or old.partition("/")[0] != new.partition("/")[0]
                  or Path(old).suffix != Path(new).suffix):
                problems.append(f"{label} must preserve the production platform and source type")
            elif set(self.host_entries(old, new)) != set(candidate.host_entries(new, new)):
                problems.append(f"{label} changes managed roles or bindings")
            elif not prior or not prior.strip() or not source or not source.strip():
                problems.append(f"{label} requires both live sources")
            elif new in before or after.get(old) is not None:
                problems.append(f"{label} expected a source move to a new file")
            else:
                # A comment or a longer identifier cannot stand in for a named role.
                names = {name for group in self.roles.get(old, {}).values() for name in group}
                if new.endswith(".html"):
                    markup = discovery.Markup(new)
                    markup.feed(source.decode())
                    markup.close()
                    symbols = markup.ids
                    missing = names - symbols
                else:
                    symbols = {part for token in tokens(source.decode()) for part in token[0].split(".")}
                    missing = {name for name in names if not symbols.issuperset(name.split("."))}
                if not symbols or missing:
                    problems.append(f"{label} missing source bindings {sorted(missing)}")
                    continue
                removed.difference_update(self.host_entries(old, old))
        return problems + [f"{PATH}: removed managed slot {' / '.join(entry)}" for entry in sorted(removed)]


def local():
    return Catalog((Path(__file__).resolve().parents[3] / PATH).read_bytes())
