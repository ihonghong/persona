package persona.spacepro

import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.tasks.SessionReviewPresentation
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialLightboxPan
import persona.spacepro.state.SpatialServerEventProjection
import persona.spacepro.state.SpatialTerminalFormatter
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.toDetachedAgentWindowSlice
import persona.spacepro.ui.BoundedMemoryLru
import persona.spacepro.ui.SpatialDiffLineKind
import persona.spacepro.ui.SpatialLinkSanitizer
import persona.spacepro.ui.SpatialMarkdownBlock
import persona.spacepro.ui.SpatialMarkdownParser
import persona.spacepro.ui.SpatialMotion
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.ui.SpatialTaskListItem
import persona.spacepro.ui.SpatialTerminalAnsiTokens
import persona.spacepro.ui.classifySpatialDiffLine
import persona.spacepro.ui.formatSpatialDiffCode
import persona.spacepro.ui.formatSpatialInlineMarkdown
import persona.spacepro.ui.isSpatialReduceMotionEnabled
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import persona.spacepro.voice.VoiceOrbVisuals
import kotlin.random.Random

class SpaceProWave5MarkdownMotionTest {

    // -------------------------------------------------------------------------
    // 1. Wave 3 Review Follow-Up Hardening (PR #33966)
    // -------------------------------------------------------------------------

    @Test
    fun detachedAgentSlicePreservesOccurrenceKeyedInteractionState() {
        val targetKey = SessionKey("m1", "s1")
        val otherKey = SessionKey("m1", "s2")
        val targetInteraction = Interaction(
            id = "int-1",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            createdAt = "2026-12-17T00:00:00Z",
        )
        val otherInteraction = Interaction(
            id = "int-2",
            machineId = "m1",
            sessionId = "s2",
            kind = "permission",
            createdAt = "2026-12-17T00:00:01Z",
        )
        val targetOcc = SessionReviewPresentation.occurrenceKey(targetInteraction)
        val otherOcc = SessionReviewPresentation.occurrenceKey(otherInteraction)

        val state = SpatialUiState(
            sessions = listOf(
                Session(machineId = "m1", sessionId = "s1", title = "Target"),
                Session(machineId = "m1", sessionId = "s2", title = "Other"),
            ),
            pendingInteractions = listOf(targetInteraction, otherInteraction),
            resolvingInteractionIds = setOf(targetOcc, otherOcc),
            interactionAckResetGenerations = mapOf(targetOcc to 2, otherOcc to 5),
        )

        val slice = state.toDetachedAgentWindowSlice(targetKey)
        assertEquals(setOf(targetOcc), slice.resolvingInteractionIds)
        assertEquals(mapOf(targetOcc to 2), slice.interactionAckResetGenerations)
        assertFalse(otherOcc in slice.resolvingInteractionIds)
        assertNull(slice.interactionAckResetGenerations[otherOcc])
        assertEquals(targetKey, slice.targetKey)
        assertNotEquals(otherKey, slice.targetKey)
    }

    @Test
    fun interactionReansweredWritesOccurrenceKeyMatchedByPendingApprovalCards() {
        val interaction = Interaction(
            id = "perm-42",
            machineId = "studio",
            sessionId = "agent-9",
            kind = "permission",
            createdAt = "2026-12-17T01:02:03Z",
        )
        val occKey = SessionReviewPresentation.occurrenceKey(interaction)
        val initial = SpatialUiState(pendingInteractions = listOf(interaction))

        val updated = SpatialServerEventProjection.applyInteractionReanswered(
            state = initial,
            event = InteractionReansweredEvent(id = "perm-42"),
        )
        assertEquals(1, updated.interactionAckResetGenerations[occKey])
        assertNull(updated.interactionAckResetGenerations["perm-42"])

        val updatedAgain = SpatialServerEventProjection.applyInteractionReanswered(
            state = updated,
            event = InteractionReansweredEvent(id = "perm-42"),
        )
        assertEquals(2, updatedAgain.interactionAckResetGenerations[occKey])
    }

