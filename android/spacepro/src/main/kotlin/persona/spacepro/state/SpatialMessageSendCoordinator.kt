package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.hub.HttpAgentCreationService
import persona.core.hub.HttpAgentOperations
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.R
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import java.util.UUID

/**
 * Coordinates composer message submission, idempotent retry op-IDs, photo-slot rollback,
 * voice prompt dispatch, quick agent launch, and session interrupt actions.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialMessageSendCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val photoCoordinator: SpatialPhotoCoordinator,
    private val onLoadSessionItemsFor: (
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ) -> Unit,
    private val onOpenAgentInSubwindow: (SessionKey, SubwindowTab) -> Unit,
    private val onSendTerminalKeys: (SessionKey, List<String>, String) -> Unit,
) {
    private val retryOpIds = mutableMapOf<SessionKey, Pair<String, String>>()

    /** Clears saved retry operation IDs. Caller MUST hold `runtime.terminalGridsLock`. */
    fun clearRetryOpIdsLocked() {
        retryOpIds.clear()
    }

    /** Exposes tracked retry op-ID count for coordinator invariant tests. */
    internal fun retryOpIdCountForTest(): Int = synchronized(runtime.terminalGridsLock) { retryOpIds.size }

    fun sendMessage(sessionKey: SessionKey, rawText: String) {
        val _ = submitMessage(sessionKey, rawText)
    }

    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String) {
        val _ = submitMessage(sessionKey, prompt, withComposer = false)
    }

    fun dispatchVoicePrompt(prompt: String): Boolean {
        val text = prompt.trim()
        if (text.isEmpty()) return false
        synchronized(runtime.hubStorageLock) {
            val target = state.value.activeAssistantSession?.key
            if (target == null || runtime.activeMessageTransport == null || runtime.activeHubScope == null) {
                state.update { current ->
                    val fillKey = target?.takeIf { current.drafts[it].isNullOrBlank() }
                    current.copy(
                        primaryDestination = PrimaryDestination.Assistant,
                        activeWebDestination = null,
                        drafts = if (fillKey == null) current.drafts else current.drafts + (fillKey to text),
                        voiceState = current.voiceState.copy(status = VoiceCaptureStatus.Idle, isListening = false),
                        voiceOrb = RecognitionState.Unavailable(RecognitionState.Reason.NotConnected),
                        bannerNotice = runtime.appContext?.getString(R.string.spacepro_voice_orb_not_connected),
                    )
                }
                return false
            }
            state.update { it.copy(primaryDestination = PrimaryDestination.Assistant, activeWebDestination = null) }
            return submitMessage(target, text, withComposer = false) == SpatialAppController.SubmitResult.Sent
        }
    }

    fun submitMessage(
        sessionKey: SessionKey,
        rawText: String,
        withComposer: Boolean = true,
    ): SpatialAppController.SubmitResult {
        val words = rawText.trim()
        val hubGen: Long
        val transport: MessageTransport
        val chatTransport: ChatTransport?
        val hubScope: HubScope
        val activeScope: CoroutineScope
        val clientMsgId: String
        val text: String
        val sentPhotos: List<PendingPhoto>
        val sentIds: Set<String>
        synchronized(runtime.hubStorageLock) {
            transport = runtime.activeMessageTransport ?: return SpatialAppController.SubmitResult.NoHub
            hubScope = runtime.activeHubScope ?: return SpatialAppController.SubmitResult.NoHub
            chatTransport = runtime.activeChatTransport
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
            val photos = if (withComposer) state.value.pendingPhotos[sessionKey].orEmpty() else emptyList()
            when (PhotoMessage.canSend(words, photos)) {
                SendGate.Ready -> Unit
                SendGate.Empty -> return SpatialAppController.SubmitResult.NothingToSend
                SendGate.PhotosNotReady -> return SpatialAppController.SubmitResult.PhotosNotReady
            }
            sentPhotos = photos.filter { it.state is PhotoState.Ready }
            sentIds = sentPhotos.map { it.id }.toSet()
            val photoPaths = sentPhotos.mapNotNull { (it.state as? PhotoState.Ready)?.remotePath }
            text = if (photoPaths.isEmpty()) words else PhotoMessage.compose(words, photoPaths, photoCoordinator.photoOnlyWords)

            // Reuse the same opId/clientMessageId when retrying an identical restored draft after NoReceipt/NotSent.
            clientMsgId = synchronized(runtime.terminalGridsLock) {
                val saved = if (withComposer) retryOpIds[sessionKey] else null
                if (saved != null && saved.first == text) {
                    saved.second
                } else {
                    UUID.randomUUID().toString()
                }
            }
            val optimistic = OptimisticMessage(
                clientMessageId = clientMsgId,
                text = PhotoMessage.shown(text).text,
                status = OptimisticStatus.Processing,
                photoPaths = photoPaths,
            )
            // Super Rule 5: immediate local feedback ("Processing") before network scheduling or model output.
            state.update { current ->
                val prevList = current.optimisticMessages[sessionKey].orEmpty()
                    .filterNot { it.clientMessageId == clientMsgId }
                val leftPhotos = current.pendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                current.copy(
                    drafts = if (withComposer) current.drafts + (sessionKey to "") else current.drafts,
                    optimisticMessages = current.optimisticMessages + (sessionKey to (prevList + optimistic)),
                    pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, leftPhotos),
                    sendingPhotos = current.sendingPhotos.withPhotos(
                        sessionKey,
                        current.sendingPhotos[sessionKey].orEmpty() + sentPhotos,
                    ),
                )
            }
        }

        activeScope.launch {
            val result = runCatching {
                transport.send(
                    MessageRequest(
                        scope = hubScope,
                        session = sessionKey,
                        text = text,
                        clientMessageId = clientMsgId,
                        opId = clientMsgId,
                    ),
                )
            }.getOrElse { err ->
                if (err is CancellationException) throw err
                MessageTransportResult.HubError(
                    error = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                    retryable = true,
                )
            }
            var shouldReload = false
            synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope) {
                    sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                    return@launch
                }
                state.update { current ->
                    val left = current.sendingPhotos[sessionKey].orEmpty().filterNot { it.id in sentIds }
                    current.copy(sendingPhotos = current.sendingPhotos.withPhotos(sessionKey, left))
                }
                when (result) {
                    MessageTransportResult.Accepted, MessageTransportResult.Kept -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Delivered) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.Held -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        sentPhotos.forEach { photoCoordinator.deleteLocalPhoto(it) }
                        state.update { current ->
                            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Held) else it
                            }
                            current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
                        }
                        shouldReload = true
                    }
                    MessageTransportResult.NoReceipt, MessageTransportResult.NotSent -> {
                        if (withComposer) synchronized(runtime.terminalGridsLock) { retryOpIds[sessionKey] = text to clientMsgId }
                        val code = if (result == MessageTransportResult.NoReceipt) "no_receipt" else "not_sent"
                        restoreUnsent(sessionKey, clientMsgId, code, words, sentPhotos)
                    }
                    else -> {
                        forgetRetryOpId(sessionKey, withComposer)
                        val reason = (result as? MessageTransportResult.HubError)?.error
                        restoreUnsent(sessionKey, clientMsgId, reason, words, sentPhotos)
                    }
                }
            }
            if (shouldReload && chatTransport != null) {
                onLoadSessionItemsFor(sessionKey, hubGen, chatTransport, hubScope, activeScope)
            }
        }
        return SpatialAppController.SubmitResult.Sent
    }

    private fun forgetRetryOpId(sessionKey: SessionKey, withComposer: Boolean) {
        if (withComposer) synchronized(runtime.terminalGridsLock) { val _ = retryOpIds.remove(sessionKey) }
    }

    private fun restoreUnsent(
        sessionKey: SessionKey,
        clientMsgId: String,
        error: String?,
        words: String,
        photos: List<PendingPhoto>,
    ) {
        state.update { current ->
            val updated = current.optimisticMessages[sessionKey].orEmpty().map {
                if (it.clientMessageId == clientMsgId) it.copy(status = OptimisticStatus.Failed, error = error) else it
            }
            val restoredDraft = current.drafts[sessionKey].orEmpty().ifEmpty { words }
            val held = current.pendingPhotos[sessionKey].orEmpty()
            val restoredPhotos = photos.filterNot { photo -> held.any { it.id == photo.id } } + held
            current.copy(
                drafts = current.drafts + (sessionKey to restoredDraft),
                optimisticMessages = current.optimisticMessages + (sessionKey to updated),
                pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, restoredPhotos),
            )
        }
    }

    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> {
        val service = synchronized(runtime.hubStorageLock) {
            val connection = checkNotNull(runtime.activeLiveConnection)
            val generation = runtime.lifecycleGen
            HttpAgentCreationService(
                scope = checkNotNull(runtime.activeHubId),
                baseUrl = checkNotNull(connection.route.value?.endpoint?.url ?: runtime.activeHubUrl),
                token = checkNotNull(runtime.activeToken),
                client = connection.http.client,
                isCurrent = { runtime.isCurrentLiveConnection(generation, connection) },
            )
        }
        return service.launchers(machineId)
    }

    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
    ) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val targetMachineId: String?
        val existingCwd: String?
        synchronized(runtime.hubStorageLock) {
            hubGen = runtime.lifecycleGen
            connection = runtime.activeLiveConnection
            hubId = runtime.activeHubId
            token = runtime.activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            val current = state.value
            if (current.startingQuickAgent) return
            targetMachineId = machineId?.takeIf(String::isNotBlank)
                ?: current.selectedMachineFilterId
                ?: current.machines.firstOrNull { it.online }?.id
                ?: current.machines.firstOrNull()?.id
            existingCwd = cwd?.takeIf(String::isNotBlank)
                ?: current.agentSessions
                    .firstOrNull { it.machineId == targetMachineId && it.cwd.isNotBlank() }
                    ?.cwd
            if (connection != null && hubId != null && token != null && baseUrl != null && targetMachineId != null) {
                state.update { it.copy(startingQuickAgent = true) }
            }
        }
        if (connection == null || hubId == null || token == null || baseUrl == null || targetMachineId == null) {
            val demoState = state.value.takeIf { it.workspaceMode == WorkspaceMode.Demo }
            val existingDemo = demoState?.agentSessions?.firstOrNull()?.key
            if (existingDemo != null) {
                onOpenAgentInSubwindow(existingDemo, SubwindowTab.Chat)
            }
            return
        }

        val normalizedAgent = SpatialParityCodecs.normalizeQuickAgentId(agent)

        activeScope.launch(Dispatchers.IO) {
            try {
                val creator = HttpAgentCreationService(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
                )
                val matchedLauncher = launcherName ?: creator.launchers(targetMachineId).firstOrNull { launcher ->
                    launcher.name.equals(normalizedAgent, ignoreCase = true) ||
                        launcher.agentType.equals(normalizedAgent, ignoreCase = true)
                }?.name ?: normalizedAgent

                val targetCwd = existingCwd ?: runCatching {
                    val dirs = creator.directories(targetMachineId, "")
                    dirs.recent.firstOrNull { it.path.isNotBlank() }?.path
                        ?: dirs.entries.firstOrNull { it.isGit && it.path.isNotBlank() }?.path
                        ?: dirs.path.takeIf(String::isNotBlank)
                }.getOrNull() ?: "~"

                val result = creator.start(
                    request = AgentStartRequest(
                        machineId = targetMachineId,
                        cwd = targetCwd,
                        launcher = matchedLauncher,
                        agentType = normalizedAgent,
                        async = true,
                    ),
                    operationId = UUID.randomUUID().toString(),
                )
                var createdKey: SessionKey? = null
                synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentLiveConnection(hubGen, connection)) return@launch
                    when (result) {
                        is AgentStartResult.Created -> {
                            val session = if (result.session.machineId.isBlank()) {
                                result.session.copy(machineId = targetMachineId)
                            } else {
                                result.session
                            }
                            createdKey = session.key
                            state.update { current ->
                                val others = current.sessions.filterNot { it.key == session.key }
                                current.copy(
                                    sessions = listOf(session) + others,
                                    primaryDestination = PrimaryDestination.Agents,
                                    selectedAgentSessionKey = session.key,
                                    startingQuickAgent = false,
                                )
                            }
                        }
                        is AgentStartResult.Rejected -> {
                            state.update {
                                it.copy(
                                    startingQuickAgent = false,
                                    bannerNotice = SpatialErrorFormatting.formatCoreText(result.message, it.selectedLanguageTag),
                                )
                            }
                        }
                        AgentStartResult.Pending, AgentStartResult.Unknown -> {
                            state.update { it.copy(startingQuickAgent = false) }
                        }
                    }
                }
                createdKey?.let { key ->
                    onOpenAgentInSubwindow(key, SubwindowTab.Chat)
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                        state.update {
                            it.copy(
                                startingQuickAgent = false,
                                bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, it.selectedLanguageTag),
                            )
                        }
                    }
                }
            }
        }
    }

    fun interruptSession(sessionKey: SessionKey) {
        val hubGen: Long
        val connection: OkHttpHubConnection?
        val hubId: String?
        val token: String?
        val baseUrl: String?
        val activeScope: CoroutineScope
        val isDemo: Boolean
        synchronized(runtime.hubStorageLock) {
            hubGen = runtime.lifecycleGen
            connection = runtime.activeLiveConnection
            hubId = runtime.activeHubId
            token = runtime.activeToken
            baseUrl = connection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            isDemo = runtime.activeDemoHub != null
        }
        if (connection != null && hubId != null && token != null && baseUrl != null) {
            activeScope.launch(Dispatchers.IO) {
                val ops = HttpAgentOperations(
                    scope = hubId,
                    baseUrl = baseUrl,
                    token = token,
                    client = connection.http.client,
                    isCurrent = { runtime.isCurrentLiveConnection(hubGen, connection) },
                )
                runCatching { ops.interruptSession(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.isCurrentLiveConnection(hubGen, connection)) {
                            state.update {
                                it.copy(bannerNotice = SpatialErrorFormatting.formatUserFacingError(err, it.selectedLanguageTag))
                            }
                        }
                    }
                }
            }
            return
        }
        if (isDemo) {
            onSendTerminalKeys(sessionKey, listOf("ctrl+c"), "")
        }
    }
}
