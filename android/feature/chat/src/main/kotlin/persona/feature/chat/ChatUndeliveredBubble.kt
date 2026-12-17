package persona.feature.chat

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import persona.core.moduleapi.SecondaryAction
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.UndeliveredReason
import persona.core.designsystem.JAction
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JIcon
import persona.core.designsystem.JMenu
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.deliverySecondsLeft

/**
 * An owner message the assistant keeps after it could not go in (Session.undelivered):
 * - Traditional kept messages: failed-outbox look, Delete always and Retry after giving up.
 * - Background-task-blocked queued messages (`blocker == "background_tasks"`, #25145): caution tone with the
 *   hub-localized blocker reason and an explicit owner action to stop background tasks and send.
 * - Logical conversation delivery queue inputs (`reason` set, #17436): localized queue/awaiting status with live
 *   countdown while awaiting receipt (no Delete while on its way), and Resend / Ignore once `receipt_expired`.
 */
@Composable
internal fun UndeliveredBubble(
    message: UndeliveredMessage,
    glass: Boolean,
    busy: Boolean,
    canSend: Boolean,
    onAction: ((DeliveryAction) -> Unit)?,
    nowMillis: Long? = null,
) {
    val failed = message.gaveUp
    val backgroundBlocked = message.isBackgroundBlocked
    val queued = message.isQueued && !backgroundBlocked
    val expired = message.isReceiptExpired
    // A blocked message cannot use Retry. Its inline recovery stays available in every layout.
    val canStopBackground = backgroundBlocked && DeliveryAction.StopBackgroundAndSend.available(canSend)
    val canRetry = message.canRetry && DeliveryAction.Retry.available(canSend)
    val canDelete = message.canDelete
    val tickedNow = rememberDeliveryNow(nowMillis == null && message.isAwaitingReceipt)
    val effectiveNow = nowMillis ?: tickedNow
    val status = undeliveredStatusText(message, failed, effectiveNow)
    val stopBackgroundLabel = stringResource(R.string.chat_undelivered_stop_background_and_send)
    val retryLabel = stringResource(if (expired) R.string.chat_undelivered_resend else R.string.chat_delivery_retry)
    val deleteLabel = stringResource(if (expired) R.string.chat_undelivered_ignore else R.string.chat_delivery_delete)
    val spoken = when {
        expired && canRetry && onAction != null -> stringResource(R.string.chat_undelivered_expired_spoken)
        backgroundBlocked || message.hasDeliveryReason || queued -> status
        !failed -> stringResource(R.string.chat_undelivered_waiting_spoken)
        canRetry && onAction != null -> stringResource(R.string.chat_undelivered_failed_spoken)
        else -> status
    }
    Column(
        Modifier.fillMaxWidth().testTag("undelivered-${message.id}"),
        horizontalAlignment = Alignment.End,
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        UserBubble(
            message.text,
            "undelivered-${message.id}",
            faded = glass,
            leading = if (glass) ({
                UndeliveredMarkButton(
                    failed = failed,
                    queued = queued,
                    backgroundBlocked = backgroundBlocked,
                    canStopBackground = canStopBackground && currentConversationShell().delivery
                        .more(SecondaryAction.StopBackgroundAndSend),
                    canRetry = canRetry,
                    canDelete = canDelete,
                    stopBackgroundLabel = stopBackgroundLabel,
                    retryLabel = retryLabel,
                    deleteLabel = deleteLabel,
                    spoken = spoken,
                    busy = busy,
                    onAction = onAction,
                )
            }) else null,
        )
        Text(
            status,
            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
            style = PersonaTheme.type.caption,
            color = when {
                failed -> PersonaTheme.palette.danger.text
                backgroundBlocked -> PersonaTheme.palette.cautionText
                queued -> PersonaTheme.palette.ink2
                else -> PersonaTheme.palette.cautionText
            },
            textAlign = TextAlign.End,
        )
        message.images.takeIf { it > 0 }?.let { count ->
            Text(
                stringResource(R.string.chat_undelivered_images, count),
                style = PersonaTheme.type.caption,
                color = PersonaTheme.palette.ink2,
                maxLines = 1,
            )
        }
        val showInlineActions = onAction != null && (
            canStopBackground ||
                ((canRetry || canDelete) && (!glass || expired))
            )
        if (showInlineActions) {
            FlowRow(
                Modifier.fillMaxWidth(),
                horizontalArrangement = if (glass) Arrangement.spacedBy(Tokens.Space.s, Alignment.End)
                else Arrangement.spacedBy(Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                if (canStopBackground) {
                    JButton(
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        text = stopBackgroundLabel,
                        onClick = { onAction(DeliveryAction.StopBackgroundAndSend) },
                        enabled = !busy,
                        modifier = Modifier.testTag("undelivered-stop-background-${message.id}"),
                    )
                }
                if (canRetry) {
                    JButton(
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        text = retryLabel,
                        onClick = { onAction(DeliveryAction.Retry) },
                        enabled = !busy,
                    )
                }
                if (canDelete) {
                    JButton(
                        kind = JButtonKind.Secondary,
                        size = JButtonSize.Small,
                        text = deleteLabel,
                        onClick = { onAction(DeliveryAction.Delete) },
                        enabled = !busy,
                    )
                }
            }
        }
    }
}

@Composable
internal fun backgroundBlockerStatusText(message: UndeliveredMessage): String {
    message.error?.takeIf(String::isNotBlank)?.let { return it }
    val tasks = message.backgroundTasks.mapNotNull { it.description.trim().takeIf(String::isNotEmpty) }
    val count = maxOf(message.backgroundTasksCount, message.backgroundTasks.size, 1)
    return if (tasks.isNotEmpty()) {
        pluralStringResource(
            R.plurals.chat_undelivered_background_tasks_fallback,
            count,
            count,
            tasks.take(3).joinToString(", "),
        )
    } else {
        pluralStringResource(
            R.plurals.chat_undelivered_background_tasks_fallback_no_desc,
            count,
            count,
        )
    }
}

@Composable
internal fun undeliveredStatusText(message: UndeliveredMessage, failed: Boolean, nowMillis: Long): String {
    if (message.hasDeliveryReason) {
        val base = message.error?.takeIf(String::isNotBlank) ?: when (message.reason) {
            UndeliveredReason.AWAITING_RECEIPT -> stringResource(R.string.chat_undelivered_reason_awaiting_receipt)
            UndeliveredReason.BEHIND_UNCONFIRMED -> stringResource(R.string.chat_undelivered_reason_behind_unconfirmed)
            UndeliveredReason.SWITCH_PENDING -> stringResource(R.string.chat_undelivered_reason_switch_pending)
            UndeliveredReason.RECEIPT_EXPIRED -> stringResource(R.string.chat_undelivered_reason_receipt_expired)
            else -> stringResource(R.string.chat_undelivered_reason_queued)
        }
        val left = if (message.isAwaitingReceipt) deliverySecondsLeft(message.deadline, nowMillis) else null
        return if (left == null) base
        else stringResource(R.string.chat_undelivered_status_with_countdown, base, stringResource(R.string.chat_undelivered_time_left, left))
    }
    if (message.isBackgroundBlocked) {
        return backgroundBlockerStatusText(message)
    }
    if (message.isQueued) {
        return message.error?.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_undelivered_queued_default)
    }
    if (message.deleteOnly && !message.error.isNullOrBlank()) return message.error.orEmpty()
    val reason = message.error?.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_undelivered_default_reason)
    return stringResource(if (failed) R.string.chat_undelivered_failed else R.string.chat_undelivered_waiting, reason)
}