    @Test
    fun boundedLruGenerationFencingRejectsInFlightPutsAfterClear() {
        val lru = BoundedMemoryLru<String, String>(maxEntries = 4, maxBytes = 1024L)
        val genBeforeClear = lru.currentGeneration()
        assertTrue(lru.putIfGeneration("hubA#item1", "bitmap-A", 64L, genBeforeClear))
        assertEquals("bitmap-A", lru.get("hubA#item1"))

        // Teardown clears cache and advances generation
        lru.clear()
        val genAfterClear = lru.currentGeneration()
        assertTrue(genAfterClear > genBeforeClear)
        assertEquals(0, lru.size())

        // Stale in-flight decode finishing after teardown MUST NOT repopulate the cache
        assertFalse(lru.putIfGeneration("hubA#item1", "stale-bitmap-A", 64L, genBeforeClear))
        assertNull(lru.get("hubA#item1"))
        assertEquals(0, lru.size())

        // New hub generation inserts cleanly
        assertTrue(lru.putIfGeneration("hubB#item1", "bitmap-B", 64L, genAfterClear))
        assertEquals("bitmap-B", lru.get("hubB#item1"))
    }

    // -------------------------------------------------------------------------
    // 2. Spatial Markdown v2 Block & Inline Features
    // -------------------------------------------------------------------------

    @Test
    fun parsesHeadingsOneThroughSixTildeFencesTasksAndNestedLists() {
        val doc = """
            ##### Heading Five
            ###### Heading Six

            - [x] Ship Wave 5 parser
              - [ ] Verify Light and Dark renders
            - [X] Add Reduce Motion support

            - Parent bullet
              - Nested bullet
                - Deep bullet

            1. First step
              1. Sub-step

            ~~~diff
            diff --git a/App.kt b/App.kt
            @@ -1,2 +1,2 @@
            -oldLine()
            +newLine()
            ~~~
        """.trimIndent()

        val blocks = SpatialMarkdownParser.parse(doc)
        assertEquals(SpatialMarkdownBlock.Heading(5, "Heading Five"), blocks[0])
        assertEquals(SpatialMarkdownBlock.Heading(6, "Heading Six"), blocks[1])

        val tasks = blocks[2] as SpatialMarkdownBlock.TaskList
        assertEquals(
            listOf(
                SpatialTaskListItem(checked = true, text = "Ship Wave 5 parser", indentLevel = 0),
                SpatialTaskListItem(checked = false, text = "Verify Light and Dark renders", indentLevel = 1),
                SpatialTaskListItem(checked = true, text = "Add Reduce Motion support", indentLevel = 0),
            ),
            tasks.items,
        )

        val bullets = blocks[3] as SpatialMarkdownBlock.BulletList
        assertEquals(listOf("Parent bullet", "Nested bullet", "Deep bullet"), bullets.items)
        assertEquals(listOf(0, 1, 2), bullets.indents)

        val ordered = blocks[4] as SpatialMarkdownBlock.OrderedList
        assertEquals(listOf("1." to "First step", "1." to "Sub-step"), ordered.items)
        assertEquals(listOf(0, 1), ordered.indents)

        val code = blocks[5] as SpatialMarkdownBlock.CodeBlock
        assertEquals("diff", code.language)
        assertTrue(code.code.contains("+newLine()"))
        assertTrue(code.code.contains("-oldLine()"))
    }

