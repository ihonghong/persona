package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.api.KnowledgeDetail
import persona.core.contracts.api.KnowledgeDetailResponse
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.SessionGitFile
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialKnowledgeFilesModel
import persona.spacepro.state.SubwindowTab
import persona.spacepro.ui.NativeSpatialWorkbenchDestinations

class SpaceProWave7KnowledgeFilesTest {

    @Test
    fun nativeSpatialWorkbenchesIncludeKnowledgeAndSubwindowIncludesChanges() {
        assertTrue(HubWebDestination.Knowledge in NativeSpatialWorkbenchDestinations)
        assertTrue(SubwindowTab.Changes in SubwindowTab.entries)
    }

    @Test
    fun parseHitTargetHandlesValidAndMalformedKnowledgePaths() {
        assertEquals(
            KnowledgeKind.Projects to "pico-space-pro",
            SpatialKnowledgeFilesModel.parseHitTarget("projects/pico-space-pro/summary.md"),
        )
        assertEquals(
            KnowledgeKind.Recordings to "weekly-sync",
            SpatialKnowledgeFilesModel.parseHitTarget("/recordings/weekly-sync.json"),
        )
        assertEquals(
            KnowledgeKind.Recordings to "weekly-sync.md",
            SpatialKnowledgeFilesModel.parseHitTarget("/recordings/weekly-sync.md"),
        )
        assertNull(SpatialKnowledgeFilesModel.parseHitTarget("projects/../secret/summary.md"))
        assertNull(SpatialKnowledgeFilesModel.parseHitTarget(""))
        assertNull(SpatialKnowledgeFilesModel.parseHitTarget("unknown_kind/item.md"))
        assertNull(SpatialKnowledgeFilesModel.parseHitTarget("projects"))
    }

    @Test
    fun formatKnowledgeCopyTextRedactsCredentialsAndIncludesMinutesAndPoints() {
        val raw = KnowledgeDetailResponse(
            detail = KnowledgeDetail(
                kind = "projects",
                id = "demo",
                path = "projects/demo.md",
                summary = "Pair token https://hub.example.com/?token=secret_tok_1234567890",
            ),
        )
        val copied = SpatialKnowledgeFilesModel.formatKnowledgeCopyText(raw)
        assertFalse("Copy output must redact hub tokens", copied.contains("secret_tok_1234567890"))
        assertTrue(copied.contains("projects/demo"))

        val topicCopied = SpatialKnowledgeFilesModel.formatKnowledgeCopyText(
            SpatialKnowledgeFilesModel.demoDetail(KnowledgeKind.Topics, "cloud-crystal-ergonomics"),
        )
        assertTrue(topicCopied.contains("[practice]"))
        assertTrue(topicCopied.contains("[pitfall]"))
    }

    @Test
    fun sortChangedFilesPrioritizesConflictsAndWrapDiffRedactsAndSafelyFencesBackticks() {
        val files = listOf(
            SessionGitFile(path = "z_deleted.kt", worktree = "D"),
            SessionGitFile(path = "a_untracked.kt", index = "?", worktree = "?"),
            SessionGitFile(path = "b_modified.kt", worktree = "M"),
            SessionGitFile(path = "c_staged.kt", index = "M", worktree = "."),
            SessionGitFile(path = "d_conflict.kt", index = "U", worktree = "U"),
        )
        val sorted = SpatialKnowledgeFilesModel.sortChangedFiles(files)
        assertEquals(
            listOf("d_conflict.kt", "c_staged.kt", "b_modified.kt", "a_untracked.kt", "z_deleted.kt"),
            sorted.map { it.path },
        )

        val trickyDiff = "+val fence = \"```kotlin\"\n+val url = \"https://hub.example.com?token=abc_secret_123456\""
        val wrapped = SpatialKnowledgeFilesModel.wrapDiffAsMarkdownFence(trickyDiff)
        assertTrue("Fence must exceed embedded triple backticks", wrapped.startsWith("````diff\n"))
        assertTrue(wrapped.endsWith("\n````"))
        assertFalse("Diff fence must redact hub tokens", wrapped.contains("abc_secret_123456"))
    }

    @Test
    fun demoKnowledgeAndSessionFilesFixturesCoverAllPrimaryKindsAndSearch() {
        SpatialKnowledgeFilesModel.PrimaryKinds.forEach { kind ->
            val entries = SpatialKnowledgeFilesModel.demoEntries(kind)
            assertTrue("Demo entries must be non-empty for $kind", entries.isNotEmpty())
            val detail = SpatialKnowledgeFilesModel.demoDetail(kind, entries.first().id)
            assertEquals(kind.wire, detail.detail.kind)
        }
        val hits = SpatialKnowledgeFilesModel.demoSearch("Cloud Crystal")
        assertTrue(hits.isNotEmpty())
        assertTrue(SpatialKnowledgeFilesModel.demoSearch("   ").isEmpty())

        val demoFiles = SpatialKnowledgeFilesModel.demoSessionFiles(SessionKey("m1", "agent-1"))
        assertEquals(true, demoFiles.status?.isRepo)
        assertTrue(demoFiles.status?.files.orEmpty().size >= 3)
        assertTrue(demoFiles.commits.isNotEmpty())
        assertTrue(SpatialKnowledgeFilesModel.demoDiffFor("App.kt").diff.contains("diff --git"))
    }
}
