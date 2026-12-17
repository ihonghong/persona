"""Check the structure of candidate guards as data. Only the parent runs."""
import ast


# Keep the enforcement edges small. The parent still runs all of its own
# comparisons, even if a proposed implementation changes their behavior.
CHECKS = {
    "main": {"ui_governance_failures"},
    "check": {"system_surface_failures"},
    "system_surface_failures": {"discovery.system_manifest", "discovery.android_xml", "system_surfaces.failures"},
    "ui_governance_failures": {"ui_registry_failures", "ui_pages", "ui_move_failures", "ui_placement_failures",
                               "system_surface_failures", "native_host_guard.check", "web_host_guard.check",
                               "catalogs[0].losses"},
    "ui_pages": {"pages.parse", "pages.check_source"},
    "ui_placement_failures": {"integrity.failures", "ui_parity_failures", "placement.baseline_raises"},
    "ui_parity_failures": {"policy.failures"},
}
SYSTEM_CHECKS = {
    "failures": {"snapshot"},
    "snapshot": {"android", "apple_project", "apple_properties", "harmony"},
    "android": {"android_shortcuts"},
    "harmony": {"profile_entries"},
}


def declaration(tree, key):
    values = [node.value for node in tree.body if isinstance(node, ast.Assign)
              and any(isinstance(name, ast.Name) and name.id == key for name in node.targets)]
    return ast.literal_eval(values[0]) if len(values) == 1 else None


def call_losses(tree, checks):
    functions = {node.name: node for node in tree.body if isinstance(node, ast.FunctionDef)}
    for name, required in checks.items():
        calls = {ast.unparse(node.func) for node in ast.walk(functions.get(name, ast.Pass()))
                 if isinstance(node, ast.Call)}
        for missing in sorted(required - calls):
            yield f"{name} must still call {missing}"


# These are the entry points of the trusted runners, independent of checkout paths.
REQUIRED = {
    ".github/workflows/ui-governance.yml": (
        'pull_request:', 'set -euo pipefail', '"$head" != "$PR_HEAD"', 'rev-parse --verify -q HEAD^3',
        'rev-parse --verify HEAD^1', 'rev-parse --verify HEAD^2', '"$base:scripts/ci"', '"$base:scripts/test"',
        '"$base:spec/ui-governance"', 'python3 -I -B "$RUNNER_TEMP/scripts/ci/changed_ratchets.py" --ui-only',
        '--root "$GITHUB_WORKSPACE" --base "$base" --head HEAD',
    ),
    "scripts/hooks/merge-pr.sh": ("scripts/ci/changed_ratchets.py",),
    "scripts/operations/pr_watch_verify.py": ("ci/changed_ratchets.py", "--ui-only"),
    "scripts/operations/pr_watch_review.py": ("spec/ui-governance/page-exemptions.json", "ConversationContent"),
    ".claude/skills/pr-review-merge-loop/SKILL.md": ("spec/ui-governance/page-exemptions.json", "ConversationContent"),
    "scripts/ci/guards.sh": ("ui_placement_ratchet.py", "ui_governance/registry.py"),
    "scripts/ci/ui_governance/web_ast.mjs": ("function analyze(", "function discover("),
    "scripts/ci/ui_placement_ratchet.py": ("from ui_governance.ratchet import", "sys.exit(main())"),
    "scripts/ci/ui_placement_parity.py": ("from ui_governance.parity import", "check_parity("),
}


def failures(path, data, protected):
    text = data.decode()
    if path.endswith(".py"):
        tree = ast.parse(text, path)
        compile(tree, path, "exec")
        if path == "scripts/ci/changed_ratchets.py":
            guards = declaration(tree, "UI_GUARDS")
            if not isinstance(guards, set) or not protected <= guards:
                yield f"{path}: cannot narrow UI_GUARDS"
            for loss in call_losses(tree, CHECKS):
                yield f"{path}: {loss}"
        elif path == "scripts/ci/ui_governance/system_surfaces.py":
            for loss in call_losses(tree, SYSTEM_CHECKS):
                yield f"{path}: {loss}"
        elif path == "scripts/ci/ui_governance/integrity.py":
            for key, rules in (("CHECKS", CHECKS), ("SYSTEM_CHECKS", SYSTEM_CHECKS), ("REQUIRED", REQUIRED)):
                updated = declaration(tree, key)
                if not isinstance(updated, dict) or any(set(items) - set(updated.get(k, ())) for k, items in rules.items()):
                    yield f"{path}: cannot remove {key} entries"
        elif path.endswith("/__init__.py"):
            if any(not isinstance(node, ast.Expr) or not isinstance(node.value, ast.Constant) for node in tree.body):
                yield f"{path}: keep the package initializer inert"
        elif not any(isinstance(node, (ast.ClassDef, ast.FunctionDef, ast.ImportFrom)) for node in tree.body):
            yield f"{path}: missing guard implementation"
    if path not in REQUIRED:
        return
    lines = [line.strip() for line in text.splitlines() if not line.lstrip().startswith("#")]
    for required in REQUIRED[path]:
        if not any(required in line for line in lines):
            yield f"{path}: missing trusted guard step {required}"
