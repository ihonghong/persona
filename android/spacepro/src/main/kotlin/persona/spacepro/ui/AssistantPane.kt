package persona.spacepro.ui

import android.view.View
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectDragGestures
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.AgentState
import persona.core.contracts.ImagePayload
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.sort.canSend
import persona.spacepro.R
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoSizingPolicy
import persona.spacepro.photo.PhotoState
import persona.spacepro.photo.SendGate
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.PairingStatus
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialLightboxPan
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.projectTranscriptRows

private val SilentMeterFlow: StateFlow<VoiceMeterFrame> = MutableStateFlow(VoiceMeterFrame.Silent)

/**
 * Everyday-first Assistant experience (Super Rule 4):
 * - Plain language, zero developer jargon or debug controls.
 * - Collapsed-by-default tool execution (Super Rule 2) with smooth manual expand/collapse.
 * - Immediate local Processing feedback (Super Rule 5) & preserved drafts.
 * - Compact WeChat / Persona-aligned inline dictation right inside the composer.
 */
@Composable
fun AssistantPane(
    state: SpatialUiState,
    voiceMeterFlow: StateFlow<VoiceMeterFrame> = SilentMeterFlow,
    onStartDictation: (SessionKey, View?) -> Unit = { _, _ -> },
    onStopDictation: (sendNow: Boolean) -> Unit = {},
    onCancelDictation: () -> Unit = {},
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit = onSendMessage,
    onToggleToolGroup: (String) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    photoActions: PhotoComposerActions? = null,
) {
    val activeSession = state.activeAssistantSession
    if (activeSession == null) {
        Box(modifier = Modifier.fillMaxSize().padding(32.dp), contentAlignment = Alignment.Center) {
            Text(
                text = stringResource(R.string.spacepro_empty_chat),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
        return
    }

    ConversationPane(
        session = activeSession,
        state = state,
        voiceMeterFlow = voiceMeterFlow,
        composerPlaceholder = stringResource(R.string.spacepro_composer_placeholder),
        onStartDictation = { view -> onStartDictation(activeSession.key, view) },
        onStopDictation = onStopDictation,
        onCancelDictation = onCancelDictation,
        onUpdateDraft = onUpdateDraft,
        onSendMessage = onSendMessage,
        onSendQuickPrompt = onSendQuickPrompt,
        onToggleToolGroup = onToggleToolGroup,
        onRetryItems = onRetryItems,
        onLoadChatImage = onLoadChatImage,
        photoActions = photoActions,
    )
}

/**
 * The composer's photo controls (#21529): take a photo for a conversation, remove it, or retry a failed one. Null
 * hides the camera; Demo mode hides it too, since there is no computer to send a photo to.
 */
class PhotoComposerActions(
    val onAttach: (SessionKey) -> Unit,
    val onRemove: (SessionKey, String) -> Unit,
    val onRetry: (SessionKey, String) -> Unit,
)

/** Plain words for a photo problem, in the tile and in the notice strip. */
@StringRes
fun photoFailureTextRes(reason: PhotoFailure): Int = when (reason) {
    PhotoFailure.NoCamera -> R.string.spacepro_photo_no_camera
    PhotoFailure.NoCameraApp -> R.string.spacepro_photo_no_camera_app
    PhotoFailure.PermissionDenied -> R.string.spacepro_photo_permission_denied
    PhotoFailure.Cancelled, PhotoFailure.CaptureFailed -> R.string.spacepro_photo_capture_failed
    PhotoFailure.Offline -> R.string.spacepro_photo_offline
    PhotoFailure.UploadOffline -> R.string.spacepro_photo_upload_offline
    PhotoFailure.UploadTooLarge -> R.string.spacepro_photo_upload_too_large
    PhotoFailure.UploadUnsupported -> R.string.spacepro_photo_upload_unsupported
    PhotoFailure.UploadFailed -> R.string.spacepro_photo_upload_failed
    PhotoFailure.DemoMode -> R.string.spacepro_photo_demo_unavailable
}

@Composable
fun ConnectionWelcome(
    state: SpatialUiState,
    onConnect: () -> Unit,
    onRetry: () -> Unit,
    onOtherMethods: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val busy = state.autoPairingInProgress || state.pairingStatus is PairingStatus.Connecting
    val probe = state.localHubProbe
    val title = when {
        busy -> R.string.spacepro_connecting_mac_hub_title
        probe.detected -> R.string.spacepro_local_hub_detected_title
        probe.probing -> R.string.spacepro_checking_local_hub
        else -> R.string.spacepro_connect_computer
    }
    Box(Modifier.fillMaxSize().padding(SpatialTokens.GapRelaxed), contentAlignment = Alignment.Center) {
        Column(
            modifier = Modifier.widthIn(max = 480.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(stringResource(R.string.spacepro_app_name), style = spatialMetaStyle(), color = PicoTheme.colorScheme.labelSecondary)
            Text(stringResource(title), style = spatialHeroTitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
            Text(probe.hubName?.takeIf { probe.detected && it.isNotBlank() } ?: stringResource(R.string.spacepro_welcome_subtitle),
                style = spatialBodyStyle(), color = PicoTheme.colorScheme.labelSecondary)
            if (state.pairingStatus is PairingStatus.Failed) {
                Text(localizedPairingError(state.pairingStatus.message), style = spatialMetaStyle(), color = palette.dangerAccent)
            }
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
                if (!busy && !probe.probing) {
                    Button(onClick = if (probe.detected) onConnect else onRetry, modifier = Modifier.spatialHitTarget()) {
                        Text(stringResource(if (probe.detected) R.string.spacepro_connect_mac_hub else R.string.spacepro_retry_discovery),
                            style = spatialBodyStyle(), maxLines = 1)
                    }
                }
                Button(onClick = onOtherMethods, modifier = Modifier.spatialHitTarget(), colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillSecondary, contentColor = PicoTheme.colorScheme.labelPrimary,
                )) { Text(stringResource(R.string.spacepro_other_connect_ways), style = spatialBodyStyle(), maxLines = 1) }
            }
        }
    }
}

@Composable
fun ConversationPane(
    session: Session,
    state: SpatialUiState,
    composerPlaceholder: String,
    voiceMeterFlow: StateFlow<VoiceMeterFrame> = SilentMeterFlow,
    onStartDictation: ((View?) -> Unit)? = null,
    onStopDictation: ((sendNow: Boolean) -> Unit)? = null,
    onCancelDictation: (() -> Unit)? = null,
    onUpdateDraft: (SessionKey, String) -> Unit,
    onSendMessage: (SessionKey, String) -> Unit,
    onSendQuickPrompt: (SessionKey, String) -> Unit = onSendMessage,
    onToggleToolGroup: (String) -> Unit,
    onRetryItems: ((SessionKey) -> Unit)? = null,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)? = null,
    photoActions: PhotoComposerActions? = null,
) {
    val palette = LocalSpatialPalette.current
    val rawItems = state.itemsBySession[session.key].orEmpty()
    val itemsLoad = state.itemsLoadBySession[session.key]
    val optimistic = state.optimisticMessages[session.key].orEmpty()
    val rows = remember(rawItems, optimistic) { projectTranscriptRows(rawItems, optimistic) }
    val isStreamingSession = session.agentState == AgentState.Working
    val timelineItems = remember(rows, isStreamingSession) {
        flattenTimelineItems(rows, isStreamingTail = isStreamingSession)
    }
    var lightboxBitmap by remember(session.key) { mutableStateOf<ImageBitmap?>(null) }
    val draft = state.drafts[session.key].orEmpty()
    val photos = state.pendingPhotos[session.key].orEmpty()
    val photosSending = state.sendingPhotos[session.key].orEmpty().size
    val sendGate = PhotoMessage.canSend(draft, photos)
    // Demo mode has no computer to send a photo to: no camera button there. One photo per message (#21529).
    val camera = photoActions?.takeIf {
        state.workspaceMode is WorkspaceMode.Live &&
            photos.size + photosSending < PhotoSizingPolicy.MAX_PHOTOS_PER_MESSAGE
    }
    val speaker = if (session.assistant) stringResource(R.string.spacepro_app_name)
        else session.agentLabel.takeIf(String::isNotBlank) ?: session.displayTitle
    val computerName = state.machines.firstOrNull { it.id == session.machineId }?.displayName
    val dictatingHere = state.activeDictationSessionKey == session.key
    val listState = rememberLazyListState()
    val pinnedToBottom by remember(listState, timelineItems.size) {
        derivedStateOf {
            val layout = listState.layoutInfo
            val lastVisible = layout.visibleItemsInfo.lastOrNull()
            SpatialFollowBottomPolicy.isNearBottom(
                totalCount = timelineItems.size,
                lastVisibleIndex = lastVisible?.index,
                lastVisibleBottomPx = lastVisible?.let { it.offset + it.size },
                viewportEndPx = layout.viewportEndOffset,
            )
        }
    }
    var previousTail by remember { mutableStateOf<ScrollTailFingerprint?>(null) }
    val currentTail = remember(session.key, timelineItems, rows) {
        val lastRow = rows.lastOrNull()
        val tailLength = when (lastRow) {
            is TranscriptRow.MessageRow -> lastRow.text.length
            is TranscriptRow.ToolGroupRow -> lastRow.steps.size
            null -> 0
        }
        ScrollTailFingerprint(
            sessionKey = session.key,
            itemCount = timelineItems.size,
            tailLength = tailLength,
            tailId = timelineItems.lastOrNull()?.key.orEmpty(),
        )
    }

    LaunchedEffect(currentTail) {
        if (SpatialFollowBottomPolicy.shouldAutoScroll(pinnedToBottom, previousTail, currentTail)) {
            val lastIdx = (timelineItems.size - 1).coerceAtLeast(0)
            listState.scrollToItem(lastIdx)
            withFrameNanos {}
            val layout = listState.layoutInfo
            val lastInfo = layout.visibleItemsInfo.lastOrNull { it.index == lastIdx }
            if (lastInfo != null) {
                val overflow = SpatialFollowBottomPolicy.bottomOverflowPx(
                    lastItemBottomPx = lastInfo.offset + lastInfo.size,
                    viewportEndPx = layout.viewportEndOffset,
                )
                if (overflow > 0) {
                    listState.scrollBy(overflow.toFloat())
                }
            }
        }
        previousTail = currentTail
    }

    Box(modifier = Modifier.fillMaxSize()) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(start = 24.dp, end = 24.dp, bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val showsItemsError = itemsLoad != null && itemsLoad.errorKind != null && (rawItems.isEmpty() || !itemsLoad.anchored)
            if (showsItemsError) {
                SpatialItemsLoadErrorBanner(
                    loadState = itemsLoad,
                    onRetry = { onRetryItems?.invoke(session.key) },
                )
            }
            if (timelineItems.isEmpty()) {
                Box(
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                    contentAlignment = Alignment.Center,
                ) {
                    if (!showsItemsError) {
                        Column(
                            horizontalAlignment = Alignment.CenterHorizontally,
                            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            SessionMark(R.drawable.ic_lucide_messages_square)
                            Text(speaker, style = spatialTitleStyle(), color = PicoTheme.colorScheme.labelPrimary)
                            Text(
                                stringResource(if (session.canSend) R.string.spacepro_empty_chat else R.string.spacepro_no_messages),
                                style = spatialBodyStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                            if (session.assistant && session.canSend) {
                                val quickPrompts = listOf(
                                    stringResource(R.string.spacepro_quick_prompt_brief),
                                    stringResource(R.string.spacepro_quick_prompt_pending),
                                    stringResource(R.string.spacepro_quick_prompt_agents),
                                )
                                Row(
                                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    quickPrompts.forEach { prompt ->
                                        Button(
                                            onClick = { onSendQuickPrompt(session.key, prompt) },
                                            size = ButtonDefaults.Regular,
                                            modifier = Modifier.spatialCompactHitTarget(),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = palette.controlFill,
                                                contentColor = palette.primaryInk,
                                            ),
                                        ) {
                                            Text(prompt, style = spatialMetaStyle(), maxLines = 1)
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            } else {
                LazyColumn(
                    state = listState,
                    modifier = Modifier.weight(1f).fillMaxWidth(),
                ) {
                    items(timelineItems, key = { it.key }) { item ->
                        val topGap = if (item.continuesPrevious) 0.dp else SpatialTokens.GapMin
                        Box(modifier = Modifier.fillMaxWidth().padding(top = topGap)) {
                            when (item) {
                                is TimelineListItem.MessageSlice -> ChatBubbleRow(
                                    sessionKey = session.key,
                                    row = item.row,
                                    blocks = item.blocks,
                                    isFirstChunk = item.chunkIndex == 0,
                                    isLastChunk = item.chunkIndex == item.totalChunks - 1,
                                    onLoadChatImage = onLoadChatImage,
                                    onOpenLightbox = { bitmap -> lightboxBitmap = bitmap },
                                )
                                is TimelineListItem.ToolGroup -> CollapsedToolsRow(
                                    row = item.row,
                                    expanded = item.row.stableId in state.expandedToolGroups,
                                    onToggle = { onToggleToolGroup(item.row.stableId) },
                                )
                            }
                        }
                    }
                }
            }

            if (session.canSend) {
                SessionComposer(
                    sessionKey = session.key,
                    value = draft,
                    placeholder = composerPlaceholder,
                    recipient = speaker,
                    isAssistant = session.assistant,
                    computerName = computerName?.takeUnless { session.assistant },
                    dictating = dictatingHere,
                    voiceStatus = state.voiceState.status,
                    voiceMeterFlow = voiceMeterFlow,
                    onStartDictation = onStartDictation,
                    onStopDictation = onStopDictation,
                    onCancelDictation = onCancelDictation,
                    sendGate = sendGate,
                    photos = photos.takeIf { photoActions != null }.orEmpty(),
                    onAttachPhoto = camera?.let { actions -> { actions.onAttach(session.key) } },
                    onRemovePhoto = { id -> if (photoActions != null) photoActions.onRemove(session.key, id) },
                    onRetryPhoto = { id -> if (photoActions != null) photoActions.onRetry(session.key, id) },
                    onChange = { onUpdateDraft(session.key, it) },
                    onSend = { onSendMessage(session.key, draft) },
                )
            } else {
                Text(stringResource(R.string.spacepro_read_only_session), style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary, modifier = Modifier.padding(SpatialTokens.GapMin))
            }
        }

        lightboxBitmap?.let { bitmap ->
            SpatialImageLightbox(
                bitmap = bitmap,
                onDismiss = { lightboxBitmap = null },
            )
        }
    }
}

@Composable
private fun SessionComposer(
    sessionKey: SessionKey,
    value: String,
    placeholder: String,
    recipient: String,
    isAssistant: Boolean,
    computerName: String?,
    dictating: Boolean,
    voiceStatus: persona.spacepro.state.VoiceCaptureStatus,
    voiceMeterFlow: StateFlow<VoiceMeterFrame>,
    onStartDictation: ((View?) -> Unit)?,
    onStopDictation: ((sendNow: Boolean) -> Unit)?,
    onCancelDictation: (() -> Unit)?,
    sendGate: SendGate,
    photos: List<PendingPhoto>,
    onAttachPhoto: (() -> Unit)?,
    onRemovePhoto: (String) -> Unit,
    onRetryPhoto: (String) -> Unit,
    onChange: (String) -> Unit,
    onSend: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val hostView = LocalView.current
    val fieldFocusRequester = remember { FocusRequester() }
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()
    val canSend = sendGate == SendGate.Ready
    val ink = PicoTheme.colorScheme.labelPrimary
    val secondary = PicoTheme.colorScheme.labelSecondary
    val sendDesc = stringResource(R.string.spacepro_send)
    // Keep the hold-tracking mic mounted during hold-to-talk so releasing or dragging left works reliably.
    var holdDictating by remember(sessionKey) { mutableStateOf(false) }
    val currentDictating by rememberUpdatedState(dictating)
    val currentStopDictation by rememberUpdatedState(onStopDictation)

    // Never leave the microphone hot when navigating away, switching tabs, or closing a detached window.
    DisposableEffect(sessionKey) {
        onDispose {
            if (currentDictating) {
                currentStopDictation?.invoke(false)
            }
        }
    }
    LaunchedEffect(dictating) {
        if (!dictating) holdDictating = false
    }

    Box(modifier = Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) {
        Column(
            modifier = Modifier
                .widthIn(max = SpatialTokens.ReadingWidth)
                .fillMaxWidth()
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass,
                    rim = palette.rimLight,
                    radius = SpatialTokens.WindowRadius,
                    elevation = 4.dp,
                )
                .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.ComposerInset),
        ) {
            if (photos.isNotEmpty()) {
                LazyRow(
                    modifier = Modifier.fillMaxWidth().padding(top = SpatialTokens.ComposerInset),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    items(photos, key = { it.id }) { photo ->
                        PendingPhotoTile(
                            photo = photo,
                            onRemove = { onRemovePhoto(photo.id) },
                            onRetry = { onRetryPhoto(photo.id) },
                        )
                    }
                }
            }
            BasicTextField(
                value = value,
                onValueChange = onChange,
                modifier = Modifier
                    .fillMaxWidth()
                    .heightIn(min = SpatialTokens.CompactHitMin)
                    .focusRequester(fieldFocusRequester)
                    .spatialControlFocus()
                    .semantics { contentDescription = placeholder },
                textStyle = spatialBodyStyle().copy(color = ink),
                cursorBrush = SolidColor(palette.accent),
                maxLines = 4,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { if (canSend) onSend() }),
                decorationBox = { field ->
                    Box(
                        modifier = Modifier.padding(horizontal = SpatialTokens.ComposerInset, vertical = SpatialTokens.GapCozy),
                        contentAlignment = Alignment.CenterStart,
                    ) {
                        if (value.isEmpty()) Text(placeholder, style = spatialBodyStyle(), color = secondary)
                        field()
                    }
                },
            )
            if (dictating && !holdDictating && onStopDictation != null && onCancelDictation != null) {
                // Canonical WeChat / Persona DictationBar morphing in-place over the action row on tap.
                SpatialInlineDictationBar(
                    status = voiceStatus,
                    meterFlow = voiceMeterFlow,
                    canSend = canSend,
                    onCancel = onCancelDictation,
                    onStopKeep = { onStopDictation(false) },
                    onSend = { onStopDictation(true) },
                )
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(start = SpatialTokens.ComposerInset),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (holdDictating) {
                        StatusDot(color = palette.dangerAccent, size = 8.dp)
                        SpatialWaveformCanvas(
                            meterFlow = voiceMeterFlow,
                            active = dictating,
                            modifier = Modifier.weight(1f).heightIn(min = 36.dp, max = 36.dp),
                        )
                    } else {
                        SpatialLeadingIcon(
                            if (isAssistant) R.drawable.ic_lucide_message_circle else R.drawable.ic_lucide_terminal,
                            tint = secondary,
                        )
                        val contextLabel = listOfNotNull(recipient, computerName).joinToString(" · ")
                        Text(
                            contextLabel,
                            style = spatialMetaStyle(),
                            color = secondary,
                            modifier = Modifier.weight(1f),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (onAttachPhoto != null) {
                            SpatialSecondaryIconButton(onClick = onAttachPhoto, modifier = Modifier.spatialIconTarget()) {
                                SpatialLeadingIcon(
                                    R.drawable.ic_spacepro_camera,
                                    contentDescription = stringResource(R.string.spacepro_attach_photo),
                                    tint = secondary,
                                )
                            }
                        }
                    }
                    if (onStartDictation != null && onStopDictation != null && onCancelDictation != null) {
                        SpatialDictationMicButton(
                            onTap = {
                                holdDictating = false
                                val _ = runCatching { fieldFocusRequester.requestFocus() }
                                onStartDictation(hostView)
                            },
                            onHoldStart = {
                                holdDictating = true
                                val _ = runCatching { fieldFocusRequester.requestFocus() }
                                onStartDictation(hostView)
                            },
                            onHoldEnd = { cancelled ->
                                holdDictating = false
                                if (cancelled) onCancelDictation() else onStopDictation(false)
                            },
                        )
                    }
                    Box(
                        modifier = Modifier
                            .spatialIconTarget()
                            .clip(CircleShape)
                            .background(if (canSend) palette.accent else palette.controlFill)
                            .spatialControlFocus(SpatialTokens.PillRadius)
                            .spatialHoverEffect()
                            .clickable(enabled = canSend, role = Role.Button) {
                                confirmHaptic()
                                playSound(SpatialSoundCue.Success)
                                onSend()
                            }
                            .semantics { contentDescription = sendDesc },
                        contentAlignment = Alignment.Center,
                    ) {
                        SpatialLeadingIcon(
                            R.drawable.ic_lucide_arrow_up,
                            tint = if (canSend) Color.White else secondary,
                        )
                    }
                }
            }
        }
    }
}

private sealed interface TimelineListItem {
    val key: String
    val continuesPrevious: Boolean

    data class MessageSlice(
        val row: TranscriptRow.MessageRow,
        val blocks: List<SpatialMarkdownBlock>?,
        val chunkIndex: Int,
        val totalChunks: Int,
    ) : TimelineListItem {
        override val key: String = if (totalChunks <= 1) row.stableId else "${row.stableId}#chunk$chunkIndex"
        override val continuesPrevious: Boolean = chunkIndex > 0
    }

    data class ToolGroup(val row: TranscriptRow.ToolGroupRow) : TimelineListItem {
        override val key: String = row.stableId
        override val continuesPrevious: Boolean = false
    }
}

private fun flattenTimelineItems(
    rows: List<TranscriptRow>,
    isStreamingTail: Boolean = false,
): List<TimelineListItem> {
    if (rows.isEmpty()) return emptyList()
    val lastIdx = rows.lastIndex
    val out = ArrayList<TimelineListItem>(rows.size)
    rows.forEachIndexed { rowIdx, row ->
        when (row) {
            is TranscriptRow.ToolGroupRow -> out += TimelineListItem.ToolGroup(row)
            is TranscriptRow.MessageRow -> {
                if (row.isUser || row.text.isBlank()) {
                    out += TimelineListItem.MessageSlice(row, blocks = null, chunkIndex = 0, totalChunks = 1)
                } else {
                    val streaming = isStreamingTail && rowIdx == lastIdx
                    val parsed = SpatialMarkdownParser.parseForDisplay(row.text, streaming = streaming)
                    val chunks = SpatialMarkdownChunker.chunk(parsed)
                    if (chunks.size <= 1) {
                        out += TimelineListItem.MessageSlice(row, blocks = chunks.firstOrNull(), chunkIndex = 0, totalChunks = 1)
                    } else {
                        chunks.forEachIndexed { idx, slice ->
                            out += TimelineListItem.MessageSlice(row, blocks = slice, chunkIndex = idx, totalChunks = chunks.size)
                        }
                    }
                }
            }
        }
    }
    return out
}

@Composable
private fun ChatBubbleRow(
    sessionKey: SessionKey,
    row: TranscriptRow.MessageRow,
    blocks: List<SpatialMarkdownBlock>?,
    isFirstChunk: Boolean,
    isLastChunk: Boolean,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val alignment = if (row.isUser) Alignment.End else Alignment.Start
    val surfaceColor = if (row.isUser) palette.userBubbleSurface else palette.assistantCardSurface
    val radius = SpatialTokens.CardRadius
    val bubbleShape = RoundedCornerShape(
        topStart = if (isFirstChunk) radius else 0.dp,
        topEnd = if (isFirstChunk) radius else 0.dp,
        bottomStart = if (isLastChunk) radius else 0.dp,
        bottomEnd = if (isLastChunk) radius else 0.dp,
    )

    Column(
        modifier = Modifier.fillMaxWidth(),
        horizontalAlignment = alignment,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = if (row.isUser) 660.dp else 760.dp)
                .clip(bubbleShape)
                .background(surfaceColor)
                .padding(
                    start = 20.dp,
                    end = 20.dp,
                    top = if (isFirstChunk) 14.dp else 6.dp,
                    bottom = if (isLastChunk) 14.dp else 6.dp,
                ),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            if (row.text.isNotEmpty()) {
                if (row.isUser) {
                    Text(
                        text = row.text,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                    )
                } else if (!blocks.isNullOrEmpty()) {
                    SpatialMarkdownBlocks(
                        blocks = blocks,
                        textColor = PicoTheme.colorScheme.labelPrimary,
                    )
                } else {
                    SpatialMarkdownText(
                        markdown = row.text,
                        textColor = PicoTheme.colorScheme.labelPrimary,
                    )
                }
            }
            if (isLastChunk && row.imageItemIds.isNotEmpty()) {
                SpatialChatImageStrip(
                    sessionKey = sessionKey,
                    imageItemIds = row.imageItemIds,
                    inlinePayloads = row.inlineImagePayloads,
                    onLoadChatImage = onLoadChatImage,
                    onOpenLightbox = onOpenLightbox,
                )
            } else if (isLastChunk && row.imageCount > 0) {
                Text(
                    text = pluralStringResource(R.plurals.spacepro_photo_count, row.imageCount, row.imageCount),
                    style = spatialMetaStyle(),
                    color = PicoTheme.colorScheme.labelSecondary,
                )
            }
            if (isLastChunk) {
                row.optimisticStatus?.let { status ->
                    val statusRes = when (status) {
                        OptimisticStatus.Processing -> R.string.spacepro_processing
                        OptimisticStatus.Held -> R.string.spacepro_held
                        OptimisticStatus.Delivered -> R.string.spacepro_delivered
                        OptimisticStatus.Failed -> R.string.spacepro_failed_to_send
                    }
                    val statusColor = when (status) {
                        OptimisticStatus.Processing -> palette.workingText
                        OptimisticStatus.Held -> palette.needsYouText
                        OptimisticStatus.Delivered -> PicoTheme.colorScheme.labelTertiary
                        OptimisticStatus.Failed -> palette.dangerAccent
                    }
                    Text(
                        text = stringResource(statusRes),
                        style = spatialMetaStyle(),
                        color = statusColor,
                    )
                }
            }
        }
    }
}

@Composable
private fun SpatialChatImageStrip(
    sessionKey: SessionKey,
    imageItemIds: List<String>,
    inlinePayloads: Map<String, ImagePayload>,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
) {
    LazyRow(
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        items(imageItemIds, key = { it }) { itemId ->
            SpatialChatImageThumbnail(
                sessionKey = sessionKey,
                itemId = itemId,
                inlinePayload = inlinePayloads[itemId],
                onLoadChatImage = onLoadChatImage,
                onOpenLightbox = onOpenLightbox,
            )
        }
    }
}

@Composable
private fun SpatialChatImageThumbnail(
    sessionKey: SessionKey,
    itemId: String,
    inlinePayload: ImagePayload?,
    onLoadChatImage: (suspend (SessionKey, String) -> ByteArray?)?,
    onOpenLightbox: (ImageBitmap) -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val previewDesc = stringResource(R.string.spacepro_image_preview_desc)
    var bitmap by remember(sessionKey, itemId) { mutableStateOf(SpatialImageCache.peek(sessionKey, itemId)) }
    var failed by remember(sessionKey, itemId) { mutableStateOf(false) }
    var retryNonce by remember(sessionKey, itemId) { mutableIntStateOf(0) }

    LaunchedEffect(sessionKey, itemId, inlinePayload, retryNonce) {
        if (bitmap != null) return@LaunchedEffect
        failed = false
        val cacheGeneration = SpatialImageCache.currentGeneration()
        val decoded = withContext(Dispatchers.IO) {
            SpatialImageCache.peek(sessionKey, itemId)
                ?: SpatialImageCache.decodeInlinePayload(
                    sessionKey = sessionKey,
                    itemId = itemId,
                    payload = inlinePayload,
                    expectedGeneration = cacheGeneration,
                )
                ?: onLoadChatImage?.invoke(sessionKey, itemId)?.let { bytes ->
                    SpatialImageCache.decodeAndCache(
                        sessionKey = sessionKey,
                        itemId = itemId,
                        bytes = bytes,
                        expectedGeneration = cacheGeneration,
                    )
                }
        }
        if (decoded != null) {
            bitmap = decoded
        } else {
            failed = true
        }
    }

    val shape = RoundedCornerShape(SpatialTokens.ControlRadius)
    val loaded = bitmap
    if (loaded != null) {
        Box(
            modifier = Modifier
                .widthIn(min = 140.dp, max = 300.dp)
                .heightIn(min = 100.dp, max = 210.dp)
                .clip(shape)
                .border(1.dp, palette.subtleBorder, shape)
                .spatialControlFocus(SpatialTokens.ControlRadius)
                .spatialHoverEffect()
                .clickable(role = Role.Button) { onOpenLightbox(loaded) }
                .semantics { contentDescription = previewDesc },
        ) {
            Image(
                bitmap = loaded,
                contentDescription = previewDesc,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize(),
            )
        }
    } else if (failed) {
        Row(
            modifier = Modifier
                .clip(shape)
                .background(palette.readingInset)
                .padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = stringResource(R.string.spacepro_image_failed),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            if (onLoadChatImage != null) {
                val retry: () -> Unit = { retryNonce++ }
                Button(
                    onClick = retry,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.controlFill,
                        contentColor = palette.primaryInk,
                    ),
                ) {
                    Text(stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }
    } else {
        Box(
            modifier = Modifier
                .widthIn(min = 160.dp)
                .heightIn(min = 96.dp)
                .clip(shape)
                .background(palette.readingInset)
                .padding(16.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(R.string.spacepro_image_loading),
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }
    }
}

@Composable
private fun SpatialImageLightbox(
    bitmap: ImageBitmap,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    var zoom by remember(bitmap) { mutableFloatStateOf(SpatialLightboxPan.MIN_ZOOM) }
    var panX by remember(bitmap) { mutableFloatStateOf(0f) }
    var panY by remember(bitmap) { mutableFloatStateOf(0f) }
    var viewportSize by remember(bitmap) { mutableStateOf(IntSize.Zero) }
    LaunchedEffect(zoom, viewportSize) {
        val (nx, ny) = SpatialLightboxPan.clampOffset(
            offsetX = panX,
            offsetY = panY,
            zoom = zoom,
            viewportWidthPx = viewportSize.width.toFloat(),
            viewportHeightPx = viewportSize.height.toFloat(),
            imageWidthPx = bitmap.width.toFloat(),
            imageHeightPx = bitmap.height.toFloat(),
        )
        panX = nx
        panY = ny
    }
    val secondaryColors = ButtonDefaults.buttonColors(
        containerColor = palette.controlFill,
        contentColor = palette.primaryInk,
    )
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(20.dp)
            .adaptiveGlassSurface(
                fill = palette.floatingGlass,
                rim = palette.rimLight,
                radius = SpatialTokens.CardRadius,
            )
            .padding(18.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = "${(zoom * 100).toInt()}%",
                style = spatialMetaStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
                modifier = Modifier.weight(1f),
            )
            Button(
                onClick = { zoom = (zoom - SpatialLightboxPan.ZOOM_STEP).coerceAtLeast(SpatialLightboxPan.MIN_ZOOM) },
                enabled = zoom > SpatialLightboxPan.MIN_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_out), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = { zoom = SpatialLightboxPan.MIN_ZOOM },
                enabled = zoom != SpatialLightboxPan.MIN_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_reset), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = { zoom = (zoom + SpatialLightboxPan.ZOOM_STEP).coerceAtMost(SpatialLightboxPan.MAX_ZOOM) },
                enabled = zoom < SpatialLightboxPan.MAX_ZOOM,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
                colors = secondaryColors,
            ) { Text(stringResource(R.string.spacepro_image_zoom_in), style = spatialMetaStyle(), maxLines = 1) }
            Button(
                onClick = onDismiss,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(containerColor = palette.accent, contentColor = Color.White),
            ) { Text(stringResource(R.string.spacepro_close), style = spatialBodyStyle(), maxLines = 1) }
        }
        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                .background(palette.canvasSurface)
                .onSizeChanged { measured ->
                    viewportSize = measured
                    val (nx, ny) = SpatialLightboxPan.clampOffset(
                        offsetX = panX,
                        offsetY = panY,
                        zoom = zoom,
                        viewportWidthPx = measured.width.toFloat(),
                        viewportHeightPx = measured.height.toFloat(),
                        imageWidthPx = bitmap.width.toFloat(),
                        imageHeightPx = bitmap.height.toFloat(),
                    )
                    panX = nx
                    panY = ny
                }
                .pointerInput(zoom, viewportSize) {
                    if (zoom <= SpatialLightboxPan.MIN_ZOOM) return@pointerInput
                    detectDragGestures { change, dragAmount ->
                        change.consume()
                        val (nx, ny) = SpatialLightboxPan.clampOffset(
                            offsetX = panX + dragAmount.x,
                            offsetY = panY + dragAmount.y,
                            zoom = zoom,
                            viewportWidthPx = viewportSize.width.toFloat(),
                            viewportHeightPx = viewportSize.height.toFloat(),
                            imageWidthPx = bitmap.width.toFloat(),
                            imageHeightPx = bitmap.height.toFloat(),
                        )
                        panX = nx
                        panY = ny
                    }
                }
                .padding(12.dp),
            contentAlignment = Alignment.Center,
        ) {
            Image(
                bitmap = bitmap,
                contentDescription = stringResource(R.string.spacepro_image_preview_desc),
                contentScale = ContentScale.Fit,
                modifier = Modifier
                    .fillMaxSize()
                    .graphicsLayer(
                        scaleX = zoom,
                        scaleY = zoom,
                        translationX = panX,
                        translationY = panY,
                    ),
            )
        }
    }
}

