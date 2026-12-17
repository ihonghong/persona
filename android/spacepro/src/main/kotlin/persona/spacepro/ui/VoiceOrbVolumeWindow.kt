package persona.spacepro.ui

import android.os.Build
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.pico.spatial.core.ecs.resource.ResourceLoadingException
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.foundation.content.SpatialView
import com.pico.spatial.ui.foundation.effect3d.scale3D
import com.pico.spatial.ui.foundation.hover.spatialHoverEffect
import com.pico.spatial.ui.foundation.layout.Box3D
import com.pico.spatial.ui.foundation.layout.DepthAlignment
import com.pico.spatial.ui.foundation.layout.offset
import com.pico.spatial.ui.foundation.layout.requiredDepth
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceEngineSource
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.toVoiceOrbWindowSlice
import persona.spacepro.voice.VoiceOrbState as RecognitionState
import persona.spacepro.voice.VoiceOrbVisuals
import kotlin.math.roundToInt

/**
 * Detached volumetric Spatial Voice Orb (`Form.Volumetric`):
 * suspends the 3D PBR + unlit core orb freely in open 3D space (zero 2D card slicing through the sphere),
 * paired with a Z-elevated Cloud Crystal control pill underneath.
 * High-frequency 30 Hz mic RMS/bands are collected strictly inside leaf composables so this window root
 * never recomposes on audio ticks.
 */
