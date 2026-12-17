package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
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
import persona.core.contracts.api.MailTranslation
import persona.core.contracts.api.ReplyTranslationAnswer
import persona.core.contracts.api.ReplyTranslationBlock
import persona.core.contracts.api.ReplyTranslationEvent
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationTransport
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.moduleapi.UIPlacementFormFactor
import java.io.File

/**
 * 360dp Robolectric UI & visual regression tests for reply streaming translation and `Item.text_lang`
 * inline button visibility / long-press menu fallback (#21713).
 * Screenshots write to `-Dpersona.shots` (outside git).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
class ReplyTranslationUiTest {
    @get:Rule val rule = createComposeRule()

    private fun shotsDir(): File = File(
        System.getProperty("persona.shots")
            ?: System.getenv("PERSONA_SHOTS")
            ?: "build/b2-14-reply-translation-shots",
    ).also { it.mkdirs() }

    private fun saveShot(name: String) {
        val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
        File(shotsDir(), name).outputStream().use { out ->
            bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)
        }
    }

    private val foreignItem = Item(
        id = "turn1#a1",
        seq = 2,
        ts = "2026-12-14T09:15:00Z",
        role = "assistant",
        kind = "text",
        text = "設定画面のレイアウトを整理しました。よく使う項目を一番上に移動しました。",
        textLang = "ja",
    )

    private val sameLangItem = Item(
        id = "turn2#a1",
        seq = 4,
        ts = "2026-12-14T09:16:00Z",
        role = "assistant",
        kind = "text",
        text = "I moved the options you use most to the top of the settings page. Does this look clearer to you?",
        textLang = "en",
    )

    private val unknownLangItem = Item(
        id = "turn3#a1",
        seq = 6,
        ts = "2026-12-14T09:17:00Z",
        role = "assistant",
        kind = "text",
        text = "OK, done.",
        textLang = null,
    )

    private val intermediateItem = Item(
        id = "turn1#a0",
        seq = 1,
        ts = "2026-12-14T09:14:00Z",
        role = "assistant",
        kind = "text",
        text = "Checking the settings layout first…",
        textLang = "ja",
    )

    private fun staticTransport(
        blocks: List<ReplyTranslationBlock>,
        translatedById: Map<String, String>,
        holdPoll: CompletableDeferred<ReplyTranslationAnswer>? = null,
    ) = object : TranslationTransport {
        override suspend fun translate(texts: List<String>, target: String) = texts
        override suspend fun translateMail(account: String, uid: Long, mailbox: String, target: String) =
            MailTranslation("", "")

        override suspend fun startReplyTranslation(text: String, target: String): ReplyTranslationAnswer =
            if (holdPoll != null) {
                ReplyTranslationAnswer(
                    id = "job-live",
                    next = 2,
                    events = listOf(
                        ReplyTranslationEvent(type = "start", target = target, blocks = blocks, suffix = ""),
                        ReplyTranslationEvent(type = "delta", id = blocks.first().id, text = translatedById.values.first().take(12)),
                    ),
                )
            } else {
                ReplyTranslationAnswer(
                    id = "job-done",
                    next = 3,
                    events = buildList {
                        add(ReplyTranslationEvent(type = "start", target = target, blocks = blocks, suffix = ""))
                        for (b in blocks) {
                            add(ReplyTranslationEvent(type = "end", id = b.id, text = translatedById[b.id].orEmpty()))
                        }
                        add(ReplyTranslationEvent(type = "done"))
                    },
                )
            }

        override suspend fun pollReplyTranslation(id: String, after: Int): ReplyTranslationAnswer =
            holdPoll?.await() ?: ReplyTranslationAnswer(id = id, events = listOf(ReplyTranslationEvent(type = "done")), next = after)

        override suspend fun cancelReplyTranslation(id: String) = Unit
    }

    private fun shellFor(translateVisibility: UIPlacementVisibility?): ConversationShell {
        if (translateVisibility == null) {
            return ConversationShell(null, UIPlacementFormFactor.Compact)
        }
        val host = UIPlacementBinding(hosts = listOf("android"))
        val baseline = listOf(
            UIPlacementBucket(
                UIPlacementScope("global"),
                MessageFooterAction.region.id,
                entries = MessageFooterAction.entries.map { UIPlacementEntry(it.id, host, it.defaultVisibility) },
            ),
        )
        val overrides = listOf(
            UIPlacementBucket(
                UIPlacementScope("android:compact"),
                MessageFooterAction.region.id,
                entries = listOf(UIPlacementEntry(MessageFooterAction.Translate.id, visibility = translateVisibility)),
            ),
        )
        val snapshot = UIPlacementSnapshot(
            UIPlacementLayout(revision = UIPlacementRevision("opted-in"), baseline = baseline, overrides = overrides),
            UIPlacementRecommendation("rec", baseline),
        )
        return ConversationShell(UIPlacementEditorState(snapshot, UIPlacementAccess.Ready), UIPlacementFormFactor.Compact)
    }

    @Composable
    private fun Harness(
        items: List<Item>,
        finishedAnswers: Set<String>,
        transport: TranslationTransport,
        uiLocaleTag: String,
        target: String,
        dark: Boolean = false,
        translateVisibility: UIPlacementVisibility? = UIPlacementVisibility.Pinned,
        menu: MessageMenuState = MessageMenuState().apply { quote = {}; fork = {} },
        seed: ((ReplyTranslationManager) -> Unit)? = null,
    ) {
        val scope = rememberCoroutineScope()
        val manager = androidx.compose.runtime.remember(transport, scope) {
            ReplyTranslationManager(transport, scope, "Translation failed.").also { seed?.invoke(it) }
        }
        val host = androidx.compose.runtime.remember(manager, uiLocaleTag, target) {
            ReplyTranslationHost(manager, uiLocaleTag, target)
        }
        val shell = androidx.compose.runtime.remember(translateVisibility) {
            shellFor(translateVisibility)
        }
        val rowActions = androidx.compose.runtime.remember(menu) {
            ChatRowActions(
                session = SessionKey("m1", "s1"),
                fullText = { it.text.orEmpty() },
                openPath = null,
                photos = null,
                pictures = { emptyList() },
                openImages = { _, _ -> },
                menu = menu,
                retryLineId = null,
                onRetry = {},
            )
        }
        val usageMap = androidx.compose.runtime.remember(finishedAnswers) {
            finishedAnswers.associateWith {
                ReplyUsageView("1.2k tokens", listOf("1,200 tokens"), "Request details")
            }
        }
        PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
            CompositionLocalProvider(
                LocalChatRowActions provides rowActions,
                LocalConversationShell provides shell,
                LocalReplyUsage provides usageMap,
                LocalReplyAnswers provides finishedAnswers,
                LocalReplyTranslation provides host,
            ) {
                Column(
                    Modifier
                        .fillMaxSize()
                        .background(PersonaTheme.palette.background)
                        .verticalScroll(rememberScrollState())
                        .padding(Tokens.Space.l),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.l),
                ) {
                    for (item in items) {
                        MessageContent(item, user = false, boxed = true) { targetMsg ->
                            ReplyActionFooter(item, targetMsg, streaming = false, usage = usageMap[item.id])
                        }
                    }
                }
                MessageMenuSheet(
                    menu = menu,
                    writes = true,
                    onQuote = {},
                    onEdit = {},
                    onContext = {},
                    onForward = null,
                    onNotice = {},
                    onFork = {},
                )
            }
        }
    }

    @Test
    fun foreignReplyShowsButtonSameLangHidesButtonAndOffersMenuFallback() {
        val foreignBlocks = listOf(ReplyTranslationBlock("b1", "paragraph", "", foreignItem.text!!))
        val sameBlocks = listOf(ReplyTranslationBlock("s1", "paragraph", "", sameLangItem.text!!))
        val transport = object : TranslationTransport {
            override suspend fun translate(texts: List<String>, target: String) = texts
            override suspend fun translateMail(account: String, uid: Long, mailbox: String, target: String) =
                MailTranslation("", "")

            override suspend fun startReplyTranslation(text: String, target: String): ReplyTranslationAnswer {
                val isForeign = text == foreignItem.text
                val blocks = if (isForeign) foreignBlocks else sameBlocks
                val translated = if (isForeign) {
                    "I reorganized the settings layout and moved frequently used options to the top."
                } else {
                    "Forced translation of English reply."
                }
                return ReplyTranslationAnswer(
                    id = if (isForeign) "job-f" else "job-s",
                    next = 3,
                    events = listOf(
                        ReplyTranslationEvent(type = "start", target = target, blocks = blocks, suffix = ""),
                        ReplyTranslationEvent(type = "end", id = blocks.single().id, text = translated),
                        ReplyTranslationEvent(type = "done"),
                    ),
                )
            }

            override suspend fun pollReplyTranslation(id: String, after: Int) =
                ReplyTranslationAnswer(id = id, events = listOf(ReplyTranslationEvent(type = "done")), next = after)

            override suspend fun cancelReplyTranslation(id: String) = Unit
        }

        rule.setContent {
            Harness(
                items = listOf(intermediateItem, foreignItem, sameLangItem, unknownLangItem),
                finishedAnswers = setOf(foreignItem.id, sameLangItem.id, unknownLangItem.id),
                transport = transport,
                uiLocaleTag = "en",
                target = "en",
            )
        }
        rule.waitForIdle()

        // Non-final assistant item in the exchange never shows Translate.
        rule.onNodeWithTag("reply-action-${intermediateItem.id}-translate").assertDoesNotExist()
        // Foreign reply and unknown-lang reply show inline Translate button.
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${unknownLangItem.id}-translate").assertIsDisplayed()
        // Same-language reply hides the inline Translate button.
        rule.onNodeWithTag("reply-action-${sameLangItem.id}-translate").assertDoesNotExist()
        saveShot("01-glass-light-en-visibility.png")

        // Clicking Translate on the foreign reply shows bilingual translation + mode button.
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("I reorganized the settings layout and moved frequently used options to the top.").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate-mode").assertIsDisplayed()
        saveShot("02-glass-light-en-bilingual.png")

        // Switch display mode to Translation only.
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate-mode").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Translation only").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("I reorganized the settings layout and moved frequently used options to the top.").assertIsDisplayed()
        saveShot("03-glass-light-en-translation-only.png")

        // Same-language reply: open overflow menu -> Translate entry is available there!
        rule.onNodeWithTag("reply-action-${sameLangItem.id}-more").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Translate").assertIsDisplayed()
        saveShot("04-glass-light-en-samelang-menu.png")

        // Triggering Translate from the menu brings the inline footer button back!
        rule.onNodeWithText("Translate").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("reply-action-${sameLangItem.id}-translate").assertIsDisplayed()
        rule.onNodeWithText("Forced translation of English reply.").assertIsDisplayed()
    }

    @Test
    fun glassDarkStreamingAndBilingualCapture() {
        val hold = CompletableDeferred<ReplyTranslationAnswer>()
        val blocks = listOf(
            ReplyTranslationBlock("b1", "paragraph", "", foreignItem.text!!),
        )
        val transport = staticTransport(
            blocks = blocks,
            translatedById = mapOf("b1" to "I reorganized the settings layout and moved frequently used options to the top."),
            holdPoll = hold,
        )
        rule.setContent {
            Harness(
                items = listOf(foreignItem, sameLangItem),
                finishedAnswers = setOf(foreignItem.id, sameLangItem.id),
                transport = transport,
                uiLocaleTag = "en",
                target = "en",
                dark = true,
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").performClick()
        rule.waitForIdle()
        // While streaming: Stop icon is shown and partial delta is rendered.
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${sameLangItem.id}-translate").assertDoesNotExist()
        saveShot("05-glass-dark-en-streaming.png")
        hold.complete(
            ReplyTranslationAnswer(
                id = "job-live",
                next = 4,
                events = listOf(
                    ReplyTranslationEvent(
                        type = "end",
                        id = "b1",
                        text = "I reorganized the settings layout and moved frequently used options to the top.",
                    ),
                    ReplyTranslationEvent(type = "done"),
                ),
            ),
        )
        rule.waitForIdle()
        saveShot("06-glass-dark-en-bilingual-done.png")
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h780dp-xhdpi")
    fun chineseUiHidesButtonForChineseReplyAndShowsBilingualForEnglishReply() {
        val enReply = sameLangItem.copy(id = "zh-turn#en")
        val zhReply = Item(
            id = "zh-turn#zh",
            seq = 10,
            ts = "2026-12-14T09:20:00Z",
            role = "assistant",
            kind = "text",
            text = "我把设置页的布局重新整理了一遍，常用的选项放到了最上面。你看看这样是不是更清楚？",
            textLang = "zh",
        )
        val blocks = listOf(ReplyTranslationBlock("e1", "paragraph", "", enReply.text!!))
        val transport = staticTransport(
            blocks = blocks,
            translatedById = mapOf("e1" to "我把你最常用的选项移到了设置页顶部。你看这样是不是更清楚？"),
        )
        rule.setContent {
            Harness(
                items = listOf(enReply, zhReply),
                finishedAnswers = setOf(enReply.id, zhReply.id),
                transport = transport,
                uiLocaleTag = "zh-Hans",
                target = "zh-Hans",
            )
        }
        rule.waitForIdle()

        // English reply shows Translate button in Chinese UI; Chinese reply hides it!
        rule.onNodeWithTag("reply-action-${enReply.id}-translate").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${zhReply.id}-translate").assertDoesNotExist()
        rule.onNodeWithTag("reply-action-${enReply.id}-translate").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("我把你最常用的选项移到了设置页顶部。你看这样是不是更清楚？").assertIsDisplayed()
        saveShot("07-glass-light-zh-bilingual.png")

        // Open Chinese reply overflow menu -> verify localized "翻译" entry exists.
        rule.onNodeWithTag("reply-action-${zhReply.id}-more").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("翻译").assertIsDisplayed()
        saveShot("08-glass-light-zh-samelang-menu.png")
    }

    @Test
    fun translateIsHiddenByDefaultAndAvailableInMenuWhenSetToMore() {
        val blocks = listOf(ReplyTranslationBlock("b1", "paragraph", "", foreignItem.text!!))
        val transport = staticTransport(
            blocks = blocks,
            translatedById = mapOf("b1" to "Reorganized settings."),
        )
        val visibility = androidx.compose.runtime.mutableStateOf<UIPlacementVisibility?>(null)
        val menu = MessageMenuState().apply { quote = {}; fork = {} }
        rule.setContent {
            Harness(
                items = listOf(foreignItem),
                finishedAnswers = setOf(foreignItem.id),
                transport = transport,
                uiLocaleTag = "en",
                target = "en",
                translateVisibility = visibility.value,
                menu = menu,
            )
        }
        rule.waitForIdle()

        // Default / older-hub fallback keeps newly supported Translate hidden (#28869).
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertDoesNotExist()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-more").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Translate").assertDoesNotExist()

        // Opting into More keeps the footer unchanged while idle and exposes Translate in the overflow menu.
        rule.runOnIdle {
            menu.close()
            visibility.value = UIPlacementVisibility.More
        }
        rule.waitForIdle()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertDoesNotExist()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate-mode").assertDoesNotExist()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-more").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Translate").assertIsDisplayed().performClick()
        rule.waitForIdle()

        // While translation is active/shown in More mode, footer temporarily surfaces toggle and mode controls.
        rule.onNodeWithText("Reorganized settings.").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertIsDisplayed()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate-mode").assertIsDisplayed()

        // Switching back to original hides the temporary inline controls again in More mode.
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate").assertDoesNotExist()
        rule.onNodeWithTag("reply-action-${foreignItem.id}-translate-mode").assertDoesNotExist()
    }
}
