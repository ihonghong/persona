package persona.platform.phonetools.control

import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.SurfaceTexture
import android.os.Build
import android.view.Display
import android.view.KeyEvent
import android.view.Surface
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.platform.phonetools.control.shell.CreatedDisplayHandle
import persona.platform.phonetools.control.shell.DisplayAwake
import persona.platform.phonetools.control.shell.DisplayFrameGeometry
import persona.platform.phonetools.control.shell.PhoneControlShellService
import persona.platform.phonetools.control.shell.ShellDisplayBackend
import persona.platform.phonetools.control.shell.uprightDisplayFrame

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PhoneControlShellServiceDisplayTest {

    private class FakeShellDisplayBackend : ShellDisplayBackend {
        var nextDisplayId = 10
        var failTrustedWithSecurityException = false
        var mainScreenPackages = mutableSetOf<String>()
        var startAppResult = PhoneControlShellService.START_OK
        val createdDisplays = mutableListOf<Triple<String, Pair<Int, Int>, Int>>()
        val createdFlags = mutableListOf<Int>()
        val releasedDisplayIds = mutableListOf<Int>()
        val stoppedKeepAwakeIds = mutableListOf<Int>()
        var stopAllKeepAwakeCalls = 0
        val launchedApps = mutableListOf<Pair<Int, String>>()
        val injectedTaps = mutableListOf<Triple<Int, Int, Int>>()
        val injectedStrokes = mutableListOf<Int>()
        val injectedKeys = mutableListOf<Pair<Int, Int>>()
        val injectedTexts = mutableListOf<Pair<Int, String>>()
        val movedTaskIds = mutableListOf<Int>()
        var moveTaskResult = true
        val topPackages = mutableMapOf<Int, String>()
        val topTaskIds = mutableMapOf<Int, Int>()

        override fun createVirtualDisplay(
            label: String,
            width: Int,
            height: Int,
            dpi: Int,
            surface: Surface,
            flags: Int,
        ): CreatedDisplayHandle {
            if (failTrustedWithSecurityException && (flags and PhoneControlShellService.FLAG_TRUSTED) != 0) {
                throw SecurityException("trusted display denied")
            }
            val id = nextDisplayId++
            createdDisplays += Triple(label, width to height, dpi)
            createdFlags += flags
            return CreatedDisplayHandle(displayId = id, release = { releasedDisplayIds += id })
        }

        override fun configureDisplay(displayId: Int, flags: Int) = Unit

        override fun stopKeepAwake(displayId: Int) {
            stoppedKeepAwakeIds += displayId
        }

        override fun stopAllKeepAwake() {
            stopAllKeepAwakeCalls++
        }

        override fun isInUseOnMainScreen(packageName: String): Boolean = packageName in mainScreenPackages

        override fun startAppOnDisplay(displayId: Int, packageName: String): Int {
            launchedApps += displayId to packageName
            if (startAppResult == PhoneControlShellService.START_OK) {
                topPackages[displayId] = packageName
                topTaskIds[displayId] = 100 + displayId
            }
            return startAppResult
        }

        override fun topTaskId(displayId: Int): Int = topTaskIds[displayId] ?: -1

        override fun topTaskPackage(displayId: Int): String? = topPackages[displayId]

        override fun injectTap(displayId: Int, x: Int, y: Int): Boolean {
            injectedTaps += Triple(displayId, x, y)
            return true
        }

        override fun injectStroke(displayId: Int, xs: IntArray, ys: IntArray, times: LongArray): Boolean {
            injectedStrokes += displayId
            return true
        }

        override fun injectKey(displayId: Int, keyCode: Int): Boolean {
            injectedKeys += displayId to keyCode
            return true
        }

        override fun injectText(displayId: Int, text: String): Boolean {
            injectedTexts += displayId to text
            return true
        }

        override fun moveTaskToDefaultDisplay(taskId: Int): Boolean {
            movedTaskIds += taskId
            return moveTaskResult
        }
    }

    private fun testSurface(): Surface = Surface(SurfaceTexture(0))

    @Test
    fun capabilitiesAdvertiseVirtualDisplayAndInputAlongsideShellChannel() {
        val service = PhoneControlShellService(
            allowedUid = 10444,
            callingUidProvider = { 10444 },
            myUidProvider = { 2000 },
            myPidProvider = { 5555 },
            backendFactory = { FakeShellDisplayBackend() },
            onDestroyProcess = {},
        )
        val caps = PhoneControlShellService.parseCapabilities(service.capabilities())
        assertTrue(PhoneControlShellService.CAPABILITY_SHELL_CHANNEL in caps)
        assertTrue(PhoneControlShellService.CAPABILITY_VIRTUAL_DISPLAY in caps)
        assertTrue(PhoneControlShellService.CAPABILITY_DISPLAY_INPUT in caps)
        assertTrue(PhoneControlShellService.CAPABILITY_TASK_HANDOFF in caps)
        assertTrue("uid_2000" in caps)
    }

    @Test
    fun moveTaskToDefaultDisplayEnforcesOwnershipAndMovesOwnedTopTask() {
        val backend = FakeShellDisplayBackend()
        val service = PhoneControlShellService(
            allowedUid = 10444,
            callingUidProvider = { 10444 },
            myUidProvider = { 2000 },
            myPidProvider = { 5555 },
            sdkIntProvider = { Build.VERSION_CODES.UPSIDE_DOWN_CAKE },
            backendFactory = { backend },
            onDestroyProcess = {},
        )

        assertFalse(service.moveTaskToDefaultDisplay(Display.DEFAULT_DISPLAY))
        assertFalse(service.moveTaskToDefaultDisplay(999))
        assertTrue(backend.movedTaskIds.isEmpty())

        val displayId = service.createDisplay(testSurface(), 1080, 2340, 420, "handoff-test")
        assertFalse(service.moveTaskToDefaultDisplay(displayId))
        assertTrue(backend.movedTaskIds.isEmpty())

        assertEquals(PhoneControlShellService.START_OK, service.startApp(displayId, "com.example.shop"))
        assertTrue(service.moveTaskToDefaultDisplay(displayId))
        assertEquals(listOf(100 + displayId), backend.movedTaskIds)

        service.releaseDisplay(displayId)
        assertFalse(service.moveTaskToDefaultDisplay(displayId))
    }

    @Test
    fun createDisplayClampsGeometryAssignsUniqueLabelsAndRetriesWithoutTrustedFlags() {
        val backend = FakeShellDisplayBackend().apply {
            failTrustedWithSecurityException = true
        }
        val service = PhoneControlShellService(
            allowedUid = 10444,
            callingUidProvider = { 10444 },
            myUidProvider = { 2000 },
            myPidProvider = { 5555 },
            sdkIntProvider = { Build.VERSION_CODES.UPSIDE_DOWN_CAKE },
            backendFactory = { backend },
            onDestroyProcess = {},
        )
        val s1 = testSurface()
        val s2 = testSurface()
        try {
            assertEquals(-1, service.createDisplay(null, 1080, 2400, 420, "bad"))
            assertEquals(-1, service.createDisplay(s1, 0, 2400, 420, "bad"))

            val id1 = service.createDisplay(s1, 100, 9999, 50, "persona-vd")
            val id2 = service.createDisplay(s2, 1080, 2400, 420, "persona-vd")
            assertEquals(10, id1)
            assertEquals(11, id2)
            assertEquals(2, service.ownedDisplayCount())

            // Clamped dimensions & DPI on first display.
            assertEquals(
                PhoneControlShellService.MIN_DISPLAY_EDGE to PhoneControlShellService.MAX_DISPLAY_HEIGHT,
                backend.createdDisplays[0].second,
            )
            assertEquals(PhoneControlShellService.MIN_DISPLAY_DPI, backend.createdDisplays[0].third)
            // Retried without FLAG_TRUSTED after SecurityException.
            assertEquals(0, backend.createdFlags[0] and PhoneControlShellService.FLAG_TRUSTED)
            // Unique labels when caller repeats the same name.
            assertTrue(backend.createdDisplays[0].first != backend.createdDisplays[1].first)

            service.releaseDisplay(id1)
            assertEquals(listOf(id1), backend.releasedDisplayIds)
            assertEquals(listOf(id1), backend.stoppedKeepAwakeIds)
            assertEquals(1, service.ownedDisplayCount())

            service.releaseAll()
            assertEquals(0, service.ownedDisplayCount())
            assertEquals(listOf(id1, id2), backend.releasedDisplayIds)
            assertEquals(1, backend.stopAllKeepAwakeCalls)
            // Idempotent repeat releaseAll does not double-release.
            service.releaseAll()
            assertEquals(listOf(id1, id2), backend.releasedDisplayIds)
        } finally {
            s1.release()
            s2.release()
        }
    }

    @Test
    fun inputAndLaunchStrictlyEnforceDisplayOwnershipAndValidation() {
        val backend = FakeShellDisplayBackend()
        val service = PhoneControlShellService(
            allowedUid = 10444,
            callingUidProvider = { 10444 },
            myUidProvider = { 2000 },
            myPidProvider = { 5555 },
            backendFactory = { backend },
            onDestroyProcess = {},
        )
        val surface = testSurface()
        try {
            val vdId = service.createDisplay(surface, 1080, 2400, 420, "persona-vd-1")

            // Reject DEFAULT_DISPLAY and foreign display IDs for launch and input.
            assertEquals(PhoneControlShellService.START_ERROR, service.startApp(Display.DEFAULT_DISPLAY, "com.example.app"))
            assertEquals(PhoneControlShellService.START_ERROR, service.startApp(999, "com.example.app"))
            assertFalse(service.injectTap(Display.DEFAULT_DISPLAY, 100, 100))
            assertFalse(service.injectTap(999, 100, 100))
            assertFalse(service.injectKey(Display.DEFAULT_DISPLAY, KeyEvent.KEYCODE_BACK))
            // The ledger-gated safe_paste route may inject PASTE on the foreground display.
            assertTrue(service.injectKey(Display.DEFAULT_DISPLAY, KeyEvent.KEYCODE_PASTE))
            assertEquals(1, backend.injectedKeys.count { it.first == Display.DEFAULT_DISPLAY && it.second == KeyEvent.KEYCODE_PASTE })
            assertFalse(service.injectText(Display.DEFAULT_DISPLAY, "hello"))
            assertNull(service.topTaskPackage(999))
            assertEquals(-1, service.topTaskId(999))

            // Reject URI deep links and respect main-screen collision guard.
            assertEquals(PhoneControlShellService.START_ERROR, service.startApp(vdId, "https://example.com"))
            backend.mainScreenPackages += "com.example.active"
            assertEquals(PhoneControlShellService.START_IN_USE_ON_MAIN, service.startApp(vdId, "com.example.active"))

            // Valid launch and scoped input on owned display.
            assertEquals(PhoneControlShellService.START_OK, service.startApp(vdId, "com.example.bg"))
            assertEquals("com.example.bg", service.topTaskPackage(vdId))
            assertTrue(service.topTaskId(vdId) > 0)
            assertTrue(service.injectTap(vdId, 200, 400))
            assertTrue(service.injectStroke(vdId, intArrayOf(10, 20), intArrayOf(30, 40), longArrayOf(0L, 120L)))
            assertTrue(service.injectKey(vdId, KeyEvent.KEYCODE_BACK))
            assertTrue(service.injectText(vdId, "hello world"))

            // Reject disallowed key codes, malformed strokes, and control-character text.
            assertFalse(service.injectKey(vdId, KeyEvent.KEYCODE_POWER))
            assertFalse(service.injectStroke(vdId, intArrayOf(10), intArrayOf(30), longArrayOf(0L)))
            assertFalse(service.injectStroke(vdId, intArrayOf(10, 20), intArrayOf(30, 40), longArrayOf(10L, 20L)))
            assertFalse(service.injectStroke(vdId, intArrayOf(10, 20), intArrayOf(30, 40), longArrayOf(0L, 20_000L)))
            assertFalse(service.injectText(vdId, ""))
            assertFalse(service.injectText(vdId, "bad\nline"))
            assertFalse(service.injectTap(vdId, -1, 10))
        } finally {
            surface.release()
        }
    }

    @Test
    fun destroyReleasesAllDisplaysAndUnauthorizedCallerIsRejected() {
        val backend = FakeShellDisplayBackend()
        var callerUid = 10444
        var destroyed = false
        val service = PhoneControlShellService(
            allowedUid = 10444,
            callingUidProvider = { callerUid },
            myUidProvider = { 2000 },
            myPidProvider = { 5555 },
            backendFactory = { backend },
            onDestroyProcess = { destroyed = true },
        )
        val surface = testSurface()
        try {
            val vdId = service.createDisplay(surface, 1080, 2400, 420, "persona-vd-destroy")
            callerUid = 10999
            val denied = runCatching { service.injectTap(vdId, 10, 10) }.exceptionOrNull()
            assertTrue(denied is SecurityException)

            callerUid = 10444
            service.destroy()
            assertTrue(destroyed)
            assertEquals(0, service.ownedDisplayCount())
            assertEquals(listOf(vdId), backend.releasedDisplayIds)
        } finally {
            surface.release()
        }
    }

    @Test
    fun displayAwakeOnlyPokesNonDefaultDisplayGroupAndStopsCleanly() {
        assertFalse(DisplayAwake.needed(PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, 0))
        assertTrue(DisplayAwake.needed(PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, 2))
        assertFalse(DisplayAwake.needed(0, PhoneControlShellService.FLAG_OWN_DISPLAY_GROUP, 2))

        val tasks = mutableListOf<Runnable>()
        var cancelled = 0
        var poked = 0
        val awake = DisplayAwake(
            poke = {
                poked++
                poked < 2
            },
            repeat = { runnable ->
                tasks += runnable
                { cancelled++ }
            },
        )
        awake.start(10)
        assertEquals(1, tasks.size)
        tasks[0].run()
        assertEquals(1, poked)
        assertEquals(0, cancelled)
        tasks[0].run()
        assertEquals(2, poked)
        assertEquals(1, cancelled)
    }

    @Test
    fun displayFrameGeometryRotatesUprightDimensions() {
        val portrait = DisplayFrameGeometry(bufferWidth = 720, bufferHeight = 1280, rotation = Surface.ROTATION_0)
        assertEquals(720, portrait.width)
        assertEquals(1280, portrait.height)

        val landscape = DisplayFrameGeometry(bufferWidth = 720, bufferHeight = 1280, rotation = Surface.ROTATION_90)
        assertEquals(1280, landscape.width)
        assertEquals(720, landscape.height)

        val src = Bitmap.createBitmap(16, 32, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.BLUE) }
        val rotated = uprightDisplayFrame(src, DisplayFrameGeometry(16, 32, Surface.ROTATION_90))
        try {
            assertEquals(32, rotated.width)
            assertEquals(16, rotated.height)
        } finally {
            src.recycle()
            rotated.recycle()
        }
    }
}
