"""Only audited, exact business page paths can opt out of page-local discovery."""
import json
from pathlib import Path
import re
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "ci"))
import changed_ratchets  # noqa: E402
from test_changed_ratchets import CommandCase, ROOT, WEB_TS  # noqa: E402
from ui_governance import pages, slots  # noqa: E402


PAGE = "web/src/modules/voice/AudioPage.tsx"
SOURCE = "export function AudioPage() { return <section /> }"


def record(path=PAGE, **fields):
    return {"client": "web", "path": path, "rationale": "Isolated audio editor body", **fields}


PAGES_ROOT = "web/src/pages/"


def root_record(root=PAGES_ROOT, **fields):
    return {"client": "web", "root": root, "rationale": "Directory of isolated business pages", **fields}


def parse_doc(doc, hosts=()):
    doc = {"pages": [], **doc}
    return pages.parse(json.dumps(doc), set(hosts))


class PageContractTests(unittest.TestCase):
    def test_documented_example_is_a_valid_single_page_record(self):
        guide = (ROOT / "docs/architecture/core-ui-governance.md").read_text(encoding="utf-8")
        example = next(json.loads(block) for block in re.findall(r"```json\n(.*?)\n```", guide, re.S)
                       if '"rationale"' in block)
        self.assertEqual(pages.parse(json.dumps({"pages": [example]}), slots.local().source_paths), {example["path"]})


