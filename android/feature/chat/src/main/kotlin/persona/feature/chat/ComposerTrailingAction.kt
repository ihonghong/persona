package persona.feature.chat

import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import persona.core.designsystem.BlockedSendButton
import persona.core.designsystem.ComposerAction
import persona.core.designsystem.ComposerActionSlot
import persona.core.designsystem.Haptic
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SendKind
import persona.core.designsystem.Tokens
import persona.core.designsystem.rememberHaptics
import persona.core.moduleapi.ComposerStarterAction

/**
 * Trailing controls of [ChatComposer]: optional dictation microphone, an optional module-contributed trailing
 * action (for example a voice-call starter button), and Send / Stop / BlockedSend.
 * Only the microphone takes a position from the optional toolbar. Draft and run state own the primary action.
 */
@Composable
internal fun RowScope.ComposerTrailingControls(
    micInTrailingSlot: Boolean,
    micVisible: Boolean,
    dictate: DictationControl?,
    enabled: Boolean,
    sending: Boolean,
    hasContent: Boolean,
    working: Boolean,
    canInterrupt: Boolean,
    canSend: Boolean,
    interruptPending: Boolean,
    hasService: Boolean,
    compactShell: Boolean,
    blockedLabel: String?,
    onBlocked: () -> Unit,
    onSend: () -> Unit,
    onStop: () -> Unit,
    trailingAction: ComposerStarterAction?,
) {
    if (micInTrailingSlot) {
        DictationMic(requireNotNull(dictate), stringResource(R.string.chat_composer_dictate), enabled = !sending)
    }
    if (blockedLabel != null && enabled) {
        BlockedSendButton(blockedLabel, onBlocked)
        return
    }
    val activeAction = trailingAction?.takeIf { enabled && !sending && dictate?.active != true }
    val primaryActionInPlace = activeAction != null && activeAction.primary && !hasContent && !working
    if (activeAction != null && !primaryActionInPlace) {
        ComposerModuleTrailingButton(activeAction, primary = false)
    }
    if (primaryActionInPlace) {
        ComposerModuleTrailingButton(activeAction, primary = true)
    } else {
        ComposerActionSlot(
            when {
                hasContent && (!compactShell || enabled) -> ComposerAction(SendKind.Send, enabled = canSend, loading = sending)
                working && canInterrupt && (!compactShell || enabled) ->
                    ComposerAction(SendKind.Stop, enabled = !sending && !interruptPending && hasService)
                !micVisible && (!compactShell || enabled && sending) -> ComposerAction(SendKind.Send, enabled = false, loading = sending)
                else -> null
            },
            onSend = onSend,
            onStop = onStop,
        )
    }
}

/**
 * Module-contributed trailing button in the composer. When [primary] is true, it occupies the primary
 * round action slot with the theme's action fill; otherwise it renders as a plain [JIconButton].
 */
@Composable
private fun ComposerModuleTrailingButton(
    action: ComposerStarterAction,
    primary: Boolean,
) {
    val tagModifier = action.testTag?.let { Modifier.testTag(it) } ?: Modifier
    if (!primary) {
        JIconButton(
            icon = action.icon,
            contentDescription = action.label,
            onClick = action.onClick,
            modifier = tagModifier,
        )
        return
    }
    val palette = PersonaTheme.palette
    val haptics = rememberHaptics()
    val interaction = remember { MutableInteractionSource() }
    Box(
        modifier = tagModifier
            .size(Tokens.MinTouch.android)
            .clickable(
                interactionSource = interaction,
                indication = LocalIndication.current,
                role = Role.Button,
                onClick = {
                    haptics(Haptic.Tap)
                    action.onClick()
                },
            )
            .semantics { contentDescription = action.label },
        contentAlignment = Alignment.Center,
    ) {
        Box(
            modifier = Modifier
                .size(Tokens.Size.slimBar)
                .clip(CircleShape)
                .background(palette.action),
            contentAlignment = Alignment.Center,
        ) {
            JIcon(action.icon, null, size = Tokens.Size.iconXS, tint = palette.onAction)
        }
    }
}
