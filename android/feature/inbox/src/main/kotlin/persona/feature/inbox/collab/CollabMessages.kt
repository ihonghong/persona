package persona.feature.inbox.collab

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalWindowInfo
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.text.style.TextAlign
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.currentStateAsState
import java.time.Instant
import persona.core.chatlist.ChatList
import persona.core.chatlist.ChatListEffects
import persona.core.chatlist.ChatListState
import persona.core.chatlist.rememberChatListState
import persona.core.contracts.api.CollabDetail
import persona.core.contracts.generated.GroupMessage
import persona.core.contracts.generated.GroupMessageKind
import persona.core.contracts.generated.GroupRunID
import persona.core.contracts.generated.GroupRunStatus
import persona.core.contracts.generated.RunStopReason
import persona.core.contracts.generated.ParticipantKind
import persona.core.designsystem.IncomingBubbleFrame
import persona.core.designsystem.JAvatar
import persona.core.designsystem.JSelectableText
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ReadingContent
import persona.core.designsystem.TimelineMark
import persona.core.designsystem.Tokens
import persona.core.designsystem.UserBubbleFrame
import persona.core.designsystem.currentLocale
import persona.core.designsystem.pagePadding
import persona.feature.inbox.LocalInboxListActive
import persona.feature.inbox.R

