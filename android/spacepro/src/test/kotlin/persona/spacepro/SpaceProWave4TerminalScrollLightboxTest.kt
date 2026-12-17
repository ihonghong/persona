package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TermColor
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialLightboxPan
import persona.spacepro.state.SpatialTerminalFormatter
import kotlin.random.Random

class SpaceProWave4TerminalScrollLightboxTest {

    // -------------------------------------------------------------------------
    // 1. ANSI Color + Scrollback Terminal Projection & Credential Redaction
    // -------------------------------------------------------------------------

    @Test
    fun terminalFormatterPreservesScrollbackCoalescesAnsiSpansAndMarksCursor() {
        val grid = ScrollbackGrid(limit = 100)
        // Initial 8-row herdr frame with ANSI green & bold
        val frame1 = "\u001b[2J" +
            "\u001b[1;1H\u001b[1;32mLINE-1\u001b[0m" +
            (2..8).joinToString("") { "\u001b[$it;1HLINE-$it" }
        grid.apply(full = true, cols = 40, rows = 8, bytes = frame1.toByteArray(), keep = false)
        // Next frame shifts screen up by 2 rows (herdr in-place redraw) so LINE-1 & LINE-2 enter scrollback
        val frame2 = (1..6).joinToString("") { "\u001b[$it;1H\u001b[KLINE-${it + 2}" } +
            "\u001b[7;1H\u001b[K\u001b[31mERR-9\u001b[0m" +
            "\u001b[8;1H\u001b[K\u001b[38;2;12;180;240mRGB-10\u001b[0m"
        grid.apply(full = false, cols = 40, rows = 8, bytes = frame2.toByteArray(), keep = true)

        val snapshot = SpatialTerminalFormatter.projectGrid(grid, isLive = true)
        assertEquals("Scrollback rows must be preserved", 2, snapshot.scrollbackCount)
        assertTrue(snapshot.lines.any { it.contains("LINE-1") })
        assertTrue(snapshot.lines.any { it.contains("ERR-9") })
        assertTrue(snapshot.lines.any { it.contains("RGB-10") })
        assertEquals(snapshot.lines.size, snapshot.styledLines.size)

        val errLine = snapshot.styledLines.first { it.text.contains("ERR-9") }
        assertTrue(
            "Red ANSI span must be preserved on ERR-9",
            errLine.spans.any { it.style.fg == TermColor.Indexed(1) && errLine.text.substring(it.start, it.end) == "ERR-9" },
        )
        val rgbLine = snapshot.styledLines.first { it.text.contains("RGB-10") }
        assertTrue(
            "24-bit RGB span must be preserved on RGB-10",
            rgbLine.spans.any { it.style.fg == TermColor.Rgb(12, 180, 240) },
        )
        assertNotNull("Cursor row must be projected", snapshot.cursorRow)

        // Cap enforcement: maxScrollbackLines strictly bounds retained history
        val capped = SpatialTerminalFormatter.projectGrid(grid, isLive = true, maxScrollbackLines = 1)
        assertEquals(1, capped.scrollbackCount)
    }

    @Test
    fun terminalColorPaletteResolvesAll256IndexedAndRgbAndCopyRedactsCredentials() {
        assertNull(SpatialTerminalFormatter.resolveColorArgb(TermColor.Standard, isDark = true))
        assertNull(SpatialTerminalFormatter.resolveColorArgb(TermColor.Standard, isDark = false))
        for (i in 0..255) {
            val dark = SpatialTerminalFormatter.resolveColorArgb(TermColor.Indexed(i), isDark = true)
            val light = SpatialTerminalFormatter.resolveColorArgb(TermColor.Indexed(i), isDark = false)
            assertNotNull("Dark color missing for ANSI index $i", dark)
            assertNotNull("Light color missing for ANSI index $i", light)
            assertEquals(0xFF000000L, dark!! and 0xFF000000L)
            assertEquals(0xFF000000L, light!! and 0xFF000000L)
        }
        assertEquals(0xFF0A141EL, SpatialTerminalFormatter.resolveColorArgb(TermColor.Rgb(10, 20, 30), isDark = true))

        val grid = ScrollbackGrid()
        val secretLine = "curl https://hub.example.com/screen/m1#token=supersecret123456\r\n"
        grid.apply(full = true, cols = 80, rows = 4, bytes = secretLine.toByteArray(), keep = false)
        val snap = SpatialTerminalFormatter.projectGrid(grid, isLive = true)
        val copied = SpatialTerminalFormatter.copyableText(snap)
        assertFalse("Copied terminal text must never expose hub fragment tokens", copied.contains("supersecret123456"))
    }

