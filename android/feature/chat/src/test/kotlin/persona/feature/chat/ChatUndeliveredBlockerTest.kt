package persona.feature.chat

import android.content.Context
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import androidx.compose.runtime.CompositionLocalProvider
import kotlinx.coroutines.flow.MutableStateFlow
import androidx.compose.ui.test.onNodeWithContentDescription
import persona.core.contracts.BlockingBackgroundTask
import persona.core.contracts.Session
import persona.core.contracts.UndeliveredBlocker
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.DeliveryState
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ChatUndeliveredBlockerTest {
    @get:Rule val rule = createComposeRule()
    private val context get() = ApplicationProvider.getApplicationContext<Context>()

    private fun deliveryPlacement(action: SecondaryAction, visibility: UIPlacementVisibility = UIPlacementVisibility.Pinned): UIPlacementEditorState {
        val region = action.surface.region.id
        val baseline = listOf(UIPlacementBucket(UIPlacementScope("global"), region, entries = listOf(
            UIPlacementEntry(action.id, UIPlacementBinding(hosts = listOf("android")), action.defaultVisibility),
        )))
        val choice = UIPlacementBucket(UIPlacementScope("android:compact"), region,
            entries = listOf(UIPlacementEntry(action.id, visibility = visibility)))
        return UIPlacementEditorState(
            UIPlacementSnapshot(UIPlacementLayout(baseline = baseline, overrides = listOf(choice)),
                UIPlacementRecommendation("layout", baseline)),
            UIPlacementAccess.Ready,
        )
    }

    private val blockedMessage = UndeliveredMessage(
        id = "msg-bg-1",
        text = "Please summarize the benchmark results once ready.",
        at = "2026-12-03T12:00:00Z",
        state = "waiting",
        queued = true,
        blocker = UndeliveredBlocker.BACKGROUND_TASKS,
        backgroundTasks = listOf(BlockingBackgroundTask("sleep 4200", "2026-12-03T11:48:00Z")),
        backgroundTasksCount = 1,
        error = "Waiting for 1 background task: sleep 4200, running 12 min — will send when it ends",
    )

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun deliveryActionStopBackgroundRequiresCanSendAndDoesNotApplyToLocalOutbox() {
        assertTrue(DeliveryAction.StopBackgroundAndSend.available(canSend = true))
        assertFalse(DeliveryAction.StopBackgroundAndSend.available(canSend = false))
        for (state in DeliveryState.entries) {
            assertFalse("$state", state.allows(DeliveryAction.StopBackgroundAndSend, canSend = true))
            assertFalse("$state", state.allows(DeliveryAction.StopBackgroundAndSend, canSend = false))
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun deliveryBannerRendersBackgroundBlockerTriggersActionAndGuardsBusyAndReadOnly() {
        val clicks = mutableListOf<Pair<String, DeliveryAction>>()
        var busyIds by mutableStateOf(emptySet<String>())
        var canSend by mutableStateOf(true)
        var current by mutableStateOf(listOf(blockedMessage))
        val placement = MutableStateFlow(UIPlacementEditorState())
        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placement) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    ChatDeliveryBanner(
                        messages = current,
                        busyIds = busyIds,
                        canSend = canSend,
                        onAction = { msg, action -> clicks += msg.id to action },
                    )
                }
            }
        }
        rule.onNodeWithTag("chat-delivery-banner-background-blocked").assertExists()
        rule.onNodeWithText(blockedMessage.error!!).assertExists()
        rule.onNodeWithTag("chat-delivery-stop-background-msg-bg-1").assertDoesNotExist()
        rule.runOnIdle { placement.value = deliveryPlacement(SecondaryAction.StopBackgroundAndSend) }
        rule.onNodeWithTag("chat-delivery-stop-background-msg-bg-1").assertIsEnabled().performClick()
        assertEquals(listOf("msg-bg-1" to DeliveryAction.StopBackgroundAndSend), clicks)

        // Busy disables the button.
        rule.runOnIdle { busyIds = setOf("msg-bg-1"); Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-delivery-stop-background-msg-bg-1").assertIsNotEnabled().performClick()
        assertEquals(1, clicks.size)

        // Read-only hides the stop button while keeping the blocker status text.
        rule.runOnIdle { busyIds = emptySet(); canSend = false; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithText(blockedMessage.error!!).assertExists()
        rule.onAllNodesWithText("Stop background tasks and send").assertCountEquals(0)

        // Fallback text renders when server error is absent.
        rule.runOnIdle { current = listOf(blockedMessage.copy(error = null)); Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithText("Waiting for 1 background task (sleep 4200) — will send when it ends").assertExists()
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun blockedMessageAlwaysHasInlineRecoveryAndOnlyAddsTheMenuShortcutOnRequest() {
        val placement = MutableStateFlow(UIPlacementEditorState())
        val clicks = mutableListOf<DeliveryAction>()
        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placement) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    UndeliveredBubble(blockedMessage, glass = true, busy = false, canSend = true, onAction = { clicks += it })
                }
            }
        }
        assertFalse(blockedMessage.canRetry)
        rule.onNodeWithTag("undelivered-stop-background-msg-bg-1").assertIsEnabled()
        rule.runOnIdle { placement.value = hiddenConversationLayout() }
        rule.onNodeWithTag("undelivered-stop-background-msg-bg-1").performClick()
        assertEquals(listOf(DeliveryAction.StopBackgroundAndSend), clicks)
        rule.onNodeWithContentDescription(blockedMessage.error!!).performClick()
        rule.onAllNodesWithText("Stop background tasks and send").assertCountEquals(1)
        rule.runOnIdle { placement.value = deliveryPlacement(SecondaryAction.StopBackgroundAndSend, UIPlacementVisibility.More) }
        rule.onAllNodesWithText("Stop background tasks and send").assertCountEquals(2)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun runUndeliveredActionStopsBackgroundTasksGuardsReentryAppliesOptimisticEditAndRefreshes() = runTest {
        val secondBlocked = blockedMessage.copy(id = "msg-bg-2", text = "Second queued follow-up")
        val session = Session(
            machineId = "m1",
            sessionId = "conv-1",
            assistant = true,
            undelivered = listOf(blockedMessage, secondBlocked),
        )
        val gate = CompletableDeferred<Unit>()
        val calls = mutableListOf<Pair<String, String>>()
        val service = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) {
                calls += session.sessionId to messageId
                gate.await()
            }
        }
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        var detailRefreshes = 0
        var sessionRefreshes = 0
        val notices = mutableListOf<String>()

        runUndeliveredAction(
            session = session,
            service = service,
            message = blockedMessage,
            action = DeliveryAction.StopBackgroundAndSend,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        runCurrent()
        assertEquals(setOf("msg-bg-1"), busyState.value)

        // Second click while in-flight is ignored.
        runUndeliveredAction(
            session = session,
            service = service,
            message = blockedMessage,
            action = DeliveryAction.StopBackgroundAndSend,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        runCurrent()
        assertEquals(1, calls.size)

        gate.complete(Unit)
        advanceUntilIdle()

        assertEquals(listOf("conv-1" to "msg-bg-1"), calls)
        assertTrue(busyState.value.isEmpty())
        assertTrue(notices.isEmpty())
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)

        // Optimistic edit clears blocker metadata on both blocked messages.
        val firstShown = editsState.value.getValue("msg-bg-1").shown!!
        val secondShown = editsState.value.getValue("msg-bg-2").shown!!
        assertNull(firstShown.blocker)
        assertTrue(firstShown.backgroundTasks.isEmpty())
        assertEquals(0, firstShown.backgroundTasksCount)
        assertNull(firstShown.error)
        assertFalse(firstShown.isBackgroundBlocked)
        assertNull(secondShown.blocker)
        assertFalse(secondShown.isBackgroundBlocked)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun runUndeliveredActionReportsErrorWithoutMutatingEditsAndRethrowsCancellation() = runTest {
        val session = Session(machineId = "m1", sessionId = "conv-1", assistant = true, undelivered = listOf(blockedMessage))
        var mode = "fail"
        val service = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun stopBackgroundAndSendUndelivered(session: Session, messageId: String) {
                if (mode == "cancel") throw CancellationException("cancelled")
                throw IllegalStateException("stop failed")
            }
        }
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        var detailRefreshes = 0
        var sessionRefreshes = 0
        val notices = mutableListOf<String>()

        runUndeliveredAction(
            session = session,
            service = service,
            message = blockedMessage,
            action = DeliveryAction.StopBackgroundAndSend,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        advanceUntilIdle()
        assertTrue(editsState.value.isEmpty())
        assertTrue(busyState.value.isEmpty())
        assertEquals(1, notices.size)
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)

        // CancellationException is not turned into a failure notice and still clears busyState.
        mode = "cancel"
        notices.clear()
        runUndeliveredAction(
            session = session,
            service = service,
            message = blockedMessage,
            action = DeliveryAction.StopBackgroundAndSend,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        advanceUntilIdle()
        assertTrue(notices.isEmpty())
        assertTrue(busyState.value.isEmpty())
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun renderNarrow360dpEnglishLightAndDark() = renderBlockerSnapshots(
        localeTag = "en",
        message = blockedMessage,
    )

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h800dp-xhdpi")
    @Test fun renderNarrow360dpChineseLightAndDark() = renderBlockerSnapshots(
        localeTag = "zh",
        message = blockedMessage.copy(error = "还有 1 个后台任务在跑：sleep 4200（已运行 12 分钟），结束后自动发送"),
    )

    @Config(sdk = [35], qualifiers = "ja-w360dp-h800dp-xhdpi")
    @Test fun renderNarrow360dpJapaneseLightAndDark() = renderBlockerSnapshots(
        localeTag = "ja",
        message = blockedMessage.copy(error = "バックグラウンドタスク 1 件が実行中：sleep 4200（12 分経過）— 終了すると自動で送信されます"),
    )

    private fun renderBlockerSnapshots(localeTag: String, message: UndeliveredMessage) {
        var dark by mutableStateOf(false)
        val placement = MutableStateFlow(deliveryPlacement(SecondaryAction.StopBackgroundAndSend))
        rule.setContent {
            CompositionLocalProvider(LocalUIPlacementState provides placement) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                    Column(
                        Modifier
                            .fillMaxWidth()
                            .testTag("shot")
                            .background(PersonaTheme.palette.background)
                            .padding(Tokens.Space.m),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.l),
                    ) {
                        UndeliveredBubble(
                            message = message,
                            glass = true,
                            busy = false,
                            canSend = true,
                            onAction = {},
                        )
                        ChatDeliveryBanner(
                            messages = listOf(message),
                            busyIds = emptySet(),
                            canSend = true,
                            onAction = { _, _ -> },
                        )
                    }
                }
            }
        }
        val outDir = (System.getProperty("persona.shots.dir") ?: System.getenv("PERSONA_SHOTS_DIR"))
            ?.takeIf(String::isNotBlank)
            ?.let(::File)
        for (isDark in listOf(false, true)) {
            rule.runOnIdle { dark = isDark; Snapshot.sendApplyNotifications() }
            rule.waitForIdle()
            val containerBounds = rule.onNodeWithTag("shot").getUnclippedBoundsInRoot()
            val bubbleStopBounds = rule.onNodeWithTag("undelivered-stop-background-${message.id}").getUnclippedBoundsInRoot()
            val bannerStopBounds = rule.onNodeWithTag("chat-delivery-stop-background-${message.id}").getUnclippedBoundsInRoot()
            assertTrue("bubble stop button fits within 360dp ($localeTag)", bubbleStopBounds.right <= containerBounds.right)
            assertTrue("banner stop button fits within 360dp ($localeTag)", bannerStopBounds.right <= containerBounds.right)
            if (outDir != null) {
                outDir.mkdirs()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                val mode = if (isDark) "dark" else "light"
                File(outDir, "blocker-360dp-$localeTag-$mode.png").outputStream().use {
                    assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
                }
            }
        }
    }
}