/** The Hub returns ascending positions. ChatList anchors the newest row at index zero. */
@Composable
internal fun CollabMessages(
    detail: CollabDetail,
    padding: PaddingValues,
    onRead: (Long) -> Unit,
    header: @Composable () -> Unit,
) {
    val state = key(detail.group.id.raw) { rememberChatListState() }
    val rows = remember(detail.messages) { detail.messages.asReversed() }
    val names = remember(detail.members) { detail.members.associate { it.participantId to it.displayName } }
    val unanswered = remember(detail.runs, rows) { detail.stoppedWithoutVisibleReply() }
    val positions = remember(rows) { rows.associate { it.rowKey to it.position } }
    val keys = remember(positions) { positions.keys.toList() }
    ChatListEffects(state, keys, ready = true, onFreeze = {}, onFollow = {}, loadOlder = {})
    val newest = rows.firstOrNull()?.position ?: 0L
    var previous by remember(state) { mutableLongStateOf(newest) }
    LaunchedEffect(state, newest) {
        // A single refresh can deliver both our message and its first reply.
        if (rows.any { it.position > previous && it.fromOwner }) state.returnToLatest()
        previous = newest
    }
    CollabReadEffect(state, positions, onRead)
    ChatList(
        state, Modifier.fillMaxSize(),
        contentPadding = PaddingValues(start = pagePadding, end = pagePadding,
            top = padding.calculateTopPadding() + Tokens.Space.m, bottom = padding.calculateBottomPadding() + Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs, Alignment.Top),
    ) {
        if (rows.isEmpty()) item("empty") {
            Text(stringResource(R.string.inbox_collab_chat_empty), Modifier.fillMaxWidth().padding(vertical = Tokens.Space.xl),
                textAlign = TextAlign.Center, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        }
        items(rows, key = { it.rowKey }) { row ->
            CollabMessage(row, names[row.senderId], row.kind == GroupMessageKind.System && row.runId?.let(unanswered::contains) == true)
        }
        item("header") { header() }
    }
}

/** Older managers used "completed" for failed dispatches. Only describe the loaded window. */
internal fun CollabDetail.stoppedWithoutVisibleReply(): Set<GroupRunID> {
    val unanswered = runs.asSequence()
        .filter {
            it.status == GroupRunStatus.Stopped && when (it.stopReason) {
                RunStopReason.Completed, RunStopReason.DispatchFailed, RunStopReason.DispatchInterrupted -> true
                else -> false
            }
        }
        .mapTo(mutableSetOf()) { it.id }
    if (unanswered.isNotEmpty()) messages.forEach { message ->
        val reply = message.kind == GroupMessageKind.Statement || message.kind == GroupMessageKind.Handoff
        if (reply && message.senderKind != ParticipantKind.Human && message.returnedAfterTakeover != true &&
            !message.turnId?.raw.isNullOrBlank()) message.runId?.let(unanswered::remove)
    }
    return unanswered
}

private val GroupMessage.rowKey: String get() = "message/${id.raw}"

/** Guardrail events may carry an Agent's sender kind. Owner controls can also produce system messages. */
private val GroupMessage.fromOwner: Boolean
    get() = senderId.raw == "owner" && senderKind == ParticipantKind.Human && kind == GroupMessageKind.Statement

@Composable
private fun CollabReadEffect(state: ChatListState, positions: Map<String, Long>, onRead: (Long) -> Unit) {
    val lifecycle by LocalLifecycleOwner.current.lifecycle.currentStateAsState()
    val active = LocalInboxListActive.current && lifecycle == Lifecycle.State.RESUMED && LocalWindowInfo.current.isWindowFocused
    val report by rememberUpdatedState(onRead)
    val latest by rememberUpdatedState(positions)
    LaunchedEffect(state, active) {
        if (!active) return@LaunchedEffect
        snapshotFlow {
            val list = state.list
            val layout = list.layoutInfo
            // A row under the floating composer or toolbar can still be in visibleItemsInfo.
            val start = layout.viewportStartOffset + layout.beforeContentPadding
            val end = layout.viewportEndOffset - layout.afterContentPadding
            if (!state.restored || state.programmaticScroll || list.isScrollInProgress || layout.viewportSize.width == 0 || start >= end) null
            else layout.visibleItemsInfo.maxOfOrNull { item ->
                val id = item.key as? String ?: return@maxOfOrNull 0L
                if (item.size > 0 && item.offset < end && item.offset + item.size > start) latest[id] ?: 0L else 0L
            }
        }.collect { position -> if (position != null && position > 0) report(position) }
    }
}

@Composable
private fun CollabMessage(row: GroupMessage, memberName: String?, unanswered: Boolean) {
    val locale = currentLocale
    val time = remember(row.createdAt, locale) {
        runCatching { LocalizedFormats.format(Instant.parse(row.createdAt), LocalizedFormats.MONTH_DAY_TIME, locale) }.getOrNull()
    }
    val sender = row.senderName.ifBlank { memberName.orEmpty() }.ifBlank { stringResource(R.string.inbox_collab_chat_member) }
    val notice = when {
        row.returnedAfterTakeover == true -> R.string.inbox_collab_chat_late
        row.kind == GroupMessageKind.System -> R.string.inbox_collab_chat_system
        row.kind == GroupMessageKind.RelayDraft -> R.string.inbox_collab_chat_relay
        row.kind is GroupMessageKind.Unknown -> R.string.inbox_collab_chat_other
        else -> null
    }
    val palette = PersonaTheme.palette
    if (notice != null) {
        Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.s), horizontalAlignment = Alignment.CenterHorizontally) {
            TimelineMark(stringResource(notice))
            Text(row.text, textAlign = TextAlign.Center, style = PersonaTheme.type.caption, color = palette.ink2)
            if (unanswered) Text(stringResource(R.string.inbox_collab_chat_unconfirmed), textAlign = TextAlign.Center,
                style = PersonaTheme.type.caption, color = palette.cautionText)
            if (row.senderId.raw != "system" || time != null) MessageStamp(sender.takeUnless { row.senderId.raw == "system" }, time)
        }
    } else if (row.fromOwner) {
        UserBubbleFrame(footer = { MessageStamp(stringResource(R.string.inbox_collab_chat_you), time) }) {
            CollabBody(row)
        }
    } else {
        IncomingBubbleFrame(
            author = sender,
            avatar = { JAvatar(sender, Modifier.clearAndSetSemantics {}, size = Tokens.Space.xxl) },
            footer = { if (time != null) MessageStamp(null, time) },
        ) { CollabBody(row) }
    }
}

@Composable
private fun MessageStamp(sender: String?, time: String?) {
    Text(listOfNotNull(sender, time).joinToString(" · "), style = PersonaTheme.type.micro, color = PersonaTheme.palette.ink3)
}

@Composable
private fun CollabBody(row: GroupMessage) {
    val label = when (row.kind) {
        GroupMessageKind.Handoff -> R.string.inbox_collab_chat_handoff
        GroupMessageKind.ChairSummary -> R.string.inbox_collab_chat_summary
        else -> null
    }
    if (label != null) Text(stringResource(label), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
    // Group messages are untrusted plain text. Do not fetch links or load remote Markdown images.
    ReadingContent { JSelectableText(row.text, PersonaTheme.type.body, PersonaTheme.palette.ink) }
}