    // -------------------------------------------------------------------------
    // 2. Smart Follow-Bottom Scroll State Machine Invariants
    // -------------------------------------------------------------------------

    @Test
    fun followBottomTracksStreamingWhenPinnedAndNeverYanksWhenReadingHistory() {
        val s1 = SessionKey("m1", "chat-1")
        val s2 = SessionKey("m1", "chat-2")

        assertTrue(SpatialFollowBottomPolicy.isNearBottom(totalCount = 0, lastVisibleIndex = null))
        assertTrue(SpatialFollowBottomPolicy.isNearBottom(totalCount = 1, lastVisibleIndex = 0))
        assertTrue(SpatialFollowBottomPolicy.isNearBottom(totalCount = 20, lastVisibleIndex = 19))
        assertTrue(SpatialFollowBottomPolicy.isNearBottom(totalCount = 20, lastVisibleIndex = 18))
        assertFalse(SpatialFollowBottomPolicy.isNearBottom(totalCount = 20, lastVisibleIndex = 15))

        val t0 = ScrollTailFingerprint(s1, itemCount = 5, tailLength = 10, tailId = "m5")
        val tStreaming = ScrollTailFingerprint(s1, itemCount = 5, tailLength = 42, tailId = "m5")
        val tNextMsg = ScrollTailFingerprint(s1, itemCount = 6, tailLength = 8, tailId = "m6")
        val tOtherSession = ScrollTailFingerprint(s2, itemCount = 3, tailLength = 5, tailId = "m3")

        // Initial load always scrolls
        assertTrue(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = false, previous = null, current = t0))
        // Streaming token growth follows when pinned
        assertTrue(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = t0, current = tStreaming))
        // No-op recompose does NOT trigger redundant scroll
        assertFalse(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = tStreaming, current = tStreaming))
        // Reading history (unpinned) MUST NOT yank on streaming OR new messages
        assertFalse(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = false, previous = t0, current = tStreaming))
        assertFalse(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = false, previous = tStreaming, current = tNextMsg))
        // Switching session ALWAYS scrolls to bottom of newly selected chat
        assertTrue(SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = false, previous = tNextMsg, current = tOtherSession))
    }

    // -------------------------------------------------------------------------
    // 3. Lightbox Zoom & Pan Clamping Property Invariants
    // -------------------------------------------------------------------------

    @Test
    fun lightboxPanAlwaysClampsInsideZoomedBoundsAndRecentersAt1x() {
        assertEquals(0f to 0f, SpatialLightboxPan.clampOffset(500f, -300f, zoom = 1f, viewportWidthPx = 800f, viewportHeightPx = 600f))
        assertEquals(0f to 0f, SpatialLightboxPan.clampOffset(Float.NaN, Float.POSITIVE_INFINITY, zoom = 2f, viewportWidthPx = 800f, viewportHeightPx = 600f))
        assertEquals(0f to 0f, SpatialLightboxPan.clampOffset(100f, 100f, zoom = 2f, viewportWidthPx = 0f, viewportHeightPx = 600f))

        val rng = Random(20261217L)
        val w = 1000f
        val h = 600f
        var zoom = SpatialLightboxPan.MIN_ZOOM
        var x = 0f
        var y = 0f
        repeat(200) {
            zoom = when (rng.nextInt(3)) {
                0 -> SpatialLightboxPan.zoomIn(zoom)
                1 -> SpatialLightboxPan.zoomOut(zoom)
                else -> SpatialLightboxPan.MIN_ZOOM
            }
            val (nx, ny) = SpatialLightboxPan.clampOffset(
                offsetX = x + (rng.nextFloat() - 0.5f) * 3000f,
                offsetY = y + (rng.nextFloat() - 0.5f) * 3000f,
                zoom = zoom,
                viewportWidthPx = w,
                viewportHeightPx = h,
            )
            x = nx
            y = ny
            val maxX = ((zoom - 1f) * w) / 2f
            val maxY = ((zoom - 1f) * h) / 2f
            assertTrue("x=$x exceeded [-$maxX, $maxX] at zoom=$zoom", x in -maxX..maxX)
            assertTrue("y=$y exceeded [-$maxY, $maxY] at zoom=$zoom", y in -maxY..maxY)
            if (zoom == SpatialLightboxPan.MIN_ZOOM) {
                assertEquals(0f, x, 0f)
                assertEquals(0f, y, 0f)
            }
        }
    }
}
