package persona.platform.phonetools.control

import android.content.ClipData
import android.content.Context
import android.graphics.Rect
import android.view.Display
import android.view.KeyEvent
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Before
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.platform.phonetools.control.shell.IPhoneControlShell

/**
 * PR #33453 subset for self-drawn editors that expose no editable/ACTION_PASTE node
 * (Xianyu new description box): the ledger-verified safe_paste path injects KEYCODE_PASTE
 * through the uid-2000 privileged shell and proves the result by hash readback.
 *
 * The InputConnection commitText fallback lives in the #32265 IME-stack layer and is not
 * part of this PR; without a shell the route fails closed.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class SafePasteShellRouteTest {
    private val context = ApplicationProvider.getApplicationContext<Context>()
    private val owner = "com.taobao.idlefish"
    private val clipText = "安全粘贴闭环测试文案-年终总结-123"

    @Before
    fun installMainDispatcher() {
        Dispatchers.setMain(UnconfinedTestDispatcher())
        PhoneControlGateState.update(master = true, otp = true)
        ClipboardProvenanceLedger.shared.clear()
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
        PhoneControlGateState.resetForShutdown()
        PhoneControlAccessibilityService.setInstanceForTest(null)
        ClipboardProvenanceLedger.shared.clear()
    }

    private class RecordingShell : IPhoneControlShell.Stub() {
        val keys = mutableListOf<Pair<Int, Int>>()
        var keyResult = true
        override fun identity(): IntArray = intArrayOf(2000, 4321)
        override fun capabilities(): String = "shell_channel,display_input,uid_2000"
        override fun releaseAll() = Unit
        override fun destroy() = Unit
        override fun createDisplay(surface: android.view.Surface?, width: Int, height: Int, dpi: Int, label: String?): Int = 20
        override fun releaseDisplay(displayId: Int) = Unit
        override fun startApp(displayId: Int, packageName: String?): Int = 0
        override fun topTaskId(displayId: Int): Int = 1
        override fun topTaskPackage(displayId: Int): String? = "com.taobao.idlefish"
        override fun injectTap(displayId: Int, x: Int, y: Int): Boolean = true
        override fun injectStroke(displayId: Int, xs: IntArray?, ys: IntArray?, times: LongArray?): Boolean = true
        override fun injectKey(displayId: Int, keyCode: Int): Boolean {
            keys += displayId to keyCode
            return keyResult
        }
        override fun injectText(displayId: Int, text: String?): Boolean = true
        override fun moveTaskToDefaultDisplay(displayId: Int): Boolean = true
    }

    private fun setupService(root: AccessibilityNodeInfo): PhoneControlAccessibilityService {
        val service = Robolectric.setupService(PhoneControlAccessibilityService::class.java)
        PhoneControlAccessibilityService.setInstanceForTest(service)
        val window = AccessibilityWindowInfo.obtain()
        shadowOf(window).apply {
            setId(7)
            setType(AccessibilityWindowInfo.TYPE_APPLICATION)
            setRoot(root)
            setFocused(true)
            setActive(true)
            setLayer(2)
        }
        shadowOf(service).setWindows(listOf(window))
        return service
    }

    /** A focused placeholder View: visible, non-editable, no ACTION_PASTE/SET_TEXT. */
    private fun placeholderNode(pkg: String, shownText: String? = null): AccessibilityNodeInfo =
        AccessibilityNodeInfo.obtain().apply {
            packageName = pkg
            className = "android.view.View"
            isVisibleToUser = true
            isEnabled = true
            isFocused = true
            isEditable = false
            setBoundsInScreen(Rect(120, 400, 1320, 900))
            if (shownText != null) text = shownText
            viewIdResourceName = "$pkg:id/description_placeholder"
        }.also { shadowOf(it).setRefreshReturnValue(true) }

    private fun installClipAndProof(): ClipboardProvenanceLedger.Entry {
        val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as android.content.ClipboardManager
        clipboard.setPrimaryClip(ClipData.newPlainText("Persona", clipText))
        return ClipboardProvenanceLedger.shared.record(clipText)
    }

    private fun controller(
        service: PhoneControlAccessibilityService,
        shell: IPhoneControlShell?,
    ): AndroidScreenController = AndroidScreenController(
        context = context,
        notifications = NotificationBuffer(),
        serviceProvider = { service },
        shellProvider = { shell },
        actionSettleMs = 0L,
        emptyTreeRetryDelayMs = 0L,
        pasteKeySettleMs = 0L,
        pasteReadbackRetryMs = 0L,
    )

    @Test
    fun privilegedKeyPasteSucceedsViaKeycodePasteAndTreeHashReadback() = runTest {
        val proof = installClipAndProof()
        val node = placeholderNode(owner, shownText = clipText)
        val service = setupService(node)
        val shell = RecordingShell()
        val c = controller(service, shell)
        val snap = c.captureSnapshot(includeScreenshot = false)

        val outcome = c.pasteVerified(
            ref = null,
            snapshotId = snap.snapshotId,
            expectedSha256 = proof.sha256,
            expectedNonce = proof.nonce,
            authorize = { true },
        )
        assertTrue("expected Ok, got $outcome", outcome is ActionOutcome.Ok)
        assertEquals(listOf(Display.DEFAULT_DISPLAY to KeyEvent.KEYCODE_PASTE), shell.keys)
    }

    @Test
    fun privilegedKeyPasteHashMismatchFailsClosed() = runTest {
        val proof = installClipAndProof()
        val node = placeholderNode(owner, shownText = "旧的占位内容")
        val service = setupService(node)
        val shell = RecordingShell()
        val c = controller(service, shell)
        val snap = c.captureSnapshot(includeScreenshot = false)

        val outcome = c.pasteVerified(
            ref = null,
            snapshotId = snap.snapshotId,
            expectedSha256 = proof.sha256,
            expectedNonce = proof.nonce,
            authorize = { true },
        )
        assertTrue(outcome is ActionOutcome.Failed)
        assertTrue((outcome as ActionOutcome.Failed).error.contains("readback_hash_mismatch"))
        assertEquals(1, shell.keys.size)
    }

    @Test
    fun nodeThatRejectsPasteActionsFallsThroughToShellKeyRoute() = runTest {
        val proof = installClipAndProof()
        val node = AccessibilityNodeInfo.obtain().apply {
            packageName = owner
            className = "android.widget.EditText"
            isVisibleToUser = true
            isEnabled = true
            isEditable = true
            isFocused = true
            text = clipText
            setBoundsInScreen(Rect(120, 400, 1320, 900))
        }.also { shadowOf(it).setRefreshReturnValue(true) }
        val service = setupService(node)
        val shell = RecordingShell()
        val c = controller(service, shell)
        val snap = c.captureSnapshot(includeScreenshot = false)

        val outcome = c.pasteVerified(
            ref = null,
            snapshotId = snap.snapshotId,
            expectedSha256 = proof.sha256,
            expectedNonce = proof.nonce,
            authorize = { true },
        )
        assertTrue("expected Ok via shell fallback, got $outcome", outcome is ActionOutcome.Ok)
        assertEquals(listOf(Display.DEFAULT_DISPLAY to KeyEvent.KEYCODE_PASTE), shell.keys)
    }

    @Test
    fun noShellSelfDrawnEditorFailsClosedWithoutImeLayer() = runTest {
        val proof = installClipAndProof()
        val node = placeholderNode(owner)
        val service = setupService(node)
        val c = controller(service, null)
        val snap = c.captureSnapshot(includeScreenshot = false)

        val outcome = c.pasteVerified(
            ref = null,
            snapshotId = snap.snapshotId,
            expectedSha256 = proof.sha256,
            expectedNonce = proof.nonce,
            authorize = { true },
        )
        assertTrue(outcome is ActionOutcome.Failed)
        assertTrue((outcome as ActionOutcome.Failed).error.contains("No paste-capable"))
    }

    @Test
    fun ledgerGateStillBlocksWithoutPersonaWrite() = runTest {
        val node = placeholderNode(owner, shownText = clipText)
        val service = setupService(node)
        val shell = RecordingShell()
        val c = controller(service, shell)
        val snap = c.captureSnapshot(includeScreenshot = false)
        val outcome = c.pasteVerified(
            ref = null,
            snapshotId = snap.snapshotId,
            expectedSha256 = ClipboardProvenanceLedger.sha256Hex(clipText.toByteArray()),
            expectedNonce = null,
            authorize = { true },
        )
        assertTrue(outcome is ActionOutcome.Failed)
        assertTrue((outcome as ActionOutcome.Failed).error.contains("not_written_by_persona"))
        assertEquals(0, shell.keys.size)
    }
}
