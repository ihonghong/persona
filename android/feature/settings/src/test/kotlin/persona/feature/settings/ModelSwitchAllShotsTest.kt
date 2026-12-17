package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.*
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.ModelRestoreOutcome
import persona.core.contracts.generated.ModelSwitchProfileID
import persona.core.contracts.generated.ModelSwitchTargetID
import persona.core.designsystem.*
import java.io.File

/**
 * Switch all models on Android (docs/assistant/model-config.md "Switch all models"): the entry, the page with a preview,
 * a preview the hub refused with 409 (the catalog is read again, then a new preview goes) and an Undo whose receipt
 * expired, said on the banner with Undo gone. Shots go to build/switch-all-shots (or -Dpersona.shots), light and dark.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
abstract class ModelSwitchAllShotsBase(private val lang: String) {
    @get:Rule val rule = createComposeRule()
    @org.junit.Before fun start() = AssistantManagerChoice.choose("hub", null, "assistant")
    @org.junit.After fun reset() = AssistantManagerChoice.reset()
    private fun out(): File = File(System.getProperty("persona.shots") ?: "build/switch-all-shots").also { it.mkdirs() }

    @Test fun switchAllFlow() {
        var dark by mutableStateOf(false)
        val hub = SwitchAllFakeHub().apply { restoreAnswer = ModelRestoreOutcome.Expired }
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").fillMaxSize().background(PersonaTheme.palette.background)) {
                    ModelConfigurationPage(hub, onBack = {}, onPurpose = { _, _ -> })
                }
            }
        }
        fun capture(part: String) {
            for (night in listOf(false, true)) {
                dark = night
                Snapshot.sendApplyNotifications(); rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "android-switch-all-$part-$lang-${if (night) "dark" else "light"}.png").outputStream().use {
                    bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
            dark = false
            Snapshot.sendApplyNotifications(); rule.waitForIdle()
        }
        // Rows of the lazy list exist only once scrolled to: scroll by item key first.
        fun scrollTo(key: String) { rule.onNode(hasScrollToKeyAction()).performScrollToKey(key); rule.waitForIdle() }
        rule.waitForIdle()
        scrollTo("switch-all")
        rule.onNodeWithTag("switch-all-open").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-source-launcher.claude").performClick()
        hub.revision = "rev-2" // the models changed elsewhere: the first preview is refused
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        scrollTo("error")
        rule.onNodeWithTag("switch-all-error").assertExists()
        capture("conflict")
        scrollTo("option-background")
        rule.onNodeWithTag("switch-all-include-background").assertExists()
        capture("options-background")
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        scrollTo("preview-header")
        capture("preview")
        scrollTo("background-skip-default-kb")
        rule.onNodeWithTag("switch-all-background-skip-kb").assertExists()
        capture("preview-background-kept")
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-apply").assertIsEnabled()
        rule.onNodeWithTag("switch-all-apply").performClick()
        rule.waitForIdle()
        scrollTo("switch-all")
        rule.onNodeWithTag("switch-all-done").assertExists()
        capture("applied")
        rule.onNodeWithText(undoLabel()).performClick()
        rule.waitForIdle()
        scrollTo("switch-all")
        rule.onNodeWithTag("switch-all-undo-error").assertExists()
        rule.onAllNodesWithText(undoLabel()).assertCountEquals(0)
        capture("undo-expired")
    }

    /**
     * The audit's gaps (#30020 follow-up): each source's health and quota, the cross-agent switch with segments off,
     * and the preview's folded list of the conversations that will follow, opened, beside the pinned one it skips.
     */
    @Test fun sourcesAcrossAndConversations() {
        var dark by mutableStateOf(false)
        val hub = SwitchAllFakeHub().apply {
            across = persona.core.contracts.api.ModelFollowAcrossAgents(on = true, segments = false)
            switchAnswer = { request ->
                persona.core.contracts.api.ModelSwitchAllOutcome.Done(switchResult(request.dryRun).copy(
                    conversations = followingPicks,
                    skipped = listOf(persona.core.contracts.generated.ModelSwitchSkipped(persona.core.contracts.generated.ModelSwitchTargetKind.Conversation,
                        ModelSwitchTargetID("pinned-1"), "Budget review", persona.core.contracts.generated.ModelSwitchSkipCode.PinnedConversation, "Pinned")),
                ))
            }
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").fillMaxSize().background(PersonaTheme.palette.background)) { ModelSwitchAllPage(model) {} }
            }
        }
        fun capture(part: String) {
            for (night in listOf(false, true)) {
                dark = night
                Snapshot.sendApplyNotifications(); rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "android-switch-all-$part-$lang-${if (night) "dark" else "light"}.png").outputStream().use {
                    bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
            dark = false
            Snapshot.sendApplyNotifications(); rule.waitForIdle()
        }
        fun scrollTo(key: String) { rule.onNode(hasScrollToKeyAction()).performScrollToKey(key); rule.waitForIdle() }
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-source-launcher.claude").assertTextContains(quotaText(), substring = true)
        rule.onNodeWithTag("switch-all-source-launcher.claude").performClick()
        capture("sources")
        scrollTo("across-needs-segments")
        rule.onNodeWithTag("switch-all-across").assertExists()
        rule.onNodeWithTag("switch-all-across-needs-segments").assertExists()
        capture("across")
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        scrollTo("conversations")
        rule.onNodeWithTag("switch-all-conversation-main-1").assertDoesNotExist()
        rule.onNodeWithTag("switch-all-conversations").performClick()
        rule.waitForIdle()
        scrollTo("conversations")
        rule.onNodeWithTag("switch-all-conversation-main-1").assertExists()
        rule.onNodeWithTag("switch-all-conversation-pinned-1").assertDoesNotExist()
        capture("conversations")
    }

    /** Audit A8 + A14: balanced pool mode with auto-created profile, candidate pool preview, and pick source + legacy fallback. */
    @Test fun balancedPoolAndPickSources() {
        var dark by mutableStateOf(false)
        val hub = SwitchAllFakeHub().apply {
            switchAnswer = { request ->
                persona.core.contracts.api.ModelSwitchAllOutcome.Done(switchResult(request.dryRun).copy(
                    willCreateProfile = true,
                    activeProfileId = ModelSwitchProfileID("balanced"),
                    activeProfileName = "Balanced",
                    changes = listOf(
                        persona.core.contracts.generated.ModelSwitchChange(
                            persona.core.contracts.generated.ModelSwitchTargetKind.Preset,
                            ModelSwitchTargetID("core"), "core",
                            persona.core.contracts.generated.ModelSwitchBinding("launcher.claude", "Claude Code", "claude-old", "high"),
                            persona.core.contracts.generated.ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "xhigh"),
                            afterCandidates = listOf(
                                persona.core.contracts.generated.ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "xhigh"),
                                persona.core.contracts.generated.ModelSwitchBinding("launcher.codex", "Codex", "codex-model", "xhigh"),
                            ),
                            balanced = true,
                        ),
                    ),
                    conversations = followingPicks,
                ))
            }
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").fillMaxSize().background(PersonaTheme.palette.background)) { ModelSwitchAllPage(model) {} }
            }
        }
        fun capture(part: String) {
            for (night in listOf(false, true)) {
                dark = night
                Snapshot.sendApplyNotifications(); rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "android-switch-all-$part-$lang-${if (night) "dark" else "light"}.png").outputStream().use {
                    bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
            dark = false
            Snapshot.sendApplyNotifications(); rule.waitForIdle()
        }
        fun scrollTo(key: String) { rule.onNode(hasScrollToKeyAction()).performScrollToKey(key); rule.waitForIdle() }
        rule.waitForIdle()
        rule.onNodeWithText(balancedModeLabel()).performClick()
        rule.waitForIdle()
        scrollTo("source-launcher.claude")
        rule.onNodeWithTag("switch-all-balanced-source-launcher.claude").performClick()
        rule.waitForIdle()
        scrollTo("source-launcher.codex")
        rule.onNodeWithTag("switch-all-balanced-source-launcher.codex").performClick()
        rule.waitForIdle()
        scrollTo("mode")
        capture("balanced-picker")
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-preview").assertIsEnabled()
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        scrollTo("will-create-profile")
        rule.onNodeWithTag("switch-all-will-create-profile").assertExists()
        scrollTo("change-preset-core")
        rule.onNodeWithTag("switch-all-change-core").assertExists()
        rule.onNodeWithTag("switch-all-balanced-badge-core", useUnmergedTree = true).assertExists()
        capture("balanced-preview")
        scrollTo("conversations")
        rule.onNodeWithTag("switch-all-conversations").performClick()
        rule.waitForIdle()
        scrollTo("conversation-pro-main-1")
        rule.onNodeWithTag("switch-all-conversation-main-1").assert(hasAnyDescendant(hasText(appSourceLabel(), substring = true)))
        capture("balanced-conversations")
    }

    /** Audit A4: "Also replace balanced pools" sub-option under Agent presets, disabled until checked, hidden in balanced mode, and shown in preview. */
    @Test fun replaceBalancedPoolsSubOptionAndPreview() {
        var dark by mutableStateOf(false)
        val hub = SwitchAllFakeHub().apply {
            switchAnswer = { request ->
                val base = switchResult(request.dryRun)
                val changes = if (request.tiersMode == persona.core.contracts.generated.ModelSwitchTiersMode.All) {
                    base.changes + persona.core.contracts.generated.ModelSwitchChange(
                        persona.core.contracts.generated.ModelSwitchTargetKind.Preset,
                        ModelSwitchTargetID("economy"), "economy",
                        persona.core.contracts.generated.ModelSwitchBinding("launcher.codex", "Codex", "codex-model", "low"),
                        persona.core.contracts.generated.ModelSwitchBinding("launcher.claude", "Claude Code", "claude-default", "low"),
                    )
                } else {
                    base.changes
                }
                persona.core.contracts.api.ModelSwitchAllOutcome.Done(base.copy(changes = changes))
            }
        }
        var revision = hub.revision
        val model = ModelSwitchAllModel(hub, { revision }, { revision = hub.catalog().overridesRevision ?: revision })
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").fillMaxSize().background(PersonaTheme.palette.background)) { ModelSwitchAllPage(model) {} }
            }
        }
        fun capture(part: String) {
            for (night in listOf(false, true)) {
                dark = night
                Snapshot.sendApplyNotifications(); rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "android-switch-all-$part-$lang-${if (night) "dark" else "light"}.png").outputStream().use {
                    bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
            dark = false
            Snapshot.sendApplyNotifications(); rule.waitForIdle()
        }
        fun scrollTo(key: String) { rule.onNode(hasScrollToKeyAction()).performScrollToKey(key); rule.waitForIdle() }
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-source-launcher.claude").performClick()
        rule.waitForIdle()
        scrollTo("option-replace-balanced")
        rule.onNodeWithTag("switch-all-replace-balanced-tiers").assertIsNotEnabled()
        rule.onNodeWithTag("switch-all-option-1").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-replace-balanced-tiers").assertIsEnabled()
        rule.onNodeWithTag("switch-all-replace-balanced-tiers").performClick()
        rule.waitForIdle()
        capture("tiers-mode-options")
        scrollTo("actions")
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        scrollTo("replace-balanced-notice")
        rule.onNodeWithTag("switch-all-replace-balanced-notice").assertExists()
        scrollTo("change-preset-economy")
        rule.onNodeWithTag("switch-all-change-economy").assertExists()
        capture("tiers-mode-preview")
        // Balanced mode hides the sub-option.
        scrollTo("mode")
        rule.onNodeWithText(balancedModeLabel()).performClick()
        rule.waitForIdle()
        scrollTo("option-tiers")
        rule.onNodeWithTag("switch-all-replace-balanced-tiers").assertDoesNotExist()
    }

    @Test fun olderManagerRequiresBackgroundSwitchConfirmation() {
        var dark by mutableStateOf(false)
        val hub = SwitchAllFakeHub().apply { backgroundOptInSupported = null }
        val model = ModelSwitchAllModel(hub, { hub.revision }, {})
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Box(Modifier.testTag("shot").fillMaxSize().background(PersonaTheme.palette.background)) { ModelSwitchAllPage(model) {} }
            }
        }
        fun capture() {
            for (night in listOf(false, true)) {
                dark = night
                Snapshot.sendApplyNotifications(); rule.waitForIdle()
                val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
                File(out(), "android-switch-all-legacy-warning-$lang-${if (night) "dark" else "light"}.png").outputStream().use {
                    bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
        }
        rule.waitForIdle()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("legacy-background-warning")
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-include-background").assertDoesNotExist()
        rule.onNodeWithTag("switch-all-legacy-background-warning").assertExists()
        rule.onNodeWithTag("switch-all-legacy-background-confirm").assertIsOff()
        capture()
        rule.onNodeWithTag("switch-all-source-launcher.claude").performClick()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("actions")
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("actions")
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-apply").assertIsNotEnabled()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("option-legacy-background-confirm")
        rule.onNodeWithTag("switch-all-legacy-background-confirm").performClick()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("actions")
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-preview").performClick()
        rule.waitForIdle()
        rule.onNode(hasScrollToKeyAction()).performScrollToKey("actions")
        rule.waitForIdle()
        rule.onNodeWithTag("switch-all-apply").assertIsEnabled()
        rule.onNodeWithTag("switch-all-apply").performClick()
        rule.waitForIdle()
        val requests = hub.requests.map {
            persona.core.contracts.JsonCodec.encodeToString(
                persona.core.contracts.generated.ModelSwitchAllRequest.serializer(), it,
            )
        }
        org.junit.Assert.assertTrue(requests.isNotEmpty())
        org.junit.Assert.assertTrue(requests.all { "include_background" !in it })
    }

    private fun balancedModeLabel() = when (lang) { "ja" -> "バランス使用"; "zh" -> "平衡使用"; else -> "Balanced pool" } // i18n-ignore: the shown label

    private fun appSourceLabel() = when (lang) { "ja" -> "会話で選択"; "zh" -> "在对话里选的"; else -> "Chosen in the conversation" } // i18n-ignore: the shown label

    private fun quotaText() = when (lang) { "ja" -> "残り 62%"; "zh" -> "剩余 62%"; else -> "62% left" } // i18n-ignore: the shown label

    private fun undoLabel() = when (lang) { "ja" -> "元に戻す"; "zh" -> "撤销"; else -> "Undo" } // i18n-ignore: the shown label
}

@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class ModelSwitchAllShotsTest : ModelSwitchAllShotsBase("en")

@Config(sdk = [35], qualifiers = "ja-w390dp-h900dp-xhdpi")
class ModelSwitchAllJapaneseShotsTest : ModelSwitchAllShotsBase("ja")
