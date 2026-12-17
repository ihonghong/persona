package persona.feature.chat

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import android.content.res.Resources
import androidx.compose.runtime.MutableState
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import persona.core.moduleapi.SecondaryAction
import persona.core.contracts.Session
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.UndeliveredReason
import persona.core.contracts.api.ChatActions
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.operationFeedback
import persona.core.designsystem.resolve
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.deliverySecondsLeft
import persona.core.domain.deliverySummary

private const val BANNER_EXPIRED_LINES = 3
private const val DELIVERY_CLOCK_TICK_MILLIS = 1_000L

/** Live wall clock for delivery countdowns; ticks every second only while [active]. */
@Composable
internal fun rememberDeliveryNow(active: Boolean): Long {
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(active) {
        if (!active) return@LaunchedEffect
        now = System.currentTimeMillis()
        while (true) {
            delay(DELIVERY_CLOCK_TICK_MILLIS)
            now = System.currentTimeMillis()
        }
    }
    return now
}

/**
 * Over the composer while a logical conversation holds input that has not gone in (#17436, web `DeliveryBanner`):
 * the input awaiting its receipt with live countdown, how many wait behind it, and expired inputs with Resend / Ignore.
 * Draws nothing for legacy kept or offline-Agent held messages whose bubbles already carry their status.
 */