class PageRootContractTests(unittest.TestCase):
    def test_empty_pages_document_stays_valid_and_is_a_set(self):
        policy = parse_doc({"pages": []})
        self.assertEqual(set(policy), set())
        self.assertEqual(policy.roots, ())
        self.assertFalse(policy.covers("web/src/pages/Body.tsx"))
        # pages remains the required primary array; page_roots is the optional addition.
        with self.assertRaises(ValueError):
            pages.parse(json.dumps({"page_roots": [root_record()]}), set())

    def test_valid_root_covers_files_but_not_sibling_prefixes(self):
        policy = parse_doc({"pages": [], "page_roots": [root_record()]})
        self.assertTrue(policy.covers("web/src/pages/mail/Body.tsx"))
        self.assertFalse(policy.covers("web/src/pages-evil/Body.tsx"))
        self.assertFalse(policy.covers("web/src/views/Other.tsx"))

    def test_exclude_exact_file_and_directory_prefix(self):
        policy = parse_doc({"page_roots": [root_record(exclude=[
            "web/src/pages/Shell.tsx", "web/src/pages/shell/"])]})
        self.assertTrue(policy.covers("web/src/pages/mail/Body.tsx"))
        self.assertFalse(policy.covers("web/src/pages/Shell.tsx"))
        self.assertFalse(policy.covers("web/src/pages/shell/Host.tsx"))
        self.assertFalse(policy.covers("web/src/pages/shell/sub/Deep.tsx"))

    def test_exact_pages_and_roots_union(self):
        policy = parse_doc({"pages": [record()], "page_roots": [root_record()]})
        self.assertIn(PAGE, policy)
        self.assertTrue(policy.covers(PAGE))
        self.assertTrue(policy.covers("web/src/pages/Other.tsx"))

    def test_rejects_invalid_root_shape_and_paths(self):
        bad = [
            root_record(root="web/src/pages"),  # missing trailing slash
            root_record(root="/web/src/pages/"),  # absolute
            root_record(root="web/src/pages/*"),  # wildcard
            root_record(root="web/src/pages/[a]/"),  # wildcard class
            root_record(root="web/src/../pages/"),  # traversal
            root_record(root="web/src//pages/"),  # empty segment
            root_record(root="web/src/./pages/"),  # dot segment
            root_record(client="apple"),  # client does not match first segment
            root_record(client="nope", root="nope/pages/"),  # unknown client
            root_record(rationale="  "),
            root_record(extra=True),  # unknown field
            {"client": "web", "root": PAGES_ROOT},  # missing rationale
        ]
        for row in bad:
            with self.subTest(row=row), self.assertRaises(ValueError):
                parse_doc({"pages": [], "page_roots": [row]})
        with self.assertRaises(ValueError):
            parse_doc({"pages": [], "page_roots": "nope"})
        with self.assertRaises(ValueError):
            parse_doc({"pages": [], "unknown": True})

    def test_rejects_protected_directories(self):
        for root in ("web/src/chat/", "web/src/conversation/", "web/src/messages/",
                     "web/src/Sidebar/", "web/src/navigation/", "web/src/shell/",
                     "web/src/Root/", "android/feature/spacepro/"):
            client = "android" if root.startswith("android/") else "web"
            with self.subTest(root=root), self.assertRaises(ValueError):
                parse_doc({"page_roots": [root_record(root=root, client=client)]})

    def test_protected_descendant_names_are_never_covered(self):
        policy = parse_doc({"page_roots": [root_record()]})
        for path in ("web/src/pages/NavigationBar.tsx", "web/src/pages/NavigationBar/index.tsx",
                     "web/src/pages/index.tsx", "web/src/pages/App.tsx", "web/src/pages/main.tsx",
                     "web/src/pages/RootPage.tsx", "web/src/pages/ConversationBody.tsx",
                     "web/src/pages/MessageComposer.tsx", "web/src/pages/SidebarRail.tsx"):
            with self.subTest(path=path):
                self.assertTrue(pages.protected_source(path))
                self.assertFalse(policy.covers(path))
        for path in ("web/src/pages/BillingPage.tsx", "web/src/pages/reports/ReportsPage.tsx",
                     "web/src/pages/mail/Body.tsx"):
            with self.subTest(path=path):
                self.assertFalse(pages.protected_source(path))
                self.assertTrue(policy.covers(path))

    def test_reject_protected_root_members_requires_an_explicit_exclude(self):
        policy = parse_doc({"page_roots": [root_record()]})
        with self.assertRaises(ValueError) as caught:
            pages.reject_protected_root_members(policy.roots, ["web/src/pages/NavigationBar.tsx"])
        self.assertIn("protected UI source", str(caught.exception))
        # A non-source asset and a test file are not page candidates.
        pages.reject_protected_root_members(policy.roots, ["web/src/pages/index.css",
                                                           "web/src/pages/NavigationBar.test.tsx"])
        # Excluded protected members are carved out and pass.
        excluded = parse_doc({"page_roots": [root_record(exclude=["web/src/pages/NavigationBar.tsx"])]})
        pages.reject_protected_root_members(excluded.roots, ["web/src/pages/NavigationBar.tsx"])

    def test_rejects_duplicate_and_overlapping_roots(self):
        with self.assertRaises(ValueError):
            parse_doc({"page_roots": [root_record(), root_record()]})
        with self.assertRaises(ValueError):
            parse_doc({"page_roots": [root_record(), root_record(root="web/src/pages/mail/")]})
        with self.assertRaises(ValueError):
            parse_doc({"page_roots": [root_record(root="web/src/pages/mail/"), root_record(root="web/src/pages/")]})

    def test_rejects_excludes_outside_root_duplicates_and_bad_paths(self):
        for exclude in (["web/src/other/Shell.tsx"], ["../pages/Shell.tsx"], ["web/src/pages/*"],
                        ["web/src/pages/Shell.tsx", "web/src/pages/Shell.tsx"],
                        ["web/src/pages/shell", "web/src/pages/shell/"]):
            with self.subTest(exclude=exclude), self.assertRaises(ValueError):
                parse_doc({"page_roots": [root_record(exclude=exclude)]})

    def test_registered_host_under_root_must_be_excluded(self):
        host = "web/src/pages/ShellHost.tsx"
        with self.assertRaises(ValueError) as caught:
            parse_doc({"page_roots": [root_record()]}, hosts={host})
        self.assertIn("registered host", str(caught.exception))
        # An exact exclude and a directory exclude both satisfy the host rule.
        for exclude in ([host], ["web/src/pages/"]):
            policy = parse_doc({"page_roots": [root_record(exclude=exclude)]}, hosts={host})
            self.assertFalse(policy.covers(host))

    def test_real_slot_hosts_are_reserved_from_any_root_that_contains_them(self):
        hosts = slots.local().source_paths
        # A broad web root inevitably contains a registered host; the validator must name it.
        with self.assertRaises(ValueError):
            parse_doc({"page_roots": [root_record(root="web/src/")]}, hosts)


