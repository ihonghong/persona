package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.SecondOpinionRequest
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.SessionReviewStateResponse
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ReviewApi
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerBuilder
import persona.core.domain.answer.AnswerContext
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundSenderRules
import persona.core.domain.tasks.SessionReviewPresentation
import persona.core.hub.HubFailure

/**
 * Coordinates Needs-You interaction resolutions with monotonic approval-receipt sequencing
 * and per-session independent code-review pickers/runs — strictly guarded by [hubStorageLock].
 */
internal class SpatialApprovalAndReviewCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeHubScopeLocked: () -> HubScope?,
    private val activeChatTransportLocked: () -> ChatTransport?,
    private val activeReviewApiLocked: () -> ReviewApi?,
    private val onInteractionResolved: (
        interactionId: String,
        fallbackSessionKey: SessionKey,
        expectedHubGen: Long,
        expectedHubScope: HubScope,
        chatTransport: ChatTransport,
        childScope: CoroutineScope,
    ) -> Unit,
) {
    private val reviewLoadSeq = mutableMapOf<SessionKey, Long>()
    private val reviewLoadJobs = mutableMapOf<SessionKey, Job>()
    /** The lifecycle generation owning each in-flight start; stale completions must not clear a replacement marker. */
    private val reviewStartingKeys = mutableMapOf<SessionKey, Long>()
    private val secondOpinionStatusJobs = mutableMapOf<String, Job>()
    private val secondOpinionStatusSeq = mutableMapOf<String, Long>()
    private val secondOpinionReviewJobs = mutableMapOf<String, Job>()
    private val secondOpinionReviewSeq = mutableMapOf<String, Long>()
    private val resolvingInteractionCounts = mutableMapOf<String, Int>()
    private var nextResolveReceiptSeq: Long = 0L
    private var appliedResolveReceiptSeq: Long = 0L

    /** Advances receipt sequence so any in-flight resolution cannot revive a dismissed or cleared receipt. Caller MUST hold [hubStorageLock]. */
    fun advanceReceiptSeqLocked() {
        appliedResolveReceiptSeq = ++nextResolveReceiptSeq
    }

    /** Clears resolving counts when wiring test transports. Caller MUST hold [hubStorageLock]. */
    fun clearResolvingCountsLocked() {
        resolvingInteractionCounts.clear()
    }

    /** Cancels in-flight review loads and clears all approval/review tracking. Caller MUST hold [hubStorageLock]. */
    fun clearForTeardownLocked() {
        reviewLoadJobs.values.forEach { it.cancel() }
        reviewLoadJobs.clear()
        reviewLoadSeq.clear()
        reviewStartingKeys.clear()
        secondOpinionStatusJobs.values.forEach { it.cancel() }
        secondOpinionStatusJobs.clear()
        secondOpinionStatusSeq.clear()
        secondOpinionReviewJobs.values.forEach { it.cancel() }
        secondOpinionReviewJobs.clear()
        secondOpinionReviewSeq.clear()
        resolvingInteractionCounts.clear()
        appliedResolveReceiptSeq = ++nextResolveReceiptSeq
    }

    fun toggleSessionReviewPicker(sessionKey: SessionKey) {
        val currentlyOpen = state.value.sessionReviews[sessionKey]?.pickerOpen == true
        if (currentlyOpen) {
            closeSessionReviewPicker(sessionKey)
        } else {
            openSessionReviewPicker(sessionKey)
        }
    }

    fun openSessionReviewPicker(sessionKey: SessionKey) {
        state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
            current.copy(sessionReviews = current.sessionReviews + (sessionKey to existing.copy(pickerOpen = true)))
        }
        refreshSessionReview(sessionKey)
    }

    fun closeSessionReviewPicker(sessionKey: SessionKey) {
        state.update { current ->
            val existing = current.sessionReviews[sessionKey] ?: return@update current
            current.copy(sessionReviews = current.sessionReviews + (sessionKey to existing.copy(pickerOpen = false)))
        }
    }

    /** Refreshes `GET /api/v1/sessions/{mid}/{sid}/review` strictly scoped to [sessionKey], clearing any prior error. */
    fun refreshSessionReview(sessionKey: SessionKey) {
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        val seq: Long
        synchronized(hubStorageLock) {
            api = activeReviewApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            expectedGen = currentGenLocked()
            reviewLoadJobs[sessionKey]?.cancel()
            seq = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
            reviewLoadSeq[sessionKey] = seq
            state.update { current ->
                val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                current.copy(
                    sessionReviews = current.sessionReviews + (
                        sessionKey to existing.copy(loading = true, error = null)
                        ),
                )
            }
        }
        val launched = activeScope.launch {
            val outcome = runCatching { api.getSessionReviewState(sessionKey.machineId, sessionKey.sessionId) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != expectedGen || reviewLoadSeq[sessionKey] != seq) return@launch
                val _ = reviewLoadJobs.remove(sessionKey)
                state.update { current ->
                    val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                    val next = if (outcome.isSuccess) {
                        existing.copy(status = outcome.getOrThrow(), loading = false, error = null)
                    } else {
                        existing.copy(
                            loading = false,
                            error = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(sessionReviews = current.sessionReviews + (sessionKey to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == expectedGen && reviewLoadSeq[sessionKey] == seq) {
                reviewLoadJobs[sessionKey] = launched
            } else {
                launched.cancel()
            }
        }
    }

    /** Starts an independent review strictly scoped to [sessionKey], never polluting another session's `running` state. */
    fun startSessionReview(sessionKey: SessionKey, request: SessionReviewRequest = SessionReviewRequest()) {
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        synchronized(hubStorageLock) {
            api = activeReviewApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            expectedGen = currentGenLocked()
            if (reviewStartingKeys.containsKey(sessionKey)) return
            reviewStartingKeys[sessionKey] = expectedGen
            reviewLoadJobs.remove(sessionKey)?.cancel()
            reviewLoadSeq[sessionKey] = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
            state.update { current ->
                val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                current.copy(
                    sessionReviews = current.sessionReviews + (
                        sessionKey to existing.copy(loading = false, starting = true, error = null, pickerOpen = false)
                        ),
                )
            }
        }
        activeScope.launch {
            val outcome = runCatching { api.startSessionReview(sessionKey.machineId, sessionKey.sessionId, request) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) {
                synchronized(hubStorageLock) { val _ = reviewStartingKeys.remove(sessionKey, expectedGen) }
                throw err
            }
            synchronized(hubStorageLock) {
                if (!reviewStartingKeys.remove(sessionKey, expectedGen) || currentGenLocked() != expectedGen) return@launch
                if (outcome.isSuccess) {
                    reviewLoadJobs.remove(sessionKey)?.cancel()
                    reviewLoadSeq[sessionKey] = (reviewLoadSeq[sessionKey] ?: 0L) + 1L
                }
                state.update { current ->
                    val existing = current.sessionReviews[sessionKey] ?: SpatialSessionReviewState()
                    if (outcome.isSuccess) {
                        val started = outcome.getOrThrow()
                        val updatedStatus = (existing.status ?: SessionReviewStateResponse(hasChanges = true)).copy(
                            running = started.running || true,
                            startedAt = started.startedAt ?: existing.status?.startedAt,
                            hasChanges = existing.status?.hasChanges ?: true,
                        )
                        current.copy(
                            sessionReviews = current.sessionReviews + (
                                sessionKey to existing.copy(status = updatedStatus, loading = false, starting = false, error = null)
                                ),
                        )
                    } else {
                        val message = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag)
                        current.copy(
                            sessionReviews = current.sessionReviews + (
                                sessionKey to existing.copy(starting = false, error = message)
                                ),
                            bannerNotice = message,
                        )
                    }
                }
            }
        }
    }

    /** Queries `GET /api/v1/modules/second-opinion/status` scoped to [targetKey], strictly fenced by hub generation and independent of review requests. */
    fun refreshSecondOpinionStatus(targetKey: String, manager: String? = null) {
        if (targetKey.isBlank()) return
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        val seq: Long
        synchronized(hubStorageLock) {
            api = activeReviewApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            expectedGen = currentGenLocked()
            secondOpinionStatusJobs[targetKey]?.cancel()
            seq = (secondOpinionStatusSeq[targetKey] ?: 0L) + 1L
            secondOpinionStatusSeq[targetKey] = seq
            state.update { current ->
                val prev = current.secondOpinions[targetKey] ?: SpatialSecondOpinionState()
                current.copy(
                    secondOpinions = current.secondOpinions + (
                        targetKey to prev.copy(loading = true, error = null)
                    ),
                )
            }
        }
        val launched = activeScope.launch {
            val outcome = runCatching { api.getSecondOpinionStatus(manager) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != expectedGen || secondOpinionStatusSeq[targetKey] != seq) return@launch
                val _ = secondOpinionStatusJobs.remove(targetKey)
                state.update { current ->
                    val prev = current.secondOpinions[targetKey] ?: SpatialSecondOpinionState()
                    val next = if (outcome.isSuccess) {
                        prev.copy(status = outcome.getOrThrow(), loading = false, error = null)
                    } else {
                        prev.copy(
                            loading = false,
                            error = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(secondOpinions = current.secondOpinions + (targetKey to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == expectedGen && secondOpinionStatusSeq[targetKey] == seq) {
                secondOpinionStatusJobs[targetKey] = launched
            } else {
                launched.cancel()
            }
        }
    }

    /** Submits `POST /api/v1/modules/second-opinion/review` for [targetKey] with generation fencing and advisory-only result. */
    fun requestSecondOpinion(
        targetKey: String,
        request: SecondOpinionRequest,
        manager: String? = null,
    ) {
        if (targetKey.isBlank()) return
        val api: ReviewApi
        val activeScope: CoroutineScope
        val expectedGen: Long
        val seq: Long
        synchronized(hubStorageLock) {
            api = activeReviewApiLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            expectedGen = currentGenLocked()
            if (state.value.secondOpinions[targetKey]?.requesting == true) return
            secondOpinionReviewJobs[targetKey]?.cancel()
            seq = (secondOpinionReviewSeq[targetKey] ?: 0L) + 1L
            secondOpinionReviewSeq[targetKey] = seq
            state.update { current ->
                val prev = current.secondOpinions[targetKey] ?: SpatialSecondOpinionState()
                current.copy(
                    secondOpinions = current.secondOpinions + (
                        targetKey to prev.copy(requesting = true, error = null)
                    ),
                )
            }
        }
        val launched = activeScope.launch {
            val outcome = runCatching { api.requestSecondOpinion(request, manager) }
            val err = outcome.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (currentGenLocked() != expectedGen || secondOpinionReviewSeq[targetKey] != seq) return@launch
                val _ = secondOpinionReviewJobs.remove(targetKey)
                state.update { current ->
                    val prev = current.secondOpinions[targetKey] ?: SpatialSecondOpinionState()
                    val next = if (outcome.isSuccess) {
                        prev.copy(
                            requesting = false,
                            response = outcome.getOrThrow(),
                            error = null,
                        )
                    } else {
                        prev.copy(
                            requesting = false,
                            error = SpatialErrorFormatting.formatUserFacingError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(secondOpinions = current.secondOpinions + (targetKey to next))
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == expectedGen && secondOpinionReviewSeq[targetKey] == seq) {
                secondOpinionReviewJobs[targetKey] = launched
            } else {
                launched.cancel()
            }
        }
    }

    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
    ) {
        val hasReviewedNonBlankPlan = !interaction.plan.isNullOrBlank() && interaction.id in state.value.reviewedPlanIds
        val context = AnswerContext(
            fullPlanRead = interaction.kind != "plan" || hasReviewedNonBlankPlan,
        )
        val built = AnswerBuilder.build(interaction, action, draft, context)
        val resolution = built.resolution ?: return
        val resolveKey = SessionReviewPresentation.occurrenceKey(interaction)
        val hubGen: Long
        val receiptSeq: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            if (interaction.isSessionReview && resolveKey in resolvingInteractionCounts) return
            transport = activeChatTransportLocked() ?: return
            hubScope = activeHubScopeLocked() ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            hubGen = currentGenLocked()
            receiptSeq = ++nextResolveReceiptSeq
            resolvingInteractionCounts[resolveKey] = (resolvingInteractionCounts[resolveKey] ?: 0) + 1
            val snapshot = resolvingInteractionCounts.keys.toSet()
            state.update { it.copy(resolvingInteractionIds = snapshot) }
        }
        activeScope.launch {
            try {
                val outcome = transport.resolveOccurrence(interaction, resolution)
                if (!outcome.queued) {
                    val receipt = SpatialParityCodecs.buildApprovalReceipt(interaction, resolution, outcome)
                    if (receipt != null) {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeHubScopeLocked() === hubScope && receiptSeq >= appliedResolveReceiptSeq) {
                                appliedResolveReceiptSeq = receiptSeq
                                state.update { it.copy(bannerNotice = null, approvalReceipt = receipt) }
                            }
                        }
                    }
                    onInteractionResolved(
                        interaction.id,
                        interaction.sessionKey,
                        hubGen,
                        hubScope,
                        transport,
                        activeScope,
                    )
                }
            } catch (err: CancellationException) {
                throw err
            } catch (err: Exception) {
                val failure = HubFailure.from(err)
                val voiceGateRefusal = OutboundSenderRules.isVoiceGateError(failure.status, failure.code, failure.message)
                val senderRefusal = OutboundSenderRules.isPermissionSenderError(failure.status, failure.code, failure.message)
                val shouldResetAck = OutboundSenderRules.isApprovedTextMismatchError(failure.status, failure.code, failure.message) ||
                    OutboundSenderRules.isVoiceLintAckRequiredError(failure.status, failure.code, failure.message)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeHubScopeLocked() === hubScope) {
                        val showFailure = receiptSeq >= appliedResolveReceiptSeq
                        if (showFailure) appliedResolveReceiptSeq = receiptSeq
                        state.update { current ->
                            val nextResets = if (shouldResetAck) {
                                current.interactionAckResetGenerations +
                                    (resolveKey to ((current.interactionAckResetGenerations[resolveKey] ?: 0) + 1))
                            } else {
                                current.interactionAckResetGenerations
                            }
                            current.copy(
                                bannerNotice = if (showFailure) {
                                    SpatialErrorFormatting.formatUserFacingError(err, current.selectedLanguageTag)
                                } else current.bannerNotice,
                                approvalReceipt = if (showFailure) null else current.approvalReceipt,
                                interactionAckResetGenerations = nextResets,
                            )
                        }
                    }
                }
                if (voiceGateRefusal || senderRefusal) {
                    try {
                        val refreshed = transport.interactions()
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeHubScopeLocked() === hubScope) {
                                state.update { current -> current.withPendingInteractions(refreshed) }
                            }
                        }
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (_: Exception) {}
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeHubScopeLocked() === hubScope) {
                        val remaining = (resolvingInteractionCounts[resolveKey] ?: 0) - 1
                        if (remaining > 0) resolvingInteractionCounts[resolveKey] = remaining
                        else { val _ = resolvingInteractionCounts.remove(resolveKey) }
                        val snapshot = resolvingInteractionCounts.keys.toSet()
                        state.update { it.copy(resolvingInteractionIds = snapshot) }
                    }
                }
            }
        }
    }
}