@Composable
fun VoiceOrbVolumeWindow(
    controller: SpatialAppController,
    modifier: Modifier = Modifier,
) {
    val initialSlice = remember(controller) { controller.state.value.toVoiceOrbWindowSlice() }
    val sliceFlow = remember(controller) {
        controller.state.map(SpatialUiState::toVoiceOrbWindowSlice).distinctUntilChanged()
    }
    val slice by sliceFlow.collectAsState(initial = initialSlice)
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current

    // Only stop the voice engine when closing the orb if inline composer dictation does not own it.
    DisposableEffect(controller) {
        onDispose {
            if (controller.state.value.activeDictationSessionKey == null) {
                controller.cancelVoiceListening()
            }
        }
    }

    val voice = slice.voiceState
    val recognition = slice.voiceOrb
    val confirmHaptic = rememberSpatialConfirmHaptic()
    val playSound = rememberSpatialAudioFeedback()

    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(horizontal = 18.dp, vertical = 12.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(12.dp, Alignment.CenterVertically),
    ) {
        // Free-floating 3D Volumetric Audio-Reactive Orb (unobstructed in open 3D space)
        VolumetricAudioOrb(
            voice = voice,
            recognition = recognition,
            meterFlow = controller.voiceMeter,
            onTapOrb = {
                if (voice.permissionRequired || voice.status == VoiceCaptureStatus.PermissionRequired) {
                    controller.requestRecordAudioPermission(context)
                } else {
                    confirmHaptic()
                    playSound(if (voice.isListening) SpatialSoundCue.Off else SpatialSoundCue.On)
                    controller.toggleVoiceListening(context)
                }
            },
        )

        // Floating Z-elevated Cloud Crystal Control Pill suspended cleanly beneath the 3D sphere
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .offset(z = 16.dp)
                .adaptiveGlassSurface(
                    fill = palette.floatingGlass,
                    rim = palette.rimLight,
                    radius = SpatialTokens.WindowRadius,
                    elevation = 6.dp,
                )
                .padding(horizontal = 20.dp, vertical = 16.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Column(
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                val statusTitle = when (voice.status) {
                    VoiceCaptureStatus.Listening -> stringResource(R.string.spacepro_voice_orb_listening_title)
                    VoiceCaptureStatus.Processing -> stringResource(R.string.spacepro_voice_orb_processing_title)
                    VoiceCaptureStatus.PermissionRequired -> stringResource(R.string.spacepro_voice_orb_permission_title)
                    VoiceCaptureStatus.Error, VoiceCaptureStatus.Idle -> stringResource(R.string.spacepro_voice_orb_ready_title)
                }
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    Text(
                        text = statusTitle,
                        style = spatialTitleStyle(),
                        color = when (voice.status) {
                            VoiceCaptureStatus.Listening -> palette.accent
                            VoiceCaptureStatus.Processing -> palette.workingText
                            VoiceCaptureStatus.Error -> palette.dangerAccent
                            else -> PicoTheme.colorScheme.labelPrimary
                        },
                        maxLines = 1,
                    )
                    if (voice.engineSource != VoiceEngineSource.None) {
                        val badgeRes = when (voice.engineSource) {
                            VoiceEngineSource.HubDictation -> R.string.spacepro_voice_engine_hub
                            VoiceEngineSource.DeviceRecognizer -> R.string.spacepro_voice_engine_device
                            VoiceEngineSource.MicOnly -> R.string.spacepro_voice_engine_mic_only
                            VoiceEngineSource.None -> R.string.spacepro_voice_orb_ready_title
                        }
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                .background(palette.controlFill)
                                .padding(horizontal = 10.dp, vertical = 3.dp),
                        ) {
                            Text(
                                text = stringResource(badgeRes),
                                style = spatialMetaStyle(),
                                color = palette.secondaryInk,
                                maxLines = 1,
                            )
                        }
                    }
                }

                VoiceOrbStatusMeta(
                    voice = voice,
                    recognition = recognition,
                    meterFlow = controller.voiceMeter,
                )
            }

            LiveSpeechWaveformRibbon(
                meterFlow = controller.voiceMeter,
                isListening = voice.isListening,
            )

            val reduceMotion = LocalSpatialReduceMotion.current
            val transcript = voice.activeTranscript
            AnimatedVisibility(
                visible = transcript.isNotBlank(),
                enter = SpatialMotion.fadeEnter(reduceMotion),
                exit = SpatialMotion.fadeExit(reduceMotion),
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .background(palette.readingInset)
                        .padding(horizontal = 16.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Text(
                        text = transcript,
                        style = spatialBodyStyle(),
                        color = PicoTheme.colorScheme.labelPrimary,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            if (voice.permissionRequired || voice.status == VoiceCaptureStatus.PermissionRequired) {
                Button(
                    onClick = { controller.requestRecordAudioPermission(context) },
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialHitTarget(),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.accent,
                        contentColor = Color.White,
                    ),
                    leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_voice, tint = Color.White) },
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_voice_orb_grant_permission),
                        style = spatialBodyStyle(),
                        maxLines = 1,
                    )
                }
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.Center,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (transcript.isNotBlank()) {
                        Button(
                            onClick = {
                                confirmHaptic()
                                playSound(SpatialSoundCue.Success)
                                controller.sendVoiceTranscript()
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = palette.accent,
                                contentColor = Color.White,
                            ),
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_send, tint = Color.White) },
                        ) {
                            Text(
                                text = stringResource(R.string.spacepro_voice_orb_send),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                    } else {
                        val listenBg = if (voice.isListening) palette.cautionContainer else palette.accent
                        val listenFg = if (voice.isListening) palette.cautionText else Color.White
                        Button(
                            onClick = {
                                confirmHaptic()
                                playSound(if (voice.isListening) SpatialSoundCue.Off else SpatialSoundCue.On)
                                controller.toggleVoiceListening(context)
                            },
                            size = ButtonDefaults.Regular,
                            modifier = Modifier.spatialCompactHitTarget(),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = listenBg,
                                contentColor = listenFg,
                            ),
                            leadingIcon = { SpatialLeadingIcon(R.drawable.ic_spacepro_voice, tint = listenFg) },
                        ) {
                            Text(
                                text = stringResource(
                                    if (voice.isListening) R.string.spacepro_voice_orb_stop
                                    else R.string.spacepro_voice_orb_listen,
                                ),
                                style = spatialMetaStyle(),
                                maxLines = 1,
                            )
                        }
                    }

                    // Separated (>= 24 dp) 1-pinch Interrupt control
                    Spacer(modifier = Modifier.width(SpatialTokens.DestructiveGap))
                    Button(
                        onClick = {
                            playSound(SpatialSoundCue.Close)
                            controller.interruptVoiceOrAssistant()
                        },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.dangerContainer,
                            contentColor = palette.dangerAccent,
                        ),
                        leadingIcon = {
                            SpatialLeadingIcon(R.drawable.ic_spacepro_stop, tint = palette.dangerAccent)
                        },
                    ) {
                        Text(
                            text = stringResource(R.string.spacepro_voice_orb_interrupt),
                            style = spatialMetaStyle(),
                            maxLines = 1,
                        )
                    }
                }
            }

            if (voice.status == VoiceCaptureStatus.Idle && transcript.isBlank()) {
                val statusPrompt = stringResource(R.string.spacepro_voice_prompt_status)
                val summaryPrompt = stringResource(R.string.spacepro_voice_prompt_summary)
                Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Button(
                        onClick = { controller.dispatchQuickVoicePrompt(context, statusPrompt) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_state_needs_you), style = spatialMetaStyle())
                    }
                    Button(
                        onClick = { controller.dispatchQuickVoicePrompt(context, summaryPrompt) },
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = palette.controlFill,
                            contentColor = palette.primaryInk,
                        ),
                    ) {
                        Text(stringResource(R.string.spacepro_nav_agents), style = spatialMetaStyle())
                    }
                }
            }
        }
    }
}