class PageTests(CommandCase):
    def ui(self):
        return self.run_main("--head", "change", "--ui-only")

    def ui_pages(self):
        """Run the trusted intersection logic directly, without the Web TypeScript analyzer."""
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        failures = []
        exempt = changed_ratchets.ui_pages(change, inputs, catalogs, failures)
        return failures, exempt

    def register(self, *rows):
        self.write(pages.PATH, json.dumps({"pages": rows}))

    def register_roots(self, *roots, pages_rows=()):
        self.write(pages.PATH, json.dumps({"pages": list(pages_rows), "page_roots": list(roots)}))

    def seed(self, path=PAGE, source=SOURCE, *, audited=False):
        def install():
            self.write(path, source)
            if audited:
                self.register(record(path))
        self.on_main(install)
        self.git("merge", "-q", "main")

    def test_valid_registration_reads_the_parent_and_the_sparse_merge(self):
        self.seed()
        self.register(record())
        self.commit("Audit a standalone page")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/ci/")
        self.assertFalse((self.repo / PAGE).exists())
        self.assertEqual(self.ui()[0], 0)
        self.on_main(lambda: self.git("rm", "--sparse", PAGE))
        self.assertIn(PAGE, self.ui()[2])

    def test_manifest_cannot_be_removed_or_redirected(self):
        manifest = self.repo / pages.PATH
        manifest.unlink()
        self.commit("Remove the page policy")
        self.assertIn(pages.PATH, self.ui()[2])
        manifest.symlink_to("slots.json")
        self.commit("Redirect the page policy")
        self.assertIn(pages.PATH, self.ui()[2])

    def test_rejects_bad_structure_and_nonspecific_paths(self):
        self.seed()
        for rows in ([record(), record()], [record(client="apple")], [record(rationale="  ")],
                     [record(children=True)], [record(path="")], [record(path=None)]):
            self.register(*rows)
            self.commit("Submit an invalid audit")
            self.assertIn(pages.PATH, self.ui()[2])
        for text in ("", "{}", '{"pages":[],"pages":[]}', '{"pages":{}}'):
            self.write(pages.PATH, text)
            self.commit("Break the page contract")
            self.assertIn(pages.PATH, self.ui()[2])
        for path in ("modules/*", "web/src/*Page.tsx", "web/src/settings/**", "web/src/?.tsx", "web/src/[A].tsx",
                     "web/src/../views/Page.tsx", "web/src//Demo.tsx", "web/src/./Demo.tsx", "web/src/test/Demo.tsx",
                     "web/src/__tests__/Demo.tsx", "web/src/Demo.spec.tsx", "docs/Demo.tsx", "web/src/lib/tools.ts"):
            with self.subTest(path=path):
                self.register(record(path))
                self.commit("Attempt a nonproduction path or pattern")
                self.assertIn("invalid page", self.ui()[2])

    def test_never_exempts_conversation_navigation_or_registered_sources(self):
        for path in ("web/src/views/ConversationContent.tsx", "web/src/views/chat/Tools.tsx",
                     "web/src/views/ChatView.tsx", "web/src/messages/Body.tsx", "web/src/MessageStream.tsx",
                     "web/src/ThreadTimeline.tsx", "web/src/NavigationBar.tsx", "web/src/RootShell.tsx",
                     "web/src/App.tsx", "web/src/Sidebar.tsx", "web/src/views/AgentsPage.tsx",
                     "web/src/modules/health/Health.tsx"):
            with self.subTest(path=path):
                self.register(record(path))
                self.commit("Attempt to exclude a shared surface")
                self.assertIn("protected", self.ui()[2])

    def test_all_registered_paths_are_reserved_even_without_a_shell_name(self):
        hosts = slots.local().source_paths
        for path in sorted(hosts):
            with self.subTest(path=path), self.assertRaises(ValueError):
                pages.parse(json.dumps({"pages": [record(path, client=path.split("/")[0])]}), hosts)

    def test_native_exemption_does_not_reach_a_settings_sibling(self):
        path = "apple/Persona/Views/Settings/AudioEditor.swift"
        sibling = "apple/Persona/Views/Settings/Controls.swift"
        self.on_main(lambda: (self.write(path, "struct Editor {}"), self.register(record(path, client="apple"))))
        self.git("merge", "-q", "main")
        for file in (path, sibling):
            self.write(file, 'struct Editor { var body: some View { Button(action: trim) {} } }')
        self.commit("Change an audited editor and another settings view")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn(sibling, error)
        self.assertNotIn(path, error)

    def test_new_slot_cannot_overlap_an_existing_audit(self):
        self.seed(audited=True)
        data = json.loads((ROOT / slots.PATH).read_bytes())
        data["slots"].append(dict(client="web", surface="tools", adapter="react",
                                  binding={PAGE: {"containers": ["AudioPage"]}}))
        self.write(slots.PATH, json.dumps(data))
        self.commit("Make the audited path a host")
        self.assertIn("protected", self.ui()[2])

    def test_empty_deleted_repurposed_and_symlinked_pages_fail_closed(self):
        self.seed(audited=True)
        for content in ("  \n", "// retired", "export function ConversationContent() { return <section /> }", None, "link"):
            with self.subTest(content=content):
                if content == "link":
                    (self.repo / PAGE).symlink_to("Elsewhere.tsx")
                elif content is None:
                    (self.repo / PAGE).unlink()
                else:
                    self.write(PAGE, content)
                self.commit("Invalidate the audited page")
                self.assertIn(PAGE, self.ui()[2])

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_audited_body_only_does_not_cover_children_siblings_or_launchers(self):
        self.seed(audited=True)
        self.write(PAGE, SOURCE.replace("<section />", "<button onClick={trim} />"))
        self.commit("Edit the approved body")
        self.assertEqual(self.ui()[0], 0)
        for path in ("web/src/modules/voice/AudioPage/Child.tsx", "web/src/modules/voice/OtherPage.tsx"):
            self.write(path, "export const Extra = () => <button onClick={publish} />")
        launcher = "web/src/views/Launcher.tsx"
        self.write(launcher, 'import {AudioPage} from "../modules/voice/AudioPage"; const Tools = () => <AudioPage />')
        self.commit("Add new controls outside the approved page")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        for name in ("Child.tsx", "OtherPage.tsx", launcher):
            self.assertIn(name, error)
        self.assertNotIn("trim", error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_a_candidate_cannot_grant_itself_an_exemption(self):
        self.seed()
        self.register(record())
        self.write(PAGE, SOURCE.replace("<section />", "<button onClick={publish} />"))
        self.commit("Try to add and exempt an action together")
        code, _, error = self.ui()
        self.assertEqual(code, 1, error)
        self.assertIn("publish", error)
        self.assertIn(pages.PATH, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_removing_an_audit_restores_coverage_immediately(self):
        self.seed(audited=True)
        self.register()
        self.write(PAGE, SOURCE.replace("<section />", "<button onClick={publish} />"))
        self.commit("Remove the audit and add an action")
        self.assertIn("publish", self.ui()[2])

    ROOT_PAGE = "web/src/pages/BillingPage.tsx"
    ROOT_SOURCE = "export function BillingPage() { return <section>billing</section> }"

    def test_new_page_root_cannot_self_exempt_touched_files(self):
        self.seed(path=self.ROOT_PAGE, source=self.ROOT_SOURCE)
        self.register_roots(root_record())
        self.write(self.ROOT_PAGE, self.ROOT_SOURCE.replace("billing", "billing edited"))
        self.commit("Add a directory root and edit its page together")
        failures, exempt = self.ui_pages()
        self.assertTrue(any(f"audit {self.ROOT_PAGE} separately from source changes" in f
                            for f in failures), failures)
        self.assertNotIn(self.ROOT_PAGE, exempt)

    def test_broadening_a_root_by_removing_exclude_cannot_self_exempt(self):
        special = "web/src/pages/Special.tsx"
        root_with_exclude = root_record(exclude=["web/src/pages/Special.tsx"])
        root_broadened = root_record()
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.write(special, "export function Special() { return <section>special</section> }"),
            self.register_roots(root_with_exclude)))
        self.git("merge", "-q", "main")
        self.register_roots(root_broadened)
        self.write(special, "export function Special() { return <section>special edited</section> }")
        self.commit("Drop the exclude and edit the formerly excluded page")
        failures, exempt = self.ui_pages()
        self.assertTrue(any(f"audit {special} separately from source changes" in f for f in failures), failures)
        self.assertNotIn(special, exempt)

    def test_trusted_root_on_the_parent_intersection_covers_the_page(self):
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.write(self.ROOT_PAGE, self.ROOT_SOURCE.replace("billing", "billing edited"))
        self.commit("Edit a page under an already trusted root")
        failures, exempt = self.ui_pages()
        self.assertEqual(failures, [])
        self.assertIn(self.ROOT_PAGE, exempt)

    def test_trusted_root_allows_a_brand_new_independent_page(self):
        # The directory declaration is already trusted; a freshly added business page needs no
        # second manifest PR. It still passes the source symbol check below.
        self.on_main(lambda: self.register_roots(root_record()))
        self.git("merge", "-q", "main")
        new_page = "web/src/pages/ReportsPage.tsx"
        self.write(new_page, "export function ReportsPage() { return <section>reports</section> }")
        self.commit("Add a new business page under the trusted root")
        failures, exempt = self.ui_pages()
        self.assertEqual(failures, [])
        self.assertIn(new_page, exempt)

    def test_move_into_trusted_root_from_outside_is_blocked(self):
        old_path = "web/src/views/LegacyManaged.tsx"
        new_path = "web/src/pages/MovedLegacy.tsx"
        self.on_main(lambda: (
            self.write(old_path, "export function LegacyManaged() { return <section>legacy</section> }"),
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.git("mv", old_path, new_path)
        self.commit("Move an existing managed view into the page root")
        failures, exempt = self.ui_pages()
        self.assertTrue(any(old_path in f and new_path in f and "moved into trusted page_root" in f
                           for f in failures), failures)
        self.assertNotIn(new_path, exempt)

    def test_move_between_files_inside_a_trusted_root_is_allowed(self):
        old_path = "web/src/pages/OldReport.tsx"
        new_path = "web/src/pages/NewReport.tsx"
        self.on_main(lambda: (
            self.write(old_path, "export function OldReport() { return <section>old</section> }"),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.git("mv", old_path, new_path)
        self.commit("Rename a page inside the trusted root")
        failures, exempt = self.ui_pages()
        self.assertFalse([f for f in failures if "moved into trusted page_root" in f], failures)
        self.assertIn(new_path, exempt)

    def test_main_side_deletion_of_a_root_file_does_not_fail_an_unrelated_pr(self):
        vanished = "web/src/pages/VanishedPage.tsx"
        # Main first carries the trusted root and the page, then deletes the page while the PR
        # branch is still at the earlier commit and never touches the file.
        self.on_main(lambda: (
            self.write(vanished, "export function VanishedPage() { return <section>gone</section> }"),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        # Main advances with the deletion while the PR branch stays at the pre-deletion commit.
        self.on_main(lambda: self.git("rm", "--", vanished))
        failures, exempt = self.ui_pages()
        self.assertEqual(failures, [])
        self.assertNotIn(vanished, exempt)

    def test_unrelated_pr_never_reads_trusted_root_blobs(self):
        # The emergency #34281 regression: with a root already trusted in the base and many files,
        # an unrelated PR must decide survival tree-level and never cat-file the trusted blobs.
        root_files = {
            "web/src/pages/ReportsPage.tsx": "export function ReportsPage() { return <section>reports</section> }",
            "web/src/pages/mail/InboxPage.tsx": "export function InboxPage() { return <section>inbox</section> }",
            self.ROOT_PAGE: self.ROOT_SOURCE,
        }

        def seed():
            for path, source in root_files.items():
                self.write(path, source)
            self.register_roots(root_record())

        self.on_main(seed)
        self.git("merge", "-q", "main")
        unrelated = "web/src/lib/unrelated-helper.ts"
        self.write(unrelated, "export const unrelatedHelper = 1;")
        self.commit("Touch an unrelated helper")

        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        requested, cat_oids = [], []
        real_blobs, real_cat = change.repo.blobs, change.repo._cat

        def recording_blobs(rev, paths):
            requested.extend(paths)
            return real_blobs(rev, paths)

        def recording_cat(oids):
            cat_oids.extend(oids)
            return real_cat(oids)

        failures = []
        with mock.patch.object(change.repo, "blobs", side_effect=recording_blobs), \
                mock.patch.object(change.repo, "_cat", side_effect=recording_cat):
            exempt = changed_ratchets.ui_pages(change, inputs, catalogs, failures)

        self.assertEqual(failures, [])
        for path in root_files:
            self.assertIn(path, exempt)
        read_paths = set(requested)
        self.assertFalse(set(root_files) & read_paths,
                         f"trusted root files were passed to blobs(): {sorted(set(root_files) & read_paths)}")
        root_oids = set()
        for rev in (change.base, change.head):
            root_oids.update(entry[1] for entry in change.repo.tree_states(rev, root_files).values())
        self.assertFalse(root_oids & set(cat_oids), "git cat-file fetched a trusted root blob")

    def test_touched_trusted_root_file_still_runs_shared_symbol_check(self):
        bad = "web/src/pages/BillingBody.tsx"
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.write(bad, "export function ConversationContent() { return <section /> }"),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.write(bad, "export function ConversationContent() { return <section>x</section> }")
        self.commit("Edit a trusted root page that is actually a shared body")
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        with self.assertRaises(ValueError) as caught:
            changed_ratchets.ui_pages(change, inputs, catalogs, [])
        self.assertIn("protected UI content", str(caught.exception))
        self.assertIn(bad, str(caught.exception))

    def test_new_root_audits_preexisting_newly_covered_clean_file(self):
        covered = "web/src/pages/PreExistingPage.tsx"
        self.on_main(lambda: self.write(
            covered, "export function PreExistingPage() { return <section>old</section> }"))
        self.git("merge", "-q", "main")
        self.register_roots(root_record())
        self.commit("Add a root over an already existing page")
        failures, exempt = self.ui_pages()
        self.assertEqual(failures, [])
        # Newly covered in this PR is content-audited but not yet in the trusted intersection.
        self.assertNotIn(covered, exempt)

    def test_new_root_audits_preexisting_newly_covered_shared_symbol(self):
        covered = "web/src/pages/PreExistingBody.tsx"
        self.on_main(lambda: self.write(
            covered, "export function ConversationContent() { return <section /> }"))
        self.git("merge", "-q", "main")
        self.register_roots(root_record())
        self.commit("Add a root over an already existing shared body")
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        with self.assertRaises(ValueError) as caught:
            changed_ratchets.ui_pages(change, inputs, catalogs, [])
        self.assertIn("protected UI content", str(caught.exception))
        self.assertIn(covered, str(caught.exception))

    def test_broadening_root_exclude_audits_newly_covered_untouched_file(self):
        special = "web/src/pages/Special.tsx"
        root_with_exclude = root_record(exclude=["web/src/pages/Special.tsx"])
        root_broadened = root_record()
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.write(special, "export function ConversationContent() { return <section>special</section> }"),
            self.register_roots(root_with_exclude)))
        self.git("merge", "-q", "main")
        # The PR only drops the exclude; Special.tsx itself is untouched and must still be audited.
        self.register_roots(root_broadened)
        self.commit("Drop the exclude without touching the page")
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        with self.assertRaises(ValueError) as caught:
            changed_ratchets.ui_pages(change, inputs, catalogs, [])
        self.assertIn("protected UI content", str(caught.exception))
        self.assertIn(special, str(caught.exception))

    def test_main_side_deleted_exact_page_still_reports_missing_without_blob_read(self):
        # An exact pages record is a hard existence assertion even when the source disappears on
        # main while the PR never touches it: tree-level loss must still produce the missing error.
        self.on_main(lambda: (self.write(PAGE, SOURCE), self.register(record(PAGE))))
        self.git("merge", "-q", "main")
        self.on_main(lambda: self.git("rm", "--", PAGE))
        change = changed_ratchets.Change(changed_ratchets.Repository(self.repo), "main", "change")
        inputs = change.repo.blobs(change.base, [slots.PATH, pages.PATH])
        catalogs = [slots.Catalog(inputs[slots.PATH])]
        cat_oids = []
        real_cat = change.repo._cat

        def recording_cat(oids):
            cat_oids.extend(oids)
            return real_cat(oids)

        with mock.patch.object(change.repo, "_cat", side_effect=recording_cat):
            with self.assertRaises(ValueError) as caught:
                changed_ratchets.ui_pages(change, inputs, catalogs, [])
        self.assertIn("missing or empty page", str(caught.exception))
        self.assertIn(PAGE, str(caught.exception))
        head_oid = change.repo.tree_states(change.head, [PAGE])[PAGE][1]
        self.assertNotIn(head_oid, cat_oids)

    def test_invalid_page_root_fails_closed(self):
        self.register_roots(root_record(root="web/src/chat/"))
        self.commit("Add a protected directory root")
        code, _, error = self.ui()
        self.assertEqual(code, 2, error)
        self.assertIn("protected", error)
        self.assertIn(pages.PATH, error)

    def test_protected_named_file_under_root_must_be_excluded(self):
        navbar = "web/src/pages/NavigationBar.tsx"
        index = "web/src/pages/index.tsx"
        self.write(navbar, "export const NavigationBar = () => null")
        self.write(index, "export default function Index() { return null }")
        self.register_roots(root_record())
        self.commit("Add a root containing protected shell files")
        code, _, error = self.ui()
        self.assertEqual(code, 2, error)
        self.assertIn("protected UI source", error)
        self.assertIn(navbar, error)
        # Explicitly excluding the protected shell/entry files makes the root valid again.
        self.register_roots(root_record(exclude=[navbar, index]))
        self.commit("Exclude the protected shell files")
        failures, exempt = self.ui_pages()
        self.assertEqual(failures, [])
        self.assertNotIn(navbar, exempt)
        self.assertNotIn(index, exempt)

    def test_root_matched_file_still_runs_shared_symbol_check(self):
        bad = "web/src/pages/BillingBody.tsx"
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.write(bad, "export function ConversationContent() { return <section /> }"),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.write(bad, "export function ConversationContent() { return <section>x</section> }")
        self.commit("Edit a root page that is actually a shared body")
        code, _, error = self.ui()
        self.assertEqual(code, 2, error)
        self.assertIn("protected UI content", error)
        self.assertIn(bad, error)

    @unittest.skipUnless(WEB_TS.is_file(), "requires the trusted Web TypeScript install")
    def test_trusted_root_on_the_parent_covers_a_later_page_edit(self):
        self.on_main(lambda: (
            self.write(self.ROOT_PAGE, self.ROOT_SOURCE),
            self.register_roots(root_record())))
        self.git("merge", "-q", "main")
        self.write(self.ROOT_PAGE, "export function BillingPage() { return <button onClick={trim} /> }")
        self.commit("Edit a page under an already trusted root")
        self.assertEqual(self.ui()[0], 0)