/** One photo waiting in the composer: what it is doing in plain words, Remove, and Retry when that can help. */
@Composable
private fun PendingPhotoTile(
    photo: PendingPhoto,
    onRemove: () -> Unit,
    onRetry: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val state = photo.state
    val (label, color) = when (state) {
        PhotoState.Capturing -> stringResource(R.string.spacepro_photo_capturing) to palette.workingText
        PhotoState.Staging, PhotoState.Uploading ->
            stringResource(R.string.spacepro_photo_uploading) to palette.workingText
        is PhotoState.Ready -> stringResource(R.string.spacepro_photo_ready) to palette.positiveText
        is PhotoState.Failed -> stringResource(photoFailureTextRes(state.reason)) to palette.dangerAccent
    }
    Row(
        modifier = Modifier
            .widthIn(max = SpatialTokens.PhotoTileMaxWidth)
            .readingSurface(fill = palette.readingInset)
            .padding(SpatialTokens.CardInset),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CardInset),
    ) {
        SpatialLeadingIcon(R.drawable.ic_spacepro_camera)
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = color,
            maxLines = 3,
            modifier = Modifier.weight(1f, fill = false),
        )
        val secondaryColors = ButtonDefaults.buttonColors(
            containerColor = PicoTheme.colorScheme.fillSecondary,
            contentColor = PicoTheme.colorScheme.labelPrimary,
        )
        if (state is PhotoState.Failed && state.retryable) {
            Button(
                onClick = onRetry,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = secondaryColors,
            ) {
                Text(text = stringResource(R.string.spacepro_retry), style = spatialMetaStyle(), maxLines = 1)
            }
        }
        Button(
            onClick = onRemove,
            size = ButtonDefaults.Regular,
            modifier = Modifier.spatialHitTarget(),
            colors = secondaryColors,
            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_close) },
        ) {
            Text(text = stringResource(R.string.spacepro_photo_remove), style = spatialMetaStyle(), maxLines = 1)
        }
    }
}