    @Test
    fun formatsInlineMarkdownV2PreservingSnakeCaseIdentifiersAndEscapes() {
        val palette = SpatialPalettes.Light
        val input = "Keep snake_case_var intact, use ***both***, __strong__, _em_, ~~gone~~, and \\*literal\\*."
        val formatted = formatSpatialInlineMarkdown(
            text = input,
            codeBg = palette.inlineCodeBg,
            codeInk = palette.inlineCodeInk,
            linkInk = palette.accent,
        )
        assertEquals(
            "Keep snake_case_var intact, use both, strong, em, gone, and *literal*.",
            formatted.text,
        )
        assertTrue(
            formatted.spanStyles.any {
                it.item.fontWeight == FontWeight.Bold && it.item.fontStyle == FontStyle.Italic &&
                    formatted.text.substring(it.start, it.end) == "both"
            },
        )
        assertTrue(
            formatted.spanStyles.any {
                it.item.fontWeight == FontWeight.Bold &&
                    formatted.text.substring(it.start, it.end) == "strong"
            },
        )
        assertTrue(
            formatted.spanStyles.any {
                it.item.fontStyle == FontStyle.Italic &&
                    formatted.text.substring(it.start, it.end) == "em"
            },
        )
        assertTrue(
            formatted.spanStyles.any {
                it.item.textDecoration == TextDecoration.LineThrough &&
                    formatted.text.substring(it.start, it.end) == "gone"
            },
        )
        // snake_case_var must NOT receive any italic span
        val snakeStart = formatted.text.indexOf("snake_case_var")
        val snakeEnd = snakeStart + "snake_case_var".length
        assertFalse(
            formatted.spanStyles.any { it.start < snakeEnd && it.end > snakeStart },
        )
    }

    @Test
    fun linkSanitizerExtractsBareHttpsUrlsSkipsInlineCodeAndTrimsPunctuation() {
        val text = "See https://example.com/guide, (https://en.wikipedia.org/wiki/Spatial_(computing)), " +
            "`https://ignored-in-code.example.com`, [Docs](https://example.com/guide), and javascript:alert(1)."
        val links = SpatialLinkSanitizer.extractLinks(text)
        assertEquals(2, links.size)
        assertEquals("https://example.com/guide", links[0].url)
        assertEquals("https://en.wikipedia.org/wiki/Spatial_(computing)", links[1].url)

        val formatted = formatSpatialInlineMarkdown(
            text = "Visit https://example.com/path.",
            codeBg = SpatialPalettes.Dark.inlineCodeBg,
            codeInk = SpatialPalettes.Dark.inlineCodeInk,
            linkInk = SpatialPalettes.Dark.accent,
        )
        assertEquals("Visit https://example.com/path.", formatted.text)
        assertTrue(
            formatted.spanStyles.any {
                it.item.textDecoration == TextDecoration.Underline &&
                    formatted.text.substring(it.start, it.end) == "https://example.com/path"
            },
        )
    }

    @Test
    fun diffLineClassificationAndFormattingApplyCloudCrystalPaletteHues() {
        assertEquals(SpatialDiffLineKind.FileHeader, classifySpatialDiffLine("diff --git a/A.kt b/A.kt"))
        assertEquals(SpatialDiffLineKind.FileHeader, classifySpatialDiffLine("+++ b/A.kt"))
        assertEquals(SpatialDiffLineKind.FileHeader, classifySpatialDiffLine("--- a/A.kt"))
        assertEquals(SpatialDiffLineKind.Hunk, classifySpatialDiffLine("@@ -10,4 +10,5 @@"))
        assertEquals(SpatialDiffLineKind.Added, classifySpatialDiffLine("+val added = true"))
        assertEquals(SpatialDiffLineKind.Removed, classifySpatialDiffLine("-val removed = false"))
        assertEquals(SpatialDiffLineKind.Context, classifySpatialDiffLine(" val unchanged = 1"))

        val diffText = """
            diff --git a/A.kt b/A.kt
            @@ -1,2 +1,2 @@
            -old
            +new
             ctx
        """.trimIndent()
        listOf(SpatialPalettes.Light, SpatialPalettes.Dark).forEach { palette ->
            val annotated = formatSpatialDiffCode(diffText, palette)
            assertEquals(diffText, annotated.text)
            assertTrue(annotated.spanStyles.any { it.item.color == palette.positiveText })
            assertTrue(annotated.spanStyles.any { it.item.color == palette.dangerAccent })
            assertTrue(annotated.spanStyles.any { it.item.color == palette.accent })
        }
    }

