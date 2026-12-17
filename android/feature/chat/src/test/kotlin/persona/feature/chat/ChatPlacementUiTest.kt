package persona.feature.chat

import android.content.Context
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.nio.file.Files
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementEntryVariantID
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSlotID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JModelPill
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.ModelPillContent
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.UIPlacementFormFactor

/** Bind and hide every optional conversation action, including the Android secondary surfaces. */
internal fun hiddenConversationLayout(): UIPlacementEditorState {
    val regions = listOf(
        conversationHeader, MessageFooterAction.region, ComposerTool.region,
        SecondaryPlacementRegion.SidebarConversations.region, SecondaryPlacementRegion.Delivery.region,
    )
    val host = UIPlacementBinding(hosts = listOf("android"))
    val baseline = regions.map { region ->
        UIPlacementBucket(UIPlacementScope("global"), region.id, entries = region.entries.map {
            UIPlacementEntry(it, host, UIPlacementVisibility.Hidden)
        })
    }
    return UIPlacementEditorState(
        UIPlacementSnapshot(UIPlacementLayout(baseline = baseline), UIPlacementRecommendation(baseline = baseline)),
        UIPlacementAccess.Ready,
    )
}

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h980dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ChatPlacementUiTest {
    @get:Rule val rule = createComposeRule()

    private val source = MutableStateFlow(UIPlacementEditorState())
    private val regular = mutableStateOf(false)
    private val style = mutableStateOf(AppStyle.Glass)
    private val dark = mutableStateOf(false)
    private val session = SessionKey("computer", "conversation")
    private val reply = MessageTarget("turn#reply", "The report is ready.", user = false)
    private val message = MessageTarget("turn#user", "Please review the report.", user = true)
    private val usage = ReplyUsageView("1.2k tokens", listOf("1,200 tokens"), "Request details")
    private val menu = MessageMenuState().apply {
        quote = {}
        edit = {}
        fork = {}
    }
    private val draft = ChatComposerState().apply { draftLoaded = true }
    private val working = mutableStateOf(false)
    private val composer = RecordingComposer()
    private var sent = 0
    private var dictated = 0
    private var forwarded: MessageTarget? = null
    private var selected: MessageTarget? = null

    @Test fun defaultAndUnavailableLayoutsKeepTheSameNativeControls() {
        show()
        assertDefault()
        val native = capture()
        val configured = snapshot()
        val cases = listOf(
            UIPlacementEditorState(configured.copy(layout = configured.layout.copy(baseline = emptyList())), UIPlacementAccess.Ready),
            UIPlacementEditorState(configured.copy(layout = configured.layout.copy(overrides = emptyList())), UIPlacementAccess.Ready),
            UIPlacementEditorState(access = UIPlacementAccess.Unsupported),
            UIPlacementEditorState(configured, UIPlacementAccess.Unavailable),
            UIPlacementEditorState(configured, UIPlacementAccess.ReadOnly),
        )
        for (state in cases) {
            rule.runOnIdle { source.value = state }
            assertDefault()
            assertTrue("The default layout changed in ${state.access}", native.sameAs(capture()))
        }
        replyAction("more").performClick()
        for (action in listOf("Copy", "Select", "Quote", "Forward")) rule.onNodeWithText(action).assertExists()
        rule.onNodeWithText("Request details").assertDoesNotExist()
    }

    @Test fun messageProjectionReordersPromotesAndHidesNativeActionsAndRetainsHostEligibility() {
        source.value = UIPlacementEditorState(snapshot(), UIPlacementAccess.Ready)
        show()
        replyAction("copy").assertDoesNotExist()
        replyAction("quote").assertDoesNotExist()
        replyAction("forward").assertIsDisplayed()
        assertTrue(replyAction("forward").fetchSemanticsNode().boundsInRoot.left <
            replyAction("fork").fetchSemanticsNode().boundsInRoot.left)
        replyAction("forward").performClick()
        rule.runOnIdle { assertEquals(reply, forwarded) }
        rule.onNodeWithTag("user-action-${message.id}-edit").assertDoesNotExist()
        rule.onNodeWithTag("user-action-${message.id}-forward").assertIsDisplayed()
        rule.onNodeWithTag("user-action-${message.id}-fork").assertDoesNotExist()

        replyAction("more").performClick()
        rule.onNodeWithText("Copy").assertExists()
        rule.onNodeWithText("Quote").assertDoesNotExist()
        rule.onNodeWithText("Forward").assertDoesNotExist()
        rule.onNodeWithText("Request details").performClick()
        rule.onNodeWithText("1,200 tokens").assertExists()
    }

    @Test fun selectMessagesFollowsMenuOrderAndCanBePinnedInOneWindow() {
        val select = SecondaryAction.SelectMessages
        val state = selectionLayout(select)
        val snapshot = requireNotNull(state.snapshot)
        val menuOrder = snapshot.layout.overrides.single().copy(order = listOf(select.id, MessageFooterAction.Copy.id))
        fun apply(bucket: UIPlacementBucket) {
            source.value = state.copy(snapshot = snapshot.copy(layout = snapshot.layout.copy(overrides = listOf(bucket))))
        }
        apply(menuOrder)
        show()
        rule.runOnIdle { menu.open(reply) }
        val row = rule.onNodeWithText(words(R.string.chat_export_select_messages))
        assertTrue(row.fetchSemanticsNode().boundsInRoot.top <
            rule.onNodeWithText(words(R.string.chat_menu_copy)).fetchSemanticsNode().boundsInRoot.top)
        row.performClick()
        rule.runOnIdle {
            assertEquals(reply, selected)
            selected = null
            apply(menuOrder.copy(entries = listOf(UIPlacementEntry(select.id, visibility = UIPlacementVisibility.Pinned))))
        }
        fun leftOf(action: String) = replyAction(action).fetchSemanticsNode().boundsInRoot.left
        assertTrue(leftOf("selectmessages") < leftOf("copy"))
        assertTrue(leftOf("copy") < leftOf("more"))
        replyAction("selectmessages").performClick()
        rule.runOnIdle { assertEquals(reply, selected); regular.value = true }
        replyAction("selectmessages").assertDoesNotExist()
    }

    @Test fun reorderedUsageKeepsTheNativeAmountAndOpensItsDetails() {
        val preview = snapshot()
        val footer = preview.layout.overrides.first()
        val override = footer.copy(entries = footer.entries.orEmpty().filter { it.id != MessageFooterAction.TurnUsage.id },
            order = listOf(MessageFooterAction.TurnUsage.id, MessageFooterAction.Fork.id))
        source.value = UIPlacementEditorState(preview.copy(layout = preview.layout.copy(overrides = listOf(override))), UIPlacementAccess.Ready)
        show()
        val amount = replyAction("turnusage")
        rule.onNodeWithText(usage.label).assertIsDisplayed()
        assertTrue(amount.fetchSemanticsNode().boundsInRoot.left < replyAction("fork").fetchSemanticsNode().boundsInRoot.left)
        amount.performClick()
        rule.onNodeWithText("1,200 tokens").assertExists()
    }

    @Test fun privateDeliveryControlRemainsEligibleOnlyOnMessagesThatCanBeRemoved() {
        val placed = snapshot()
        val footer = placed.layout.overrides.first { it.regionId == MessageFooterAction.region.id }
        source.value = UIPlacementEditorState(placed.copy(layout = placed.layout.copy(overrides = listOf(
            footer.copy(entries = listOf(UIPlacementEntry(MessageFooterAction.Delete.id, visibility = UIPlacementVisibility.Pinned))),
        ))), UIPlacementAccess.Ready)
        val delivery = mutableStateOf(DeliveryState.Refused)
        var removed: DeliveryAction? = null
        show {
            PendingMessageFooter(message.id, delivery.value, busy = false, onAction = { removed = it }, Modifier)
        }
        val remove = rule.onNodeWithTag("user-action-${message.id}-delete")
        remove.performClick()
        rule.runOnIdle {
            assertEquals(DeliveryAction.Delete, removed)
            delivery.value = DeliveryState.Sent
        }
        remove.assertDoesNotExist()
    }

    @Test fun hiddenConversationSurfacesLeaveSendAndInterruptUsable() {
        source.value = hiddenConversationLayout()
        for (form in UIPlacementFormFactor.entries) {
            val shell = ConversationShell(source.value, form)
            assertTrue(ConversationHeaderAction.entries.all { shell.header.choice(it) == UIPlacementVisibility.Hidden })
            assertTrue(MessageFooterAction.actions.all { shell.messages.choice(it) == UIPlacementVisibility.Hidden })
            assertTrue(ComposerTool.entries.all { shell.composer.choice(it) == UIPlacementVisibility.Hidden })
            assertEquals(UIPlacementVisibility.Hidden, shell.delivery.choice(SecondaryAction.StopBackgroundAndSend))
            assertEquals(UIPlacementVisibility.Hidden, shell.sidebar.choice(SecondaryAction.ConversationDirectionMark))
        }

        show()
        replyAction("copy").assertDoesNotExist()
        withDescription(R.string.chat_composer_add).assertDoesNotExist()
        assertSendAndInterrupt()
    }

    private fun assertSendAndInterrupt() {
        rule.onNode(hasSetTextAction()).performTextInput("Send this draft")
        withDescription(persona.core.designsystem.R.string.designsystem_send).performClick()
        rule.runOnIdle { assertEquals(1, sent); working.value = true }
        withDescription(persona.core.designsystem.R.string.designsystem_send_stop).performClick()
        rule.runOnIdle { assertEquals(listOf(session), composer.stopped) }
    }

    @Test fun composerMoreAndPinsRespectWindowScopeAndDoNotControlSendOrStop() {
        source.value = UIPlacementEditorState(snapshot(), UIPlacementAccess.Ready)
        show()
        withDescription(R.string.chat_composer_add).assertDoesNotExist()
        withDescription(R.string.chat_layout_reference_file).assertIsDisplayed()
        withDescription(R.string.chat_layout_reference_session).assertDoesNotExist()
        withDescription(R.string.chat_layout_more_tools).performClick()
        rule.onNodeWithText(words(R.string.chat_composer_files)).assertDoesNotExist()
        rule.onNodeWithText(words(R.string.chat_composer_dictate)).performClick()
        rule.runOnIdle { assertEquals(1, dictated) }

        // Unknown placement IDs for essential controls have no render path, even with a claimed host binding.
        assertSendAndInterrupt()
        rule.runOnIdle { regular.value = true }
        assertDefault()
    }

    @Test fun modelVariantsKeepTheNativeActionAndFallback() = modelVariants("standard")

    @Config(fontScale = 2f)
    @Test fun modelVariantsAtLargeText() = modelVariants("large")

    private fun modelVariants(size: String) {
        val base = snapshot()
        fun display(variant: String?, negotiated: Boolean = true, slot: String = "in-composer") {
            val entry = UIPlacementEntry(ComposerTool.Model.id, slot = UIPlacementSlotID(slot), variant = variant?.let(::UIPlacementEntryVariantID))
            val bucket = UIPlacementBucket(UIPlacementScope("android:compact"), ComposerTool.region.id, listOf(entry))
            val preview = base.copy(layout = base.layout.copy(overrides = listOf(bucket)), entryPresentation = negotiated)
            rule.runOnIdle { source.value = UIPlacementEditorState(preview, UIPlacementAccess.Ready) }
        }
        var opens = 0
        val spoken = "Select model. Current: Sonnet 4.5"
        show {
            ChatComposer(session, draft, working = false, sending = false, canClear = false, service = composer,
                onSend = {}, onCommand = {}, onNotice = {}, keepToolbar = true, useShellSurface = true, modelPill = { width ->
                    JModelPill(ModelPillContent("Claude", "Sonnet 4.5"), spoken, { opens++ }, width = width)
                })
        }
        val native = capture()
        display(null)
        assertTrue(native.sameAs(capture()))
        display("compact", negotiated = false)
        assertTrue(native.sameAs(capture()))
        display("future", slot = "future-dock")
        assertTrue(native.sameAs(capture()))
        val folder = File(System.getenv("PERSONA_PLACEMENT_SHOTS") ?: "build/reports/tests/chat-placement-shots").apply { mkdirs() }
        val output = Files.createTempDirectory(folder.toPath(), "model-$size-").toFile()
        val pill = rule.onNodeWithContentDescription(spoken)
        for (appStyle in AppStyle.entries) for (theme in listOf(false, true)) {
            rule.runOnIdle { style.value = appStyle; dark.value = theme }
            val suffix = "${appStyle.name.lowercase()}-${if (theme) "dark" else "light"}"
            display("full")
            val full = pill.assertIsDisplayed().fetchSemanticsNode().boundsInRoot.width
            saveImage(output, "full-$suffix", capture())
            display("compact")
            assertTrue("Compact should use less space in $suffix", pill.assertIsDisplayed().fetchSemanticsNode().boundsInRoot.width < full)
            saveImage(output, "compact-$suffix", capture())
        }
        pill.performClick()
        rule.runOnIdle { assertEquals(1, opens) }
    }

    @Test fun customizedLayoutsInAllStyles() = screenshots("standard")

    @Config(fontScale = 2f)
    @Test fun customizedLayoutsAtLargeTextInAllStyles() = screenshots("large")

    private fun screenshots(size: String) {
        val customized = UIPlacementEditorState(snapshot(), UIPlacementAccess.Ready)
        show()
        val base = File("build/reports/tests/chat-placement-shots").apply { mkdirs() }
        val dir = Files.createTempDirectory(base.toPath(), "$size-").toFile()
        for (appStyle in AppStyle.entries) for (theme in listOf(false, true)) {
            val suffix = "${appStyle.name.lowercase()}-${if (theme) "dark" else "light"}"
            rule.runOnIdle { style.value = appStyle; dark.value = theme; source.value = UIPlacementEditorState(access = UIPlacementAccess.Unsupported) }
            assertDefault()
            saveImage(dir, "default-$suffix", capture())
            rule.runOnIdle { source.value = customized }
            replyAction("forward").assertIsDisplayed()
            withDescription(R.string.chat_layout_reference_file).assertIsDisplayed()
            rule.onNode(hasSetTextAction()).assertIsDisplayed()
            saveImage(dir, "custom-$suffix", capture())
            if (appStyle == AppStyle.Glass) {
                replyAction("more").performClick()
                saveImage(dir, "message-menu-$suffix", rule.onNode(isDialog()).captureToImage().asAndroidBitmap())
                rule.runOnIdle { menu.close() }
                withDescription(R.string.chat_layout_more_tools).performClick()
                saveImage(dir, "composer-menu-$suffix", rule.onNode(isDialog()).captureToImage().asAndroidBitmap())
                rule.onNodeWithText(words(R.string.chat_composer_dictate)).performClick()
            }
        }
    }

    private fun saveImage(folder: File, name: String, bitmap: Bitmap) {
        File(folder, "$name.png").outputStream().use { assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }

    private fun assertDefault() {
        for (action in listOf("copy", "quote", "fork", "more")) replyAction(action).assertIsDisplayed()
        rule.onNodeWithTag("user-action-${message.id}-edit").assertIsDisplayed()
        rule.onNodeWithText(usage.label).assertIsDisplayed()
        withDescription(R.string.chat_composer_add).assertIsDisplayed()
        withDescription(R.string.chat_composer_dictate).assertIsDisplayed()
        withDescription(R.string.chat_layout_reference_file).assertDoesNotExist()
    }

    private fun show(content: @Composable () -> Unit = { Surface() }) {
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true, style = style.value) {
                CompositionLocalProvider(
                    LocalUIPlacementState provides source,
                    LocalWindowLayout provides WindowLayout(regular = regular.value),
                    LocalReplyUsage provides mapOf(reply.id to usage),
                    LocalChatRowActions provides ChatRowActions(
                        session, { it.text.orEmpty() }, openPath = null, photos = null, pictures = { emptyList() },
                        openImages = { _, _ -> }, menu = menu, retryLineId = null, onRetry = {},
                    ),
                ) {
                    Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).testTag("placement-ui")) { content() }
                }
            }
        }
    }

    @Composable
    private fun Surface() {
        ReplyActionFooter(Item(reply.id, role = "assistant", kind = "text", text = reply.text),
            reply, streaming = false, usage = usage)
        UserBubbleActionBar(message, menu)
        MessageMenuSheet(menu, writes = true, onQuote = {}, onEdit = {}, onContext = {}, onNotice = {},
            onForward = { forwarded = it }, onFork = {}, onSelectMessages = { selected = it })
        ChatComposer(session, draft, working = working.value, sending = false, canClear = false, service = composer,
            onSend = { sent++; draft.value = androidx.compose.ui.text.input.TextFieldValue() }, onCommand = {}, onNotice = {},
            mentions = ComposerMentions(files = listOf("/notes.txt"), cwd = "/", sessions = emptyList(), except = session),
            dictate = DictationControl(null) { dictated++ }, useShellSurface = true)
    }

    private fun replyAction(action: String) = rule.onNodeWithTag("reply-action-${reply.id}-$action")
    private fun capture(): Bitmap = rule.onNodeWithTag("placement-ui").captureToImage().asAndroidBitmap()
    private fun words(id: Int): String = ApplicationProvider.getApplicationContext<Context>().getString(id)
    private fun withDescription(id: Int) = rule.onNodeWithContentDescription(words(id))

    private fun snapshot(): UIPlacementSnapshot {
        val global = UIPlacementScope("global")
        val compact = UIPlacementScope("android:compact")
        val footer = MessageFooterAction.region.id
        val tools = ComposerTool.region.id
        val host = UIPlacementBinding(hosts = listOf("android"))
        val send = UIPlacementID("core/composer.send")
        val stop = UIPlacementID("core/composer.stop")
        val baseline = listOf(
            UIPlacementBucket(global, footer, entries = MessageFooterAction.entries.map { UIPlacementEntry(it.id, host, it.defaultVisibility) }),
            UIPlacementBucket(global, tools, entries = ComposerTool.entries.map { UIPlacementEntry(it.id, host, it.defaultVisibility) } +
                listOf(send, stop).map { UIPlacementEntry(it, host, UIPlacementVisibility.Hidden) }),
        )
        val overrides = listOf(
            UIPlacementBucket(compact, footer, entries = listOf(
                UIPlacementEntry(MessageFooterAction.Copy.id, visibility = UIPlacementVisibility.More),
                UIPlacementEntry(MessageFooterAction.Quote.id, visibility = UIPlacementVisibility.Hidden),
                UIPlacementEntry(MessageFooterAction.Forward.id, visibility = UIPlacementVisibility.Pinned),
                UIPlacementEntry(MessageFooterAction.Edit.id, visibility = UIPlacementVisibility.Hidden),
                UIPlacementEntry(MessageFooterAction.TurnUsage.id, visibility = UIPlacementVisibility.More),
            ), order = listOf(MessageFooterAction.Forward.id, MessageFooterAction.Fork.id)),
            UIPlacementBucket(compact, tools, entries = listOf(
                UIPlacementEntry(ComposerTool.Attachments.id, visibility = UIPlacementVisibility.Hidden),
                UIPlacementEntry(ComposerTool.LocalAttachment.id, visibility = UIPlacementVisibility.Hidden),
                UIPlacementEntry(ComposerTool.Dictation.id, visibility = UIPlacementVisibility.More),
                UIPlacementEntry(ComposerTool.ReferenceFile.id, visibility = UIPlacementVisibility.Pinned),
                UIPlacementEntry(ComposerTool.ReferenceSession.id, visibility = UIPlacementVisibility.Hidden),
            )),
        )
        return UIPlacementSnapshot(UIPlacementLayout(revision = UIPlacementRevision("configured"), baseline = baseline, overrides = overrides),
            UIPlacementRecommendation("recommendation", baseline))
    }

    private class RecordingComposer : ChatComposerService {
        override val deliveries = MutableStateFlow<Map<String, ComposerDelivery>>(emptyMap())
        val stopped = mutableListOf<SessionKey>()
        override suspend fun upload(session: SessionKey, name: String, file: File): String = error("Unexpected upload")
        override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): ComposerDelivery = error("Unexpected retry")
        override suspend fun interrupt(session: SessionKey) { stopped += session }
    }
}