@Composable
private fun VoiceOrbStatusMeta(
    voice: VoiceOrbState,
    recognition: RecognitionState,
    meterFlow: StateFlow<VoiceMeterFrame>,
) {
    val palette = LocalSpatialPalette.current
    val meter by meterFlow.collectAsState()
    val micLevelPct = if (voice.isListening) (meter.rms * 100f).roundToInt().coerceIn(0, 100) else 0
    val statusMeta = when {
        voice.status == VoiceCaptureStatus.PermissionRequired ->
            stringResource(R.string.spacepro_voice_orb_permission_desc)
        voice.engineSource == VoiceEngineSource.MicOnly && voice.isListening ->
            stringResource(R.string.spacepro_voice_mic_only_ime_hint)
        recognition is RecognitionState.Unavailable -> stringResource(
            when (recognition.reason) {
                RecognitionState.Reason.Permission -> R.string.spacepro_voice_orb_permission_denied
                RecognitionState.Reason.NotConnected -> R.string.spacepro_voice_orb_not_connected
                RecognitionState.Reason.Recognizer -> R.string.spacepro_voice_orb_unavailable
            },
        )
        voice.status == VoiceCaptureStatus.Error ->
            localizedVoiceError(voice.errorMessage)
        recognition is RecognitionState.Error ->
            stringResource(R.string.spacepro_voice_orb_error)
        voice.isListening && voice.aecAttached ->
            "${stringResource(R.string.spacepro_voice_orb_mic_live, micLevelPct)} · ${stringResource(R.string.spacepro_voice_orb_aec_active)}"
        voice.isListening ->
            stringResource(R.string.spacepro_voice_orb_mic_live, micLevelPct)
        else -> stringResource(R.string.spacepro_voice_orb_speak_hint)
    }
    Text(
        text = statusMeta,
        style = spatialMetaStyle(),
        color = if (voice.status == VoiceCaptureStatus.Error) palette.dangerAccent else PicoTheme.colorScheme.labelSecondary,
        maxLines = 2,
        overflow = TextOverflow.Ellipsis,
    )
}

