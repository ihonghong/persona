package persona.spacepro.state

import persona.core.contracts.AssistantSettingsChangedEvent
import persona.core.contracts.CountsEvent
import persona.core.contracts.DirectionsEvent
import persona.core.contracts.ExtensionOperationEvent
import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.PersonaSessionFilterEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.SubscriptionEvent
import persona.core.contracts.TodoSendStateEvent

/** Coalesced background refresh requested by content-free invalidation [ServerEvent]s. */
internal enum class ServerEventRefreshSignal {
    None,
    LiveSnapshot,
    HubParity,
}

/**
 * Pure Kotlin projections for real-time [ServerEvent] frames (Wave 3).
 * Keeps state transitions deterministic, side-effect-free, and directly property-testable on the JVM.
 */
internal object SpatialServerEventProjection {
    /** Replaces the matching session row in-place (preserving visual order) or appends when newly created. */
    fun upsertSessionRow(sessions: List<Session>, row: Session): List<Session> {
        val idx = sessions.indexOfFirst { it.key == row.key }
        if (idx < 0) return sessions + row
        if (sessions[idx] == row) return sessions
        return sessions.toMutableList().apply { set(idx, row) }
    }

    /**
     * Applies a hub-owned `message_send_state` receipt to the matching optimistic bubble (Principle 7).
     * Never resurrects dropped messages and never falsely marks `"unknown"` as delivered.
     */
    fun applyMessageSendState(
        optimisticMessages: Map<SessionKey, List<OptimisticMessage>>,
        event: MessageSendStateEvent,
    ): Map<SessionKey, List<OptimisticMessage>> {
        if (event.clientMessageId.isBlank()) return optimisticMessages
        val key = SessionKey(event.machineId, event.sessionId)
        val existing = optimisticMessages[key] ?: return optimisticMessages
        val idx = existing.indexOfFirst { it.clientMessageId == event.clientMessageId }
        if (idx < 0) return optimisticMessages
        val current = existing[idx]
        val updated = when (event.state.trim().lowercase()) {
            "delivered", "kept" -> current.copy(status = OptimisticStatus.Delivered, error = null)
            "processing" -> current.copy(status = OptimisticStatus.Processing, error = null)
            "failed" -> current.copy(status = OptimisticStatus.Failed, error = current.error ?: "not_sent")
            "unknown" -> current
            else -> current
        }
        if (updated == current) return optimisticMessages
        val nextList = existing.toMutableList().apply { set(idx, updated) }
        return optimisticMessages + (key to nextList)
    }

    /**
     * Reconciles a `todo_send_state` settlement: terminal states (`delivered`, `failed`) release the in-flight
     * mutation lock for [TodoSendStateEvent.todoId] and request a coalesced parity refresh so hub state stays authoritative.
     */
    fun applyTodoSendState(
        mutatingTodoIds: Set<String>,
        event: TodoSendStateEvent,
    ): Pair<Set<String>, Boolean> {
        val id = event.todoId.trim()
        if (id.isEmpty()) return mutatingTodoIds to false
        return when (event.state.trim().lowercase()) {
            "delivered", "failed" -> (mutatingTodoIds - id) to true
            else -> mutatingTodoIds to false
        }
    }

    /** Bumps acknowledgement reset generation for every matching pending occurrence when re-answered elsewhere. */
    fun applyInteractionReanswered(
        state: SpatialUiState,
        event: InteractionReansweredEvent,
    ): SpatialUiState {
        val id = event.id.trim()
        if (id.isEmpty()) return state
        val matching = state.pendingInteractions.filter { it.id == id }
        if (matching.isEmpty()) return state
        val updated = state.interactionAckResetGenerations.toMutableMap()
        for (interaction in matching) {
            val key = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(interaction)
            updated[key] = (updated[key] ?: 0) + 1
        }
        return state.copy(interactionAckResetGenerations = updated)
    }

    /** Classifies content-free invalidation events into coalesced Hub refresh triggers. */
    fun classifyRefreshSignal(event: ServerEvent): ServerEventRefreshSignal = when (event) {
        is SessionsListEvent,
        is PersonaSessionFilterEvent,
        -> ServerEventRefreshSignal.LiveSnapshot

        is CountsEvent -> if (event.view != null) ServerEventRefreshSignal.HubParity else ServerEventRefreshSignal.None
        is DirectionsEvent,
        is ExtensionOperationEvent,
        is SubscriptionEvent,
        -> ServerEventRefreshSignal.HubParity

        is ExtensionUiEvent -> if (event.invalidate) ServerEventRefreshSignal.HubParity else ServerEventRefreshSignal.None
        is AssistantSettingsChangedEvent -> if (!event.isSidebarUpdate) ServerEventRefreshSignal.HubParity else ServerEventRefreshSignal.None
        else -> ServerEventRefreshSignal.None
    }
}