@Composable
internal fun ChatDeliveryBanner(
    messages: List<UndeliveredMessage>,
    busyIds: Set<String>,
    canSend: Boolean,
    onAction: ((UndeliveredMessage, DeliveryAction) -> Unit)?,
    modifier: Modifier = Modifier,
    nowMillis: Long? = null,
) {
    val summary = remember(messages) { deliverySummary(messages) }
    if (!summary.hasAny) return
    val tickedNow = rememberDeliveryNow(nowMillis == null && summary.head != null)
    val effectiveNow = nowMillis ?: tickedNow
    val head = summary.head
    val statusText = when {
        head != null -> {
            val left = deliverySecondsLeft(head.deadline, effectiveNow) ?: 0
            val primary = if (left > 0) stringResource(R.string.chat_delivery_banner_awaiting, left)
            else stringResource(R.string.chat_delivery_banner_awaiting_now)
            if (head.behind > 0) {
                stringResource(
                    R.string.chat_delivery_banner_joined,
                    primary,
                    pluralStringResource(R.plurals.chat_delivery_banner_behind, head.behind, head.behind),
                )
            } else primary
        }
        summary.waiting > 0 -> pluralStringResource(R.plurals.chat_delivery_banner_queued, summary.waiting, summary.waiting)
        else -> null
    }
    val shownExpired = remember(summary.expired) { summary.expired.take(BANNER_EXPIRED_LINES) }
    val moreExpired = (summary.expired.size - shownExpired.size).coerceAtLeast(0)
    JCard(modifier.fillMaxWidth().testTag("chat-delivery-banner"), padding = Tokens.Space.m) {
        Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            if (statusText != null) {
                Text(
                    statusText,
                    modifier = Modifier.testTag("chat-delivery-banner-status").semantics { liveRegion = LiveRegionMode.Polite },
                    style = PersonaTheme.type.caption,
                    color = PersonaTheme.palette.cautionText,
                )
            }
            summary.backgroundBlocked?.let { blocked ->
                DeliveryBannerBackgroundBlockedSection(
                    message = blocked,
                    busy = blocked.id in busyIds,
                    canSend = canSend,
                    onAction = onAction,
                )
            }
            if (summary.expired.isNotEmpty()) {
                Column(
                    Modifier.fillMaxWidth().testTag("chat-delivery-banner-expired"),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    Text(
                        pluralStringResource(R.plurals.chat_delivery_banner_expired, summary.expired.size, summary.expired.size),
                        modifier = Modifier.semantics { liveRegion = LiveRegionMode.Assertive },
                        style = PersonaTheme.type.caption,
                        color = PersonaTheme.palette.danger.text,
                    )
                    shownExpired.forEach { message ->
                        DeliveryBannerExpiredRow(
                            message = message,
                            busy = message.id in busyIds,
                            canSend = canSend,
                            onAction = onAction,
                        )
                    }
                    if (moreExpired > 0) {
                        Text(
                            pluralStringResource(R.plurals.chat_delivery_banner_expired_more, moreExpired, moreExpired),
                            style = PersonaTheme.type.caption,
                            color = PersonaTheme.palette.ink3,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun DeliveryBannerExpiredRow(
    message: UndeliveredMessage,
    busy: Boolean,
    canSend: Boolean,
    onAction: ((UndeliveredMessage, DeliveryAction) -> Unit)?,
) {
    val preview = message.text.trim().ifBlank {
        if (message.images > 0) stringResource(R.string.chat_undelivered_images, message.images) else ""
    }
    Row(
        Modifier.fillMaxWidth().testTag("chat-delivery-expired-${message.id}"),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(
            preview,
            modifier = Modifier.weight(1f),
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (onAction != null && message.canRetry && canSend) {
            JButton(
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                text = stringResource(R.string.chat_undelivered_resend),
                onClick = { onAction(message, DeliveryAction.Retry) },
                enabled = !busy,
            )
        }
        if (onAction != null) {
            JButton(
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                text = stringResource(R.string.chat_undelivered_ignore),
                onClick = { onAction(message, DeliveryAction.Delete) },
                enabled = !busy,
            )
        }
    }
}

@Composable
private fun DeliveryBannerBackgroundBlockedSection(
    message: UndeliveredMessage,
    busy: Boolean,
    canSend: Boolean,
    onAction: ((UndeliveredMessage, DeliveryAction) -> Unit)?,
) {
    Column(
        Modifier.fillMaxWidth().testTag("chat-delivery-banner-background-blocked"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Text(
            backgroundBlockerStatusText(message),
            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
            style = PersonaTheme.type.caption,
            color = PersonaTheme.palette.cautionText,
        )
        val placement = currentConversationShell().delivery
        if (onAction != null && DeliveryAction.StopBackgroundAndSend.available(canSend) &&
            placement.pinned(SecondaryAction.StopBackgroundAndSend)
        ) {
            JButton(
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                text = stringResource(R.string.chat_undelivered_stop_background_and_send),
                onClick = { onAction(message, DeliveryAction.StopBackgroundAndSend) },
                enabled = !busy,
                modifier = Modifier.testTag("chat-delivery-stop-background-${message.id}"),
            )
        }
    }
}

/** Runs Retry/Resend, Delete/Ignore, or StopBackgroundAndSend for one undelivered message with optimistic edit and authoritative reload. */
internal fun runUndeliveredAction(
    session: Session?,
    service: ChatActions?,
    message: UndeliveredMessage,
    action: DeliveryAction,
    scope: CoroutineScope,
    res: Resources,
    feedback: AppFeedback?,
    busyState: MutableState<Set<String>>,
    editsState: MutableState<Map<String, UndeliveredEdit>>,
    refreshDetail: suspend () -> Unit,
    refreshSessions: suspend () -> Unit,
    onNotice: (String) -> Unit,
) {
    val target = session ?: return
    service ?: return
    if (action !in setOf(DeliveryAction.Retry, DeliveryAction.Delete, DeliveryAction.StopBackgroundAndSend)) return
    if (message.id in busyState.value) return
    val before = editsState.value[message.id]?.before ?: message
    busyState.value = busyState.value + message.id
    scope.launch {
        try {
            when (action) {
                DeliveryAction.Retry -> {
                    service.retryUndelivered(target, message.id)
                    editsState.value = editsState.value + (message.id to UndeliveredEdit(before, message.copy(
                        state = "waiting",
                        attempts = 0,
                        nextAt = null,
                        error = null,
                        reason = if (message.isReceiptExpired) UndeliveredReason.QUEUED else message.reason,
                        deadline = if (message.isReceiptExpired) null else message.deadline,
                    )))
                }
                DeliveryAction.Delete -> {
                    service.deleteUndelivered(target, message.id)
                    editsState.value = editsState.value + (message.id to UndeliveredEdit(before, null))
                }
                DeliveryAction.StopBackgroundAndSend -> {
                    service.stopBackgroundAndSendUndelivered(target, message.id)
                    val cleared = buildMap {
                        putAll(editsState.value)
                        val affected = buildList {
                            add(message)
                            target.undelivered.orEmpty().forEach { row ->
                                if (row.id != message.id && row.isBackgroundBlocked) add(row)
                            }
                        }
                        for (row in affected) {
                            val original = editsState.value[row.id]?.before ?: row
                            put(
                                row.id,
                                UndeliveredEdit(
                                    before = original,
                                    shown = row.copy(
                                        state = "waiting",
                                        blocker = null,
                                        backgroundTasks = emptyList(),
                                        backgroundTasksCount = 0,
                                        error = null,
                                    ),
                                ),
                            )
                        }
                    }
                    editsState.value = cleared
                }
                else -> return@launch
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            if (feedback?.failure(e) != true) {
                onNotice(res.getString(R.string.chat_undelivered_action_failed, operationFeedback(e).text.resolve(res)))
            }
        } finally {
            try {
                // Summary rows omit undelivered. Reload the complete row even when rev and receipts are unchanged.
                try { refreshDetail() } catch (e: CancellationException) { throw e } catch (_: Exception) { }
                try { refreshSessions() } catch (e: CancellationException) { throw e } catch (_: Exception) { }
            } finally {
                busyState.value = busyState.value - message.id
            }
        }
    }
}