@Composable
private fun VolumetricAudioOrb(
    voice: VoiceOrbState,
    recognition: RecognitionState,
    meterFlow: StateFlow<VoiceMeterFrame>,
    onTapOrb: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val meter by meterFlow.collectAsState()
    val targetRms = if (voice.isListening) meter.rms.coerceIn(0f, 1f) else 0f
    val smoothRms by animateFloatAsState(
        targetValue = targetRms,
        animationSpec = SpatialMotion.floatSpec(reduceMotion),
        label = "voice_rms_spring",
    )
    val tint = when {
        voice.status == VoiceCaptureStatus.Error -> palette.dangerAccent
        voice.status == VoiceCaptureStatus.Processing -> palette.workingDot
        voice.isListening && meter.speechDetected -> palette.accent
        voice.isListening -> palette.unreadDot
        else -> palette.accent
    }
    val orbScale = 1f + if (voice.isListening && !reduceMotion) smoothRms * 0.16f else 0f

    val isPicoDevice = remember {
        Build.MANUFACTURER.contains("pico", ignoreCase = true) ||
            Build.BRAND.contains("pico", ignoreCase = true)
    }

    Box3D(
        modifier = Modifier
            .size(SpatialTokens.OrbSlot)
            .spatialControlFocus(SpatialTokens.PillRadius)
            .spatialHoverEffect()
            .clickable(role = Role.Button, onClick = onTapOrb),
        depthAlignment = DepthAlignment.DepthCenter,
    ) {
        var sceneFailed by remember { mutableStateOf(false) }
        if (isPicoDevice && !sceneFailed) {
            VoiceOrb3D(
                orb = recognition,
                liveRms = if (voice.isListening) smoothRms else 0f,
                onSceneFailed = { sceneFailed = true },
                modifier = Modifier.size(SpatialTokens.OrbStage).scale3D(orbScale),
            )
        } else {
            Canvas(
                modifier = Modifier.size(SpatialTokens.OrbStage).scale3D(orbScale),
            ) {
                val radius = size.minDimension * 0.44f
                val haloRadius = radius * (1.08f + smoothRms * 0.14f)
                drawCircle(
                    brush = Brush.radialGradient(
                        colors = listOf(tint.copy(alpha = 0.28f), Color.Transparent),
                        center = center,
                        radius = haloRadius,
                    ),
                    center = center,
                    radius = haloRadius,
                )
                val highlight = center - Offset(radius * 0.32f, radius * 0.44f)
                drawCircle(
                    brush = Brush.radialGradient(
                        colors = listOf(Color.White.copy(alpha = 0.94f), tint.copy(alpha = 0.58f), tint.copy(alpha = 0.90f)),
                        center = highlight,
                        radius = radius * 1.65f,
                    ),
                    center = center,
                    radius = radius,
                )
            }
        }
    }
}

/**
 * The 3D orb: built once in `initial`, restyled in `update` when the recognition visual or live RMS changes.
 * Explicitly binds the unwrapped Activity context around `SpatialView` so `ContextExtKt.findActivity`
 * always succeeds on PICO OS 6 regardless of upstream `LocalContext` wrappers.
 */
@Composable
private fun VoiceOrb3D(
    orb: RecognitionState,
    liveRms: Float,
    onSceneFailed: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val currentContext = LocalContext.current
    val reduceMotion = LocalSpatialReduceMotion.current
    val activityContext = remember(currentContext) {
        SpatialLocale.findActivity(currentContext) ?: currentContext
    }
    val visual = remember(orb, reduceMotion) {
        VoiceOrbVisuals.of(orb).let { if (reduceMotion) VoiceOrbVisuals.withoutMotion(it) else it }
    }
    val scene = remember { VoiceOrbScene() }
    var failed by remember { mutableStateOf(false) }
    DisposableEffect(scene) {
        onDispose { scene.close() }
    }
    CompositionLocalProvider(LocalContext provides activityContext) {
        SpatialView(
            modifier = modifier.requiredDepth(SpatialTokens.OrbStage),
            update = { _, _ ->
                if (!failed) {
                    scene.apply(visual)
                    scene.updateAudioLevel(liveRms)
                }
            },
            initial = { content, _ ->
                try {
                    content.addEntity(scene.create(visual))
                } catch (e: ResourceLoadingException) {
                    failed = true
                    onSceneFailed()
                }
            },
        )
    }
}

@Composable
private fun LiveSpeechWaveformRibbon(
    meterFlow: StateFlow<VoiceMeterFrame>,
    isListening: Boolean,
) {
    SpatialWaveformCanvas(
        meterFlow = meterFlow,
        active = isListening,
        modifier = Modifier
            .fillMaxWidth()
            .height(42.dp),
    )
}