@Composable
private fun UndeliveredMarkButton(
    failed: Boolean,
    queued: Boolean,
    backgroundBlocked: Boolean,
    canStopBackground: Boolean,
    canRetry: Boolean,
    canDelete: Boolean,
    stopBackgroundLabel: String,
    retryLabel: String,
    deleteLabel: String,
    spoken: String,
    busy: Boolean,
    onAction: ((DeliveryAction) -> Unit)?,
) {
    val palette = PersonaTheme.palette
    var open by remember { mutableStateOf(false) }
    val actions = if (onAction == null || busy) emptyList() else buildList {
        if (canStopBackground) add(DeliveryAction.StopBackgroundAndSend)
        if (canRetry) add(DeliveryAction.Retry)
        if (canDelete) add(DeliveryAction.Delete)
    }
    fun labelOf(action: DeliveryAction): String = when (action) {
        DeliveryAction.StopBackgroundAndSend -> stopBackgroundLabel
        DeliveryAction.Retry -> retryLabel
        else -> deleteLabel
    }
    Box(
        Modifier.size(Tokens.MinTouch.android).clip(CircleShape)
            .then(if (actions.isEmpty()) Modifier else Modifier.clickable(role = Role.Button) { open = true })
            .semantics {
                contentDescription = spoken
                if (actions.isNotEmpty()) customActions = actions.map { action ->
                    CustomAccessibilityAction(labelOf(action)) {
                        onAction?.invoke(action); true
                    }
                }
            },
        contentAlignment = Alignment.Center,
    ) {
        JIcon(
            if (failed) PersonaIcons.errorFilled else PersonaIcons.time,
            null,
            size = if (failed) Tokens.Size.iconXS else Tokens.Size.markS,
            tint = when {
                failed -> palette.danger.dot
                backgroundBlocked -> palette.cautionText
                queued -> palette.ink2
                else -> palette.cautionText
            },
            decorative = true,
        )
        if (actions.isNotEmpty()) {
            JMenu(open, { open = false }, actions.map { action ->
                val icon = when (action) {
                    DeliveryAction.StopBackgroundAndSend -> PersonaIcons.interrupt
                    DeliveryAction.Delete -> PersonaIcons.delete
                    else -> PersonaIcons.retry
                }
                JAction(
                    labelOf(action),
                    icon,
                    destructive = action == DeliveryAction.Delete,
                ) {
                    open = false
                    onAction?.invoke(action)
                }
            })
        }
    }
}