/** Super Rule 2: collapsed by default into one expandable summary line; manual inspection always available. */
@Composable
private fun CollapsedToolsRow(
    row: TranscriptRow.ToolGroupRow,
    expanded: Boolean,
    onToggle: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .defaultMinSize(minHeight = SpatialTokens.CompactHitMin)
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .spatialControlFocus()
            .spatialHoverEffect()
            .clickable(onClick = onToggle)
            .padding(horizontal = 18.dp, vertical = 14.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        val label = if (expanded) {
            stringResource(R.string.spacepro_tools_summary_expanded, row.steps.size)
        } else {
            stringResource(R.string.spacepro_tools_summary_collapsed, row.steps.size)
        }
        Text(
            text = label,
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
        )
        val reduceMotion = LocalSpatialReduceMotion.current
        AnimatedVisibility(
            visible = expanded,
            enter = SpatialMotion.revealEnter(reduceMotion),
            exit = SpatialMotion.revealExit(reduceMotion),
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                row.steps.forEach { step ->
                    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(
                            text = step.name,
                            style = spatialMetaStyle(),
                            color = if (step.isError) palette.dangerAccent else PicoTheme.colorScheme.labelPrimary,
                        )
                        if (step.detail.isNotBlank()) {
                            Text(
                                text = step.detail,
                                style = spatialMetaStyle(),
                                color = PicoTheme.colorScheme.labelSecondary,
                            )
                        }
                    }
                }
            }
        }
    }
}
