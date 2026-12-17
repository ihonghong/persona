package persona.spacepro.state

import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.voice.VoiceOrbState as RecognitionState

/**
 * Narrow immutable projections for Space Pro companion windows (Wave 3).
 *
 * Companion windows collect `controller.state.map(::slice).distinctUntilChanged()` so high-frequency
 * terminal frames (15–30 Hz), composer keystrokes, or unrelated session updates never trigger recomposition
 * across sibling spatial windows.
 */
internal data class OverviewWindowSlice(
    val connected: Boolean,
    val machines: List<Machine>,
    val sessions: List<Session>,
    val todos: List<Todo>,
    val tokenUsage: TokenUsageSummary,
    val machineLoads: Map<String, MetricSample>,
    val needsYouCount: Int,
    val loading: Boolean,
    val selectedLanguageTag: String,
)

internal fun SpatialUiState.toOverviewWindowSlice(): OverviewWindowSlice = OverviewWindowSlice(
    connected = workspaceMode != WorkspaceMode.Unpaired,
    machines = machines,
    sessions = sessions,
    todos = hubParity.todos,
    tokenUsage = hubParity.tokenUsage,
    machineLoads = hubParity.machineLoads,
    needsYouCount = needsYouCount,
    loading = hubParity.loading,
    selectedLanguageTag = selectedLanguageTag,
)

internal data class RemoteScreenWindowSlice(
    val target: RemoteScreenTarget?,
    val hasCredentials: Boolean,
    val machinesEmpty: Boolean,
    val selectedLanguageTag: String,
)

internal fun SpatialUiState.toRemoteScreenWindowSlice(boundMachineId: String?): RemoteScreenWindowSlice =
    RemoteScreenWindowSlice(
        target = if (boundMachineId != null) remoteScreenTargetFor(boundMachineId) else remoteScreenTarget,
        hasCredentials = remoteScreenCredentials != null,
        machinesEmpty = machines.isEmpty(),
        selectedLanguageTag = selectedLanguageTag,
    )

internal data class VoiceOrbWindowSlice(
    val voiceState: VoiceOrbState,
    val voiceOrb: RecognitionState,
    val selectedLanguageTag: String,
)

internal fun SpatialUiState.toVoiceOrbWindowSlice(): VoiceOrbWindowSlice = VoiceOrbWindowSlice(
    voiceState = voiceState,
    voiceOrb = voiceOrb,
    selectedLanguageTag = selectedLanguageTag,
)

/**
 * Strictly session-scoped projection for a single detached Agent window (`persona_agent_window`).
 * Changes in any other session's terminal output, items, drafts, photos, or hub parity leave this slice equal.
 */
internal data class DetachedAgentWindowSlice(
    val targetKey: SessionKey?,
    val workspaceMode: WorkspaceMode,
    val selectedLanguageTag: String,
    val hubFeatures: Set<String>,
    val session: Session?,
    val computer: Machine?,
    val bannerNotice: String?,
    val approvalReceipt: SpatialApprovalReceipt?,
    val pendingForSession: List<Interaction>,
    val reviewedPlanIds: Set<String>,
    val resolvingInteractionIds: Set<String>,
    val interactionAckResetGenerations: Map<String, Int>,
    val sessionReview: SpatialSessionReviewState?,
    val items: List<Item>,
    val itemsLoad: SessionItemsLoadState?,
    val optimisticMessages: List<OptimisticMessage>,
    val draft: String,
    val pendingPhotos: List<PendingPhoto>,
    val sendingPhotos: List<PendingPhoto>,
    val photoNotice: PhotoFailure?,
    val expandedToolGroups: Set<String>,
    val activeDictationForSession: Boolean,
    val voiceStateForSession: VoiceOrbState?,
    val terminalSnapshot: TerminalSnapshot?,
) {
    /** Builds a minimal [SpatialUiState] view containing strictly this window's scoped fields. */
    fun toScopedUiState(): SpatialUiState {
        val key = targetKey
        return SpatialUiState(
            workspaceMode = workspaceMode,
            selectedLanguageTag = selectedLanguageTag,
            hubFeatures = hubFeatures,
            machines = listOfNotNull(computer),
            sessions = listOfNotNull(session),
            pendingInteractions = pendingForSession,
            reviewedPlanIds = reviewedPlanIds,
            resolvingInteractionIds = resolvingInteractionIds,
            interactionAckResetGenerations = interactionAckResetGenerations,
            sessionReviews = if (key != null && sessionReview != null) mapOf(key to sessionReview) else emptyMap(),
            itemsBySession = if (key != null && items.isNotEmpty()) mapOf(key to items) else emptyMap(),
            itemsLoadBySession = if (key != null && itemsLoad != null) mapOf(key to itemsLoad) else emptyMap(),
            optimisticMessages = if (key != null && optimisticMessages.isNotEmpty()) mapOf(key to optimisticMessages) else emptyMap(),
            drafts = if (key != null && draft.isNotEmpty()) mapOf(key to draft) else emptyMap(),
            pendingPhotos = if (key != null && pendingPhotos.isNotEmpty()) mapOf(key to pendingPhotos) else emptyMap(),
            sendingPhotos = if (key != null && sendingPhotos.isNotEmpty()) mapOf(key to sendingPhotos) else emptyMap(),
            photoNotice = photoNotice,
            expandedToolGroups = expandedToolGroups,
            activeDictationSessionKey = if (activeDictationForSession) key else null,
            voiceState = voiceStateForSession ?: VoiceOrbState(),
            terminalSnapshots = if (key != null && terminalSnapshot != null) mapOf(key to terminalSnapshot) else emptyMap(),
            bannerNotice = bannerNotice,
            approvalReceipt = approvalReceipt,
        )
    }
}

