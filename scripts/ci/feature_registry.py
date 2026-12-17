#!/usr/bin/env python3
"""Check the format of spec/features.yaml, the feature registry.

The registry lists every feature switch with its stage (dev, beta, stable, deprecated, removed). This checker reads only
that file: it never scans source code, so it holds no other change to the registry.

Usage:
    python3 scripts/ci/feature_registry.py [--spec spec/features.yaml]
"""
import argparse
import datetime
from pathlib import Path
import re
import sys

import yaml

ROOT = Path(__file__).resolve().parents[2]
DEFAULT_SPEC = Path("spec/features.yaml")

STAGES = ("dev", "beta", "stable", "deprecated", "removed")
AUDIENCES = ("assistant", "agents")
SCOPES = ("manager", "device")
CLIENTS = ("server", "web", "ios")
KINDS = ("additive", "replaces")
COSTS = ("none", "model")
DATA_WHEN_OFF = ("keep_readonly", "no_data")

TOP_LEVEL_KEYS = frozenset({"schema_version", "features"})
LIVE_REQUIRED = frozenset({"id", "summary", "stage", "audience", "scope", "clients", "refs"})
LIVE_OPTIONAL = frozenset({
    "stored", "lock", "file_default", "requires", "kind", "cost", "data_when_off", "beta_since", "stable_since",
})
REMOVED_REQUIRED = frozenset({"id", "summary", "stage", "removed"})
REMOVED_OPTIONAL = frozenset({"refs"})
# The stages that must say when the feature reached beta, and the ones that must say when it reached stable.
NEEDS_BETA_SINCE = frozenset({"beta", "stable", "deprecated"})
NEEDS_STABLE_SINCE = frozenset({"stable", "deprecated"})

ID_RE = re.compile(r"^[a-z][a-z0-9]*(?:_[a-z0-9]+)*$")
MODULE_RE = re.compile(r"^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$")
MANAGER_JSON_RE = re.compile(r"^[a-z][a-z0-9_]*(?:\.[a-z0-9_]+)+$")
ENV_RE = re.compile(r"^PERSONA_[A-Z0-9_]+$")
RELEASE_RE = re.compile(r"^v\d+\.\d+\.\d+$")
LEDGER_RE = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z0-9]+)*$")


class UniqueKeyLoader(yaml.SafeLoader):
    """SafeLoader that refuses a mapping key written twice, at any depth."""


def _construct_unique_mapping(loader, node, deep=False):
    mapping = {}
    for key_node, value_node in node.value:
        key = loader.construct_object(key_node, deep=deep)
        if key in mapping:
            raise yaml.constructor.ConstructorError(
                "while constructing a mapping", node.start_mark, f"found duplicate key {key!r}", key_node.start_mark)
        mapping[key] = loader.construct_object(value_node, deep=deep)
    return mapping


UniqueKeyLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _construct_unique_mapping)


def load_text(text, source=str(DEFAULT_SPEC)):
    """Parse the registry; raises ValueError on a syntax error or a duplicate key."""
    try:
        return yaml.load(text, Loader=UniqueKeyLoader)
    except yaml.YAMLError as exc:
        raise ValueError(f"{source}: {exc}") from exc


def _is_date(value):
    return isinstance(value, datetime.date) and not isinstance(value, datetime.datetime)


def _text(value):
    return isinstance(value, str) and value.strip() == value and value != "" and "\n" not in value


def _one_of(where, value, allowed, errors):
    """A mapping with exactly one key from allowed and a non-empty one-line string value; returns that key or None."""
    if not isinstance(value, dict) or len(value) != 1 or next(iter(value)) not in allowed:
        errors.append(f"{where} must be a mapping with exactly one of {', '.join(allowed)}")
        return None
    key, text = next(iter(value.items()))
    if not _text(text) or " " in text:
        errors.append(f"{where}.{key} must be a non-empty string without spaces")
        return None
    return key


def _check_lock(where, value, errors):
    key = _one_of(where, value, ("manager_json", "env"), errors)
    if key == "manager_json" and not MANAGER_JSON_RE.match(value[key]):
        errors.append(f"{where}.manager_json must be a dotted manager.json key such as assistant.example")
    if key == "env" and not ENV_RE.match(value[key]):
        errors.append(f"{where}.env must be a PERSONA_ environment variable")