    // -------------------------------------------------------------------------
    // 3. Streaming LRU Stability & Fuzz Totality
    // -------------------------------------------------------------------------

    @Test
    fun streamingDeltasNeverEvictFinalizedMessagesFromLruCache() {
        SpatialMarkdownParser.clearCachesForTest()
        val finalizedDocs = (1..20).map { idx -> "## Finalized Report $idx\n- [x] Done item $idx" }
        finalizedDocs.forEach { SpatialMarkdownParser.parseForDisplay(it, streaming = false) }
        assertEquals(20, SpatialMarkdownParser.finalizedCacheSizeForTest())

        // Simulate 400 incremental streaming token updates
        val builder = StringBuilder()
        repeat(400) { step ->
            builder.append("token_$step ")
            val parsed = SpatialMarkdownParser.parseForDisplay(builder.toString(), streaming = true)
            assertTrue(parsed.isNotEmpty())
        }

        // Every finalized doc must still reside in the finalized LRU cache
        assertEquals(20, SpatialMarkdownParser.finalizedCacheSizeForTest())
        finalizedDocs.forEach { doc ->
            assertTrue("Streaming must never evict finalized doc", SpatialMarkdownParser.isFinalizedCachedForTest(doc))
        }
    }

    @Test
    fun markdownV2ParserAndInlineFormatterRemainTotalUnderSeededFuzzing() {
        val rng = Random(20261217L)
        val tokens = listOf(
            "######", "~~~", "```", "- [ ]", "- [x]", "  -", "1.", "~~strike~~",
            "***bi***", "__bold__", "_em_", "snake_case_id", "\\*", "https://example.com/a(b).",
            "`code`", ">", "---", "| a | b |", "\n", " ",
        )
        val palette = SpatialPalettes.Light
        repeat(150) {
            val doc = buildString {
                repeat(rng.nextInt(1, 24)) {
                    append(tokens[rng.nextInt(tokens.size)])
                    append(' ')
                }
            }
            val blocks = SpatialMarkdownParser.parse(doc)
            blocks.forEach { block ->
                if (block is SpatialMarkdownBlock.Heading) assertTrue(block.level in 1..6)
                if (block is SpatialMarkdownBlock.TaskList) assertTrue(block.items.isNotEmpty())
            }
            val inline = formatSpatialInlineMarkdown(doc, palette.inlineCodeBg, palette.inlineCodeInk, palette.accent)
            assertTrue(inline.text.length <= doc.length + 64)
            SpatialLinkSanitizer.extractLinks(doc).forEach { link ->
                assertTrue(link.url.startsWith("http://") || link.url.startsWith("https://"))
            }
        }
    }

    // -------------------------------------------------------------------------
    // 4. System Reduce Motion Contract
    // -------------------------------------------------------------------------

