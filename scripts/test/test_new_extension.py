"""Tests for scripts/gen/new_extension.py (#34326 PR 3).

The generator must emit a complete, schema-shaped, zero-`server/internal` extension
skeleton that really compiles and passes the SDK conformance test offline. The Go
build runs only when a Go toolchain is available; the file/JSON/guard checks run
everywhere and need no network.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
GEN = ROOT / "scripts" / "gen" / "new_extension.py"
SDK = ROOT / "sdk" / "go"

spec = importlib.util.spec_from_file_location("new_extension", GEN)
new_extension = importlib.util.module_from_spec(spec)
spec.loader.exec_module(new_extension)

REQUIRED_FILES = [
    "manifest.json",
    "persona-extension.json",
    "go.mod",
    "main.go",
    "main_test.go",
    "README.md",
    ".gitignore",
]
ID = "demo-ext"
NAME = "Demo Ext"
SUMMARY = "A demo extension for tests."


def generate(tmp, *extra, sdk_path=str(SDK)):
    out = Path(tmp) / ID
    return new_extension.generate(
        ID, out, name=NAME, summary=SUMMARY, sdk_path=sdk_path, *extra), out


class ScaffoldFilesTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="new-ext-test-")
        self.addCleanup(self.tmp.cleanup)

    def test_writes_every_expected_file(self):
        _, out = generate(self.tmp.name)
        for name in REQUIRED_FILES:
            self.assertTrue((out / name).is_file(), name)

    def test_manifest_is_valid_json_and_matches_schema_shape(self):
        _, out = generate(self.tmp.name)
        manifest = json.loads((out / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["manifest_version"], 1)
        self.assertEqual(manifest["id"], ID)
        self.assertEqual(manifest["name"], NAME)
        self.assertEqual(manifest["description"], SUMMARY)
        self.assertRegex(manifest["version"], r"^\d+\.\d+\.\d+$")
        self.assertEqual(manifest["engines"]["extension_protocol"], 1)
        command = manifest["runtime"]["command"]
        for platform in ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"):
            self.assertIn(platform, command)
        ui = manifest["contributes"]["ui"]
        self.assertEqual([item["id"] for item in ui], [ID])
        self.assertEqual(ui[0]["placement"], "extension_page")
        # The hub-facing name is the same bytes as the embedded one.
        self.assertEqual((out / "manifest.json").read_bytes(),
                         (out / "persona-extension.json").read_bytes())

    def test_manifest_id_rules_are_enforced(self):
        for bad in ("", "Bad", "has space", "a" * 33, "dot.id"):
            with self.assertRaises(new_extension.Refused):
                new_extension.validate_id(bad)
        for good in ("a", "a1", "cloud-hosts", "voice_x", "123abc", "a" * 32):
            self.assertEqual(new_extension.validate_id(good), good)

    def test_name_is_validated(self):
        with self.assertRaises(new_extension.Refused):
            new_extension.validate_name("")
        with self.assertRaises(new_extension.Refused):
            new_extension.validate_name("x" * 41)
        with self.assertRaises(new_extension.Refused):
            new_extension.validate_name('has "quote')

    def test_generated_go_has_no_server_internal_import(self):
        _, out = generate(self.tmp.name)
        for go_file in out.glob("*.go"):
            text = go_file.read_text(encoding="utf-8")
            self.assertNotIn("nwverse/persona/server/internal", text, go_file.name)
            # Every non-stdlib import must be the public SDK.
            for imported in re.findall(r'"(github\.com/[^"]+)"', text):
                self.assertTrue(imported.startswith("github.com/nwverse/persona/sdk/go"),
                                "%s imports %s" % (go_file.name, imported))

    def test_go_mod_requires_and_replaces_the_local_sdk(self):
        _, out = generate(self.tmp.name)
        go_mod = (out / "go.mod").read_text(encoding="utf-8")
        self.assertIn("module github.com/nwverse/persona-extensions/extensions/%s" % ID, go_mod)
        self.assertIn("require %s v0.0.0" % new_extension.SDK_MODULE, go_mod)
        self.assertIn("replace %s => %s" % (new_extension.SDK_MODULE, SDK), go_mod)

    def test_external_default_replace_is_marketplace_relative(self):
        out = Path(self.tmp.name) / "market" / "extensions" / ID
        new_extension.generate(ID, out, name=NAME)
        go_mod = (out / "go.mod").read_text(encoding="utf-8")
        self.assertIn("=> ../../sdk/go", go_mod)

    def test_bundled_layout_uses_server_module_and_relative_sdk(self):
        root = Path(self.tmp.name) / "repo"
        out = root / "server" / "extensions" / ID
        written = new_extension.generate(ID, out, name=NAME, allow_bundled=True, root=root)
        self.assertTrue(written)
        go_mod = (out / "go.mod").read_text(encoding="utf-8")
        self.assertIn("module github.com/nwverse/persona/server/extensions/%s" % ID, go_mod)
        self.assertIn("=> ../../../sdk/go", go_mod)

    def test_readme_documents_dev_and_marketplace_flow(self):
        _, out = generate(self.tmp.name)
        readme = (out / "README.md").read_text(encoding="utf-8")
        for needle in ("personad extension test", "personad extension dev",
                       "nwverse/persona-extensions", "extensions/%s" % ID,
                       "go test ./...", "capability-map.md"):
            self.assertIn(needle, readme, needle)

    def test_readme_sync_command_is_shell_with_marketplace_root(self):
        _, out = generate(self.tmp.name)
        readme = (out / "README.md").read_text(encoding="utf-8")
        # sync-sdk.sh is a shell script and, from extensions/<id>/, the marketplace
        # root holding sdk/go is ../.. (matching go.mod's ../../sdk/go replace).
        self.assertIn("sh /path/to/persona/scripts/gen/sync-sdk.sh ../.. go", readme)
        self.assertNotIn("python3 /path/to/persona/scripts/gen/sync-sdk.sh", readme)

    def test_readme_sync_command_actually_copies_sdk_to_replace_target(self):
        market = Path(self.tmp.name) / "market"
        out = market / "extensions" / ID
        new_extension.generate(ID, out, name=NAME)  # default marketplace replace
        proc = subprocess.run(
            ["sh", str(ROOT / "scripts" / "gen" / "sync-sdk.sh"), "../..", "go"],
            cwd=out, capture_output=True, text=True, timeout=120)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        # ../.. from the extension directory is the marketplace root; the copied SDK
        # must land exactly where go.mod's ../../sdk/go replace points.
        copied = market / "sdk" / "go" / "go.mod"
        self.assertTrue(copied.is_file(), proc.stdout + proc.stderr)
        self.assertEqual((out / "../../sdk/go/go.mod").resolve(), copied.resolve())

    def test_relative_sdk_path_resolves_against_callers_cwd(self):
        # A relative --sdk-path must resolve against the caller's cwd before it is
        # written to go.mod; Go resolves a relative replace from the module dir.
        out = Path(self.tmp.name) / "rel-sdk"
        proc = subprocess.run(
            [sys.executable, "-I", "-B", str(GEN), ID, "--out", str(out),
             "--name", NAME, "--summary", SUMMARY, "--sdk-path", "sdk/go"],
            capture_output=True, text=True, cwd=str(ROOT), timeout=60)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        go_mod = (out / "go.mod").read_text(encoding="utf-8")
        self.assertIn("replace %s => %s" % (new_extension.SDK_MODULE, SDK), go_mod)
        self.assertNotIn("=> sdk/go", go_mod)

    def test_cli_refuses_bundled_destination_by_default(self):
        target = ROOT / "server" / "extensions" / "zz-new-extension-guard"
        self.assertFalse(target.exists())
        env = dict(os.environ)
        proc = subprocess.run(
            [sys.executable, "-I", "-B", str(GEN), "zz-new-extension-guard",
             "--out", str(target)],
            capture_output=True, text=True, env=env, timeout=60)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("builtin_standard", proc.stderr)
        self.assertIn("nwverse/persona-extensions", proc.stderr)
        self.assertFalse(target.exists(), "the refused run must not create the directory")

    def test_cli_invalid_id_exits_nonzero(self):
        proc = subprocess.run(
            [sys.executable, "-I", "-B", str(GEN), "Bad ID", "--out",
             str(Path(self.tmp.name) / "x")],
            capture_output=True, text=True, timeout=60)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("invalid extension id", proc.stderr)


@unittest.skipUnless(shutil.which("go"), "Go toolchain is required to build the scaffold")
class GeneratedGoBuildTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="new-ext-build-")
        self.addCleanup(self.tmp.cleanup)

    def test_generated_skeleton_compiles_and_passes_conformance_offline(self):
        _, out = generate(self.tmp.name)
        env = dict(os.environ)
        env.update({
            "GOPROXY": "off",          # the SDK is replaced by a local path; no network
            "GOTOOLCHAIN": "local",    # never download another toolchain
            "CGO_ENABLED": "0",
        })
        proc = subprocess.run(
            ["go", "test", "-count=1", "./..."], cwd=out, env=env,
            capture_output=True, text=True, timeout=180)
        self.assertEqual(proc.returncode, 0,
                         "go test failed:\nSTDOUT:\n%s\nSTDERR:\n%s"
                         % (proc.stdout, proc.stderr))
        self.assertIn("ok", proc.stdout + proc.stderr)
        # Also confirm the binary builds for the host and answers the manifest arg.
        binary = out / ("bin-" + ID)
        build = subprocess.run(
            ["go", "build", "-o", str(binary), "."], cwd=out, env=env,
            capture_output=True, text=True, timeout=180)
        self.assertEqual(build.returncode, 0, build.stderr)
        manifest = subprocess.run([str(binary), "manifest"], cwd=out,
                                  capture_output=True, text=True, timeout=30)
        self.assertEqual(manifest.returncode, 0, manifest.stderr)
        self.assertEqual(json.loads(manifest.stdout)["id"], ID)

    def test_relative_sdk_path_generates_a_buildable_module(self):
        # Reproduces the ma-review P2 scenario: --sdk-path is relative to the caller
        # cwd, while Go reads the replace from the generated module directory.
        out = Path(self.tmp.name) / "rel-sdk-build"
        gen = subprocess.run(
            [sys.executable, "-I", "-B", str(GEN), ID, "--out", str(out),
             "--name", NAME, "--summary", SUMMARY, "--sdk-path", "sdk/go"],
            capture_output=True, text=True, cwd=str(ROOT), timeout=60)
        self.assertEqual(gen.returncode, 0, gen.stderr)
        env = dict(os.environ)
        env.update({"GOPROXY": "off", "GOTOOLCHAIN": "local", "CGO_ENABLED": "0"})
        proc = subprocess.run(["go", "test", "-count=1", "./..."], cwd=out, env=env,
                              capture_output=True, text=True, timeout=180)
        self.assertEqual(proc.returncode, 0,
                         "go test failed:\nSTDOUT:\n%s\nSTDERR:\n%s"
                         % (proc.stdout, proc.stderr))


if __name__ == "__main__":
    unittest.main()