def _check_live(where, entry, stage, errors):
    if entry["audience"] not in AUDIENCES:
        errors.append(f"{where}.audience must be one of {', '.join(AUDIENCES)}")
    scope = entry["scope"]
    if scope not in SCOPES:
        errors.append(f"{where}.scope must be one of {', '.join(SCOPES)}")
    clients = entry["clients"]
    if not isinstance(clients, list) or not clients or len(set(map(str, clients))) != len(clients) \
            or any(c not in CLIENTS for c in clients):
        errors.append(f"{where}.clients must be a non-empty list of distinct values from {', '.join(CLIENTS)}")
    refs = entry["refs"]
    if not isinstance(refs, list) or not refs or len(set(map(repr, refs))) != len(refs) \
            or any(isinstance(r, bool) or not isinstance(r, int) or r <= 0 for r in refs):
        errors.append(f"{where}.refs must be a non-empty list of distinct issue or pull request numbers")
    if "stored" in entry:
        key = _one_of(f"{where}.stored", entry["stored"], ("field", "local"), errors)
        wanted = "field" if scope == "manager" else "local"
        if key is not None and scope in SCOPES and key != wanted:
            errors.append(f"{where}.stored: a {scope} feature stores its choice under {wanted}")
    if "lock" in entry:
        _check_lock(f"{where}.lock", entry["lock"], errors)
    if "file_default" in entry:
        key = _one_of(f"{where}.file_default", entry["file_default"], ("manager_json",), errors)
        if key and not MANAGER_JSON_RE.match(entry["file_default"][key]):
            errors.append(f"{where}.file_default.manager_json must be a dotted manager.json key such as assistant.example")
    if "lock" in entry and "file_default" in entry:
        errors.append(f"{where}: a lock always wins, so a file_default beside it is never used")
    if scope == "device" and ("lock" in entry or "file_default" in entry):
        errors.append(f"{where}: a device feature has no manager.json or environment value")
    for field, allowed in (("kind", KINDS), ("cost", COSTS), ("data_when_off", DATA_WHEN_OFF)):
        if field in entry and entry[field] not in allowed:
            errors.append(f"{where}.{field} must be one of {', '.join(allowed)}")
    beta, stable = entry.get("beta_since"), entry.get("stable_since")
    if stage in NEEDS_BETA_SINCE and "beta_since" not in entry:
        errors.append(f"{where}: a {stage} feature needs beta_since")
    if stage not in NEEDS_BETA_SINCE and "beta_since" in entry:
        errors.append(f"{where}: a {stage} feature has no beta_since")
    if stage in NEEDS_STABLE_SINCE and "stable_since" not in entry:
        errors.append(f"{where}: a {stage} feature needs stable_since")
    if stage not in NEEDS_STABLE_SINCE and "stable_since" in entry:
        errors.append(f"{where}: a {stage} feature has no stable_since")
    if "beta_since" in entry and not _is_date(beta):
        errors.append(f"{where}.beta_since must be a date (YYYY-MM-DD)")
        beta = None
    if "stable_since" in entry:
        if not isinstance(stable, dict) or set(stable) != {"date", "release"}:
            errors.append(f"{where}.stable_since must be a mapping with date and release")
        else:
            if not _is_date(stable["date"]):
                errors.append(f"{where}.stable_since.date must be a date (YYYY-MM-DD)")
            elif _is_date(beta) and stable["date"] < beta:
                errors.append(f"{where}: stable_since.date is before beta_since")
            if not isinstance(stable["release"], str) or not RELEASE_RE.match(stable["release"]):
                errors.append(f"{where}.stable_since.release must be a stable release tag such as v1.2.3")


def _check_removed(where, entry, errors):
    removed = entry["removed"]
    if not isinstance(removed, dict) or not set(removed) <= {"graduated", "ledger"} or "graduated" not in removed:
        errors.append(f"{where}.removed must be a mapping with graduated and an optional ledger")
        return
    if not isinstance(removed["graduated"], bool):
        errors.append(f"{where}.removed.graduated must be true or false")
    ledger = removed.get("ledger", [])
    if not isinstance(ledger, list) or any(not isinstance(i, str) or not LEDGER_RE.match(i) for i in ledger) \
            or len(set(map(str, ledger))) != len(ledger):
        errors.append(f"{where}.removed.ledger must be a list of distinct retirement ids")
    if "refs" in entry:
        refs = entry["refs"]
        if not isinstance(refs, list) or any(isinstance(r, bool) or not isinstance(r, int) or r <= 0 for r in refs):
            errors.append(f"{where}.refs must be a list of issue or pull request numbers")