    @Test
    fun reduceMotionDisablesTransitionsAndContinuousOrbTweens() {
        assertTrue(isSpatialReduceMotionEnabled(0f))
        assertTrue(isSpatialReduceMotionEnabled(-0.5f))
        assertFalse(isSpatialReduceMotionEnabled(1f))
        assertFalse(isSpatialReduceMotionEnabled(0.5f))
        assertFalse(isSpatialReduceMotionEnabled(Float.NaN))

        assertEquals(EnterTransition.None, SpatialMotion.ornamentEnter(reduceMotion = true))
        assertEquals(ExitTransition.None, SpatialMotion.ornamentExit(reduceMotion = true))
        assertEquals(EnterTransition.None, SpatialMotion.fadeEnter(reduceMotion = true))
        assertEquals(ExitTransition.None, SpatialMotion.fadeExit(reduceMotion = true))
        assertEquals(EnterTransition.None, SpatialMotion.sidebarEnter(reduceMotion = true))
        assertEquals(ExitTransition.None, SpatialMotion.sidebarExit(reduceMotion = true))
        assertEquals(EnterTransition.None, SpatialMotion.revealEnter(reduceMotion = true))
        assertEquals(ExitTransition.None, SpatialMotion.revealExit(reduceMotion = true))

        assertNotEquals(EnterTransition.None, SpatialMotion.ornamentEnter(reduceMotion = false))
        assertNotEquals(ExitTransition.None, SpatialMotion.ornamentExit(reduceMotion = false))

        val animatedOrb = VoiceOrbVisuals.of(RecognitionState.Listening())
        val reducedOrb = VoiceOrbVisuals.withoutMotion(animatedOrb)
        assertEquals(0f, reducedOrb.spinDegreesPerSecond)
        assertTrue(reducedOrb.tweens.isEmpty())
        assertEquals(animatedOrb.coreColor, reducedOrb.coreColor)
        assertEquals(animatedOrb.shellColor, reducedOrb.shellColor)
    }

    // -------------------------------------------------------------------------
    // 5. Wave 4 Review Follow-Up Hardening (PR #33973)
    // -------------------------------------------------------------------------

    @Test
    fun followBottomUsesActualPixelOverflowForTallLastChunk() {
        // Tall last chunk (bottom at 1900 px in an 800 px viewport) is NOT pinned at bottom.
        assertFalse(
            SpatialFollowBottomPolicy.isNearBottom(
                totalCount = 5,
                lastVisibleIndex = 4,
                lastVisibleBottomPx = 1900,
                viewportEndPx = 800,
            ),
        )
        assertEquals(1100, SpatialFollowBottomPolicy.bottomOverflowPx(1900, 800))

        // Within bottom slop (830 px <= 800 + 48 px) IS pinned at bottom.
        assertTrue(
            SpatialFollowBottomPolicy.isNearBottom(
                totalCount = 5,
                lastVisibleIndex = 4,
                lastVisibleBottomPx = 830,
                viewportEndPx = 800,
            ),
        )
        assertEquals(0, SpatialFollowBottomPolicy.bottomOverflowPx(780, 800))
    }

    @Test
    fun lightboxPanClampsToFittedImageBoundsAndAnsiTokensCentralized() {
        // Wide 2000x500 image in 1000x1000 viewport -> fitted size is 1000x250.
        // At 2x zoom: zoomed height is 500 <= 1000 viewport, so vertical pan MUST clamp strictly to 0!
        // Zoomed width is 2000 > 1000 viewport, so max horizontal pan is (2000 - 1000)/2 = 500.
        val (clampedX, clampedY) = SpatialLightboxPan.clampOffset(
            offsetX = 9999f,
            offsetY = 9999f,
            zoom = 2f,
            viewportWidthPx = 1000f,
            viewportHeightPx = 1000f,
            imageWidthPx = 2000f,
            imageHeightPx = 500f,
        )
        assertEquals(500f, clampedX, 0.01f)
        assertEquals(0f, clampedY, 0.01f)

        // ANSI-16 palettes live in SpatialTerminalAnsiTokens with 16 calibrated entries each
        assertEquals(16, SpatialTerminalAnsiTokens.Dark.size)
        assertEquals(16, SpatialTerminalAnsiTokens.Light.size)
        assertEquals(
            SpatialTerminalAnsiTokens.Dark[2],
            SpatialTerminalFormatter.resolveColorArgb(persona.core.terminal.TermColor.Indexed(2), isDark = true),
        )
        assertEquals(
            SpatialTerminalAnsiTokens.Light[1],
            SpatialTerminalFormatter.resolveColorArgb(persona.core.terminal.TermColor.Indexed(1), isDark = false),
        )
    }
}