internal fun SpatialUiState.toDetachedAgentWindowSlice(targetKey: SessionKey?): DetachedAgentWindowSlice {
    val session = targetKey?.let { key -> sessions.firstOrNull { it.key == key } }
    val computer = session?.let { s -> machines.firstOrNull { it.id == s.machineId } }
    val pending = if (targetKey != null) actionableInteractions.filter { it.sessionKey == targetKey } else emptyList()
    val pendingIds = pending.mapTo(HashSet(pending.size)) { it.id }
    val pendingOccurrenceKeys = pending.mapTo(HashSet(pending.size)) {
        persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(it)
    }
    val dictatingHere = targetKey != null && activeDictationSessionKey == targetKey
    val scopedReceipt = approvalReceipt?.takeIf { targetKey != null && it.sessionKey == targetKey }
    return DetachedAgentWindowSlice(
        targetKey = targetKey,
        workspaceMode = workspaceMode,
        selectedLanguageTag = selectedLanguageTag,
        hubFeatures = hubFeatures,
        session = session,
        computer = computer,
        bannerNotice = bannerNotice,
        approvalReceipt = scopedReceipt,
        pendingForSession = pending,
        reviewedPlanIds = if (pendingIds.isEmpty()) emptySet() else reviewedPlanIds.intersect(pendingIds),
        resolvingInteractionIds = if (pendingIds.isEmpty()) {
            emptySet()
        } else {
            resolvingInteractionIds.filterTo(HashSet()) { key ->
                key in pendingOccurrenceKeys || key in pendingIds
            }
        },
        interactionAckResetGenerations = if (pendingIds.isEmpty()) {
            emptyMap()
        } else {
            interactionAckResetGenerations.filterKeys { key ->
                key in pendingOccurrenceKeys || key in pendingIds
            }
        },
        sessionReview = targetKey?.let { sessionReviews[it] },
        items = targetKey?.let { itemsBySession[it] }.orEmpty(),
        itemsLoad = targetKey?.let { itemsLoadBySession[it] },
        optimisticMessages = targetKey?.let { optimisticMessages[it] }.orEmpty(),
        draft = targetKey?.let { drafts[it] }.orEmpty(),
        pendingPhotos = targetKey?.let { pendingPhotos[it] }.orEmpty(),
        sendingPhotos = targetKey?.let { sendingPhotos[it] }.orEmpty(),
        photoNotice = photoNotice,
        expandedToolGroups = expandedToolGroups,
        activeDictationForSession = dictatingHere,
        voiceStateForSession = if (dictatingHere) voiceState else null,
        terminalSnapshot = targetKey?.let { terminalSnapshots[it] },
    )
}