def validate(doc):
    """Return every format error in a parsed registry; an empty list means it is well formed."""
    if not isinstance(doc, dict) or set(doc) != TOP_LEVEL_KEYS:
        return [f"the registry must be a mapping with exactly {', '.join(sorted(TOP_LEVEL_KEYS))}"]
    errors = []
    if doc["schema_version"] != 1 or isinstance(doc["schema_version"], bool):
        errors.append("schema_version must be 1")
    features = doc["features"]
    if not isinstance(features, list) or not features:
        return errors + ["features must be a non-empty list"]
    stages, seen_stored, seen_lock = {}, {}, {}
    for index, entry in enumerate(features):
        where = f"features[{index}]"
        if not isinstance(entry, dict):
            errors.append(f"{where} must be a mapping")
            continue
        fid = entry.get("id")
        if not isinstance(fid, str) or not ID_RE.match(fid):
            errors.append(f"{where}.id must be snake_case")
        else:
            where = f"{where} ({fid})"
            if fid in stages:
                errors.append(f"{where}: duplicate id")
        stage = entry.get("stage")
        if stage not in STAGES:
            errors.append(f"{where}.stage must be one of {', '.join(STAGES)}")
            continue
        if isinstance(fid, str):
            stages[fid] = stage
        required, optional = (REMOVED_REQUIRED, REMOVED_OPTIONAL) if stage == "removed" else (LIVE_REQUIRED, LIVE_OPTIONAL)
        missing = sorted(required - set(entry))
        unknown = sorted(set(entry) - required - optional)
        if missing:
            errors.append(f"{where}: missing {', '.join(missing)}")
        if unknown:
            errors.append(f"{where}: {'a removed feature takes no' if stage == 'removed' else 'unknown keys'} "
                          f"{', '.join(unknown)}")
        if missing:
            continue
        if not _text(entry["summary"]):
            errors.append(f"{where}.summary must be one non-empty line")
        if stage == "removed":
            _check_removed(where, entry, errors)
            continue
        _check_live(where, entry, stage, errors)
        for key, seen in (("stored", seen_stored), ("lock", seen_lock)):
            value = entry.get(key)
            if isinstance(value, dict) and len(value) == 1:
                slot = next(iter(value.items()))
                if slot in seen:
                    errors.append(f"{where}.{key} is also used by {seen[slot]}")
                seen[slot] = fid
    for index, entry in enumerate(features):
        if not isinstance(entry, dict) or entry.get("stage") not in STAGES or "requires" not in entry \
                or entry.get("stage") == "removed":
            continue
        where = f"features[{index}] ({entry.get('id')})"
        requires = entry["requires"]
        if not isinstance(requires, dict) or not requires or not set(requires) <= {"features", "modules"}:
            errors.append(f"{where}.requires must be a mapping with features and/or modules")
            continue
        for kind, values in requires.items():
            if not isinstance(values, list) or not values or len(set(map(str, values))) != len(values):
                errors.append(f"{where}.requires.{kind} must be a non-empty list of distinct ids")
                continue
            for value in values:
                if kind == "modules" and (not isinstance(value, str) or not MODULE_RE.match(value)):
                    errors.append(f"{where}.requires.modules: {value!r} is not a module id")
                if kind == "features":
                    if value == entry.get("id"):
                        errors.append(f"{where}.requires.features names the feature itself")
                    elif value not in stages:
                        errors.append(f"{where}.requires.features: {value!r} is not in the registry")
                    elif stages[value] == "removed":
                        errors.append(f"{where}.requires.features: {value!r} is removed")
    return errors


def check_file(path):
    path = Path(path)
    try:
        doc = load_text(path.read_text(encoding="utf-8"), str(path))
    except (OSError, ValueError) as exc:
        return [str(exc)], 0
    errors = validate(doc)
    count = len(doc["features"]) if isinstance(doc, dict) and isinstance(doc.get("features"), list) else 0
    return errors, count


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--spec", default=str(ROOT / DEFAULT_SPEC), help="registry file (default: spec/features.yaml)")
    args = parser.parse_args(argv)
    errors, count = check_file(args.spec)
    if errors:
        for error in errors:
            print(f"feature registry: {error}", file=sys.stderr)
        return 1
    print(f"feature registry: {count} features, format OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
