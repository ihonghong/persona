package persona.spacepro.voice

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.AudioAttributes
import android.media.AudioDeviceInfo
import android.media.AudioFocusRequest
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.MediaRecorder
import android.media.audiofx.AcousticEchoCanceler
import android.media.audiofx.NoiseSuppressor
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.speech.RecognitionListener
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.platform.LaunchActivity
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceEngineSource
import persona.spacepro.state.VoiceMeterFrame
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.ui.SpatialDictationHold
import java.io.IOException
import java.io.OutputStream
import kotlin.math.log10
import kotlin.math.sqrt

/** Pure PCM audio math & transcript-joining helpers shared by [SpaceProVoiceEngine] and JVM tests. */
object VoiceRmsMath {
    const val WAVEFORM_BAND_COUNT = 16
    private const val MIN_DBFS = -54.0
    private const val MAX_DBFS = -6.0
    private const val MAX_PCM_AMPLITUDE = 32768.0
    private const val SPEECH_THRESHOLD = 0.14f

    fun computeNormalizedRms(samples: ShortArray, count: Int): Float {
        if (count <= 0 || samples.isEmpty()) return 0f
        val safeCount = count.coerceAtMost(samples.size)
        var sumSquares = 0.0
        for (i in 0 until safeCount) {
            val v = samples[i].toDouble() / MAX_PCM_AMPLITUDE
            sumSquares += v * v
        }
        val rms = sqrt(sumSquares / safeCount)
        if (rms <= 1e-6) return 0f
        val dbfs = 20.0 * log10(rms)
        return ((dbfs - MIN_DBFS) / (MAX_DBFS - MIN_DBFS)).toFloat().coerceIn(0f, 1f)
    }

    private fun clampUnit(value: Float): Float = if (value.isFinite()) value.coerceIn(0f, 1f) else 0f

    fun smoothEnvelope(
        previous: Float,
        target: Float,
        attack: Float = 0.55f,
        release: Float = 0.22f,
    ): Float {
        val clampedPrev = clampUnit(previous)
        val clampedTarget = clampUnit(target)
        val alpha = clampUnit(if (clampedTarget >= clampedPrev) attack else release)
        return clampUnit(clampedPrev + (clampedTarget - clampedPrev) * alpha)
    }

    fun pushWaveformBand(
        bands: List<Float>,
        nextAmplitude: Float,
        bandCount: Int = WAVEFORM_BAND_COUNT,
    ): List<Float> {
        val safeCount = bandCount.coerceAtLeast(1)
        val clamped = clampUnit(nextAmplitude)
        val out = ArrayList<Float>(safeCount)
        val shift = bands.size - safeCount + 1
        for (i in 0 until safeCount - 1) {
            val src = i + shift
            out.add(if (src in bands.indices) clampUnit(bands[src]) else 0f)
        }
        out.add(clamped)
        return out
    }

    fun isSpeechEnergy(rmsNormalized: Float, threshold: Float = SPEECH_THRESHOLD): Boolean =
        rmsNormalized.isFinite() && rmsNormalized >= threshold

    fun normalizeRecognizerRmsDb(rmsdB: Float): Float =
        clampUnit((rmsdB + 2f) / 12f)

    /** Combines utterances without duplicating overlap or injecting spaces between CJK characters. */
    fun appendTranscript(existing: String, addition: String): String {
        val left = existing.trim()
        val right = addition.trim()
        if (right.isEmpty()) return left
        if (left.isEmpty()) return right
        if (left.endsWith(right)) return left
        return SpatialDictationHold.joinDraft(left, right)
    }
}

/** Pure input-device route classifier shared by [SpaceProVoiceEngine] and JVM unit tests. */
object VoiceAudioRouteDiagnostics {
    const val TYPE_BUILTIN_MIC = 15
    const val TYPE_WIRED_HEADSET = 3
    const val TYPE_BLUETOOTH_SCO = 7
    const val TYPE_USB_DEVICE = 11
    const val TYPE_USB_HEADSET = 22
    const val TYPE_BLE_HEADSET = 26

    fun classifyInputDeviceType(type: Int): String = when (type) {
        TYPE_BUILTIN_MIC -> "built_in_mic"
        TYPE_BLUETOOTH_SCO, TYPE_BLE_HEADSET -> "bluetooth_headset"
        TYPE_USB_HEADSET, TYPE_USB_DEVICE -> "usb_headset"
        TYPE_WIRED_HEADSET -> "wired_headset"
        else -> "other"
    }

    fun formatRouteLabel(type: Int, productName: CharSequence? = null): String {
        val kind = classifyInputDeviceType(type)
        val cleanName = productName?.toString()?.trim()?.take(48).orEmpty()
        return if (cleanName.isNotEmpty() && !cleanName.equals(kind, ignoreCase = true)) {
            "$kind ($cleanName)"
        } else {
            kind
        }
    }
}

/** Injectable AudioFocusRequest lifecycle bridge for PICO headset audio politeness and deterministic JVM testing. */
internal interface VoiceAudioFocusBridge {
    fun requestExclusiveVoiceFocus(context: Context, onFocusLost: () -> Unit): Any?
    fun abandonFocus(context: Context, token: Any)
    fun detectPrimaryInputRoute(context: Context): String
}

private object AndroidVoiceAudioFocusBridge : VoiceAudioFocusBridge {
    override fun requestExclusiveVoiceFocus(context: Context, onFocusLost: () -> Unit): Any? {
        val manager = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return null
        val attrs = AudioAttributes.Builder()
            .setUsage(AudioAttributes.USAGE_VOICE_COMMUNICATION)
            .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
            .build()
        val request = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_EXCLUSIVE)
            .setAudioAttributes(attrs)
            .setAcceptsDelayedFocusGain(false)
            .setOnAudioFocusChangeListener { change ->
                if (change == AudioManager.AUDIOFOCUS_LOSS || change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT) {
                    onFocusLost()
                }
            }
            .build()
        val granted = runCatching { manager.requestAudioFocus(request) }.getOrDefault(AudioManager.AUDIOFOCUS_REQUEST_FAILED)
        return if (granted == AudioManager.AUDIOFOCUS_REQUEST_GRANTED) request else null
    }

    override fun abandonFocus(context: Context, token: Any) {
        val manager = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        val request = token as? AudioFocusRequest ?: return
        val _ = runCatching { manager.abandonAudioFocusRequest(request) }
    }

    override fun detectPrimaryInputRoute(context: Context): String {
        val manager = context.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return ""
        val inputs = runCatching { manager.getDevices(AudioManager.GET_DEVICES_INPUTS) }.getOrNull() ?: return ""
        val preferred = inputs.firstOrNull {
            it.type == AudioDeviceInfo.TYPE_BLUETOOTH_SCO ||
                it.type == AudioDeviceInfo.TYPE_BLE_HEADSET ||
                it.type == AudioDeviceInfo.TYPE_USB_HEADSET ||
                it.type == AudioDeviceInfo.TYPE_WIRED_HEADSET
        } ?: inputs.firstOrNull { it.type == AudioDeviceInfo.TYPE_BUILTIN_MIC }
            ?: inputs.firstOrNull()
            ?: return ""
        return VoiceAudioRouteDiagnostics.formatRouteLabel(preferred.type, preferred.productName)
    }
}

/**
 * Provider-agnostic spatial voice capture & speech dictation engine for Persona Space Pro:
 * - Honors Persona Hub's `dictation_transcription_mode` (`auto` | `hub` | `device`): uses `/api/v1/assistant/dictation`
 *   when Hub dictation is ready, falls back seamlessly to standard Android `SpeechRecognizer` (`onDevice` -> default),
 *   and keeps real 16 kHz mono PCM `AudioRecord` + hardware AEC/NS running even if no STT service exists.
 * - Acquires explicit `AUDIOFOCUS_GAIN_TRANSIENT_EXCLUSIVE` focus during active capture and abandons it cleanly
 *   on stop, cancel, error, or teardown, yielding immediately on focus loss without losing transcribed words.
 * - Emits high-frequency (~30 Hz) audio levels on [onMeterChanged] (never mutating root `SpatialUiState` at 30 Hz).
 * - Invokes all external callbacks strictly outside [lock] to prevent lock-order inversions.
 */
class SpaceProVoiceEngine internal constructor(
    private val scope: CoroutineScope,
    private val onStateChanged: (VoiceOrbState) -> Unit,
    private val onAutoSendTranscript: (String) -> Unit,
    private val onMeterChanged: (VoiceMeterFrame) -> Unit = {},
    private val hubDictationProvider: () -> HubDictationConfig? = { null },
    private val allowDeviceFallbackProvider: () -> Boolean = { true },
    private val audioFocusBridge: VoiceAudioFocusBridge,
) {
    constructor(
        scope: CoroutineScope,
        onStateChanged: (VoiceOrbState) -> Unit,
        onAutoSendTranscript: (String) -> Unit,
        onMeterChanged: (VoiceMeterFrame) -> Unit = {},
        hubDictationProvider: () -> HubDictationConfig? = { null },
        allowDeviceFallbackProvider: () -> Boolean = { true },
    ) : this(
        scope = scope,
        onStateChanged = onStateChanged,
        onAutoSendTranscript = onAutoSendTranscript,
        onMeterChanged = onMeterChanged,
        hubDictationProvider = hubDictationProvider,
        allowDeviceFallbackProvider = allowDeviceFallbackProvider,
        audioFocusBridge = AndroidVoiceAudioFocusBridge,
    )

    private val lock = Any()
    private val mainHandler: Handler by lazy { Handler(Looper.getMainLooper()) }

    private var sessionGen: Long = 0L
    private var captureJob: Job? = null
    private var finishTimeoutJob: Job? = null
    private var hubReadyTimeoutJob: Job? = null
    private var hubDictationSession: HubDictationSession? = null
    private var speechRecognizer: SpeechRecognizer? = null
    private var audioPipeOutput: OutputStream? = null
    private var audioPipeReadFd: ParcelFileDescriptor? = null
    private var audioPipeWriteFd: ParcelFileDescriptor? = null
    private var activeFocusContext: Context? = null
    private var activeFocusToken: Any? = null
    private var activeLanguageTag: String = ""
    private var autoSendWhenFinished: Boolean = false
    private var fallenBackToSystemRecognizer: Boolean = false
    private var fallenBackFromPipe: Boolean = false
    private var currentState: VoiceOrbState = VoiceOrbState()

    fun hasRecordAudioPermission(context: Context): Boolean =
        ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED

    fun start(context: Context, languageTag: String) {
        val appContext = context.applicationContext
        if (!hasRecordAudioPermission(appContext)) {
            if (!LaunchActivity.requestRecordAudioPermission(appContext)) {
                VoicePermissionActivity.launch(appContext)
            }
            publishState {
                it.copy(
                    status = VoiceCaptureStatus.PermissionRequired,
                    isListening = false,
                    aecAttached = false,
                    isSpeechDetected = false,
                    engineSource = VoiceEngineSource.None,
                    permissionRequired = true,
                    errorMessage = "record_audio_permission_required",
                )
            }
            onMeterChanged(VoiceMeterFrame.Silent)
            return
        }

        val gen: Long
        val priorFocus: Pair<Context, Any>?
        synchronized(lock) {
            priorFocus = teardownLocked(destroyRecognizer = true)
            sessionGen += 1
            gen = sessionGen
            activeLanguageTag = languageTag
            autoSendWhenFinished = false
            fallenBackToSystemRecognizer = false
            fallenBackFromPipe = false
        }
        abandonFocusOffLock(priorFocus)

        val focusToken = runCatching {
            audioFocusBridge.requestExclusiveVoiceFocus(appContext) {
                if (isCurrentGen(gen)) stop(autoSend = false)
            }
        }.getOrNull()
        val staleFocusToAbandon: Pair<Context, Any>? = synchronized(lock) {
            if (sessionGen == gen && focusToken != null) {
                activeFocusContext = appContext
                activeFocusToken = focusToken
                null
            } else if (focusToken != null) {
                appContext to focusToken
            } else {
                null
            }
        }
        abandonFocusOffLock(staleFocusToAbandon)
        if (!isCurrentGen(gen)) return

        val initialRoute = runCatching { audioFocusBridge.detectPrimaryInputRoute(appContext) }.getOrDefault("")
        val hubConfig = runCatching { hubDictationProvider() }.getOrNull()
        val allowDevice = runCatching { allowDeviceFallbackProvider() }.getOrDefault(true)
        val hasStt = allowDevice && isAnyRecognizerAvailable(appContext)
        publishState {
            VoiceOrbState(
                status = VoiceCaptureStatus.Listening,
                isListening = true,
                speechRecognizerAvailable = hubConfig != null || hasStt,
                engineSource = when {
                    hubConfig != null -> VoiceEngineSource.HubDictation
                    hasStt -> VoiceEngineSource.DeviceRecognizer
                    else -> VoiceEngineSource.MicOnly
                },
                permissionRequired = false,
                partialTranscript = "",
                finalTranscript = it.finalTranscript,
                errorMessage = null,
                inputRouteLabel = initialRoute,
            )
        }
        onMeterChanged(VoiceMeterFrame.Silent)
        if (!isCurrentGen(gen)) return

        if (hubConfig != null) {
            startHubDictation(appContext, gen, hubConfig, languageTag)
        } else if (hasStt) {
            startSpeechRecognizer(appContext, gen, useOnDevice = isOnDeviceAvailable(appContext), usePipe = true)
        }
        if (isCurrentGen(gen)) {
            startAudioRecordLoop(appContext, gen)
        }
    }

    /** Gracefully stops mic capture and allows in-flight STT up to 1.8 s to emit final text. */
    fun stop(autoSend: Boolean = false) {
        val gen: Long
        val recognizer: SpeechRecognizer?
        val hubSession: HubDictationSession?
        var immediateSend: String? = null
        var snapshotToEmit: VoiceOrbState? = null
        var focusToAbandon: Pair<Context, Any>? = null
        synchronized(lock) {
            if (!currentState.isListening && currentState.status != VoiceCaptureStatus.Processing) {
                focusToAbandon = detachFocusLocked()
                if (autoSend && currentState.activeTranscript.isNotBlank()) {
                    immediateSend = currentState.activeTranscript
                    currentState = currentState.copy(partialTranscript = "", finalTranscript = "")
                    snapshotToEmit = currentState
                }
                gen = -1L
                recognizer = null
                hubSession = null
            } else {
                gen = sessionGen
                autoSendWhenFinished = autoSend
                stopAudioCaptureOnlyLocked()
                recognizer = speechRecognizer
                hubSession = hubDictationSession
            }
        }
        abandonFocusOffLock(focusToAbandon)
        snapshotToEmit?.let(onStateChanged)
        immediateSend?.let {
            onAutoSendTranscript(it)
            return
        }
        if (gen < 0L) return

        onMeterChanged(VoiceMeterFrame.Silent)
        if (recognizer == null && hubSession == null) {
            finalizeToIdle(gen, deliverAutoSend = autoSend)
            return
        }

        publishState {
            it.copy(
                status = VoiceCaptureStatus.Processing,
                isListening = false,
                isSpeechDetected = false,
            )
        }
        hubSession?.let { ignoreError { it.stop() } }
        recognizer?.let { rec -> mainHandler.post { ignoreError { rec.stopListening() } } }
        synchronized(lock) {
            if (sessionGen == gen) {
                finishTimeoutJob?.cancel()
                finishTimeoutJob = scope.launch {
                    delay(FINISH_GRACE_MS)
                    finalizeToIdle(gen, deliverAutoSend = autoSend)
                }
            }
        }
    }

    /** Immediately halts audio capture and STT without auto-sending pending partial text. */
    fun cancel() {
        var focusToAbandon: Pair<Context, Any>? = null
        val cancelGen: Long
        val next = synchronized(lock) {
            sessionGen += 1
            cancelGen = sessionGen
            autoSendWhenFinished = false
            focusToAbandon = teardownLocked(destroyRecognizer = true)
            currentState = currentState.copy(
                status = VoiceCaptureStatus.Idle,
                isListening = false,
                aecAttached = false,
                isSpeechDetected = false,
                engineSource = VoiceEngineSource.None,
                partialTranscript = "",
                errorMessage = null,
                inputRouteLabel = "",
            )
            currentState
        }
        abandonFocusOffLock(focusToAbandon)
        if (!isCurrentGen(cancelGen)) return
        onMeterChanged(VoiceMeterFrame.Silent)
        onStateChanged(next)
    }

    internal fun seedListeningStateForTest(state: VoiceOrbState, focusContext: Context? = null, focusToken: Any? = null) {
        val next = synchronized(lock) {
            sessionGen += 1
            activeFocusContext = focusContext
            activeFocusToken = focusToken
            currentState = state
            currentState
        }
        onStateChanged(next)
    }

    fun clearTranscript() {
        publishState { it.copy(partialTranscript = "", finalTranscript = "", errorMessage = null) }
    }

    fun onPermissionResult(context: Context, granted: Boolean, languageTag: String) {
        if (granted) {
            publishState { it.copy(permissionRequired = false, errorMessage = null) }
            start(context, languageTag)
        } else {
            publishState {
                it.copy(
                    status = VoiceCaptureStatus.PermissionRequired,
                    isListening = false,
                    permissionRequired = true,
                    errorMessage = "record_audio_permission_denied",
                )
            }
        }
    }

    @SuppressLint("MissingPermission")
    private fun startAudioRecordLoop(context: Context, gen: Long) {
        val job = scope.launch(Dispatchers.IO) {
            if (!isCurrentGen(gen)) return@launch
            if (!hasRecordAudioPermission(context)) {
                val focusToAbandon = synchronized(lock) {
                    if (sessionGen == gen) teardownLocked(destroyRecognizer = true) else null
                }
                abandonFocusOffLock(focusToAbandon)
                publishStateIfGen(gen) {
                    it.copy(
                        status = VoiceCaptureStatus.PermissionRequired,
                        isListening = false,
                        aecAttached = false,
                        isSpeechDetected = false,
                        engineSource = VoiceEngineSource.None,
                        permissionRequired = true,
                        errorMessage = "record_audio_permission_required",
                        inputRouteLabel = "",
                    )
                }
                return@launch
            }

            val audioRecord = createAudioRecord()
            if (audioRecord == null) {
                var focusToAbandon: Pair<Context, Any>? = null
                val hasRec = synchronized(lock) {
                    val recActive = speechRecognizer != null
                    if (!recActive && sessionGen == gen) {
                        focusToAbandon = teardownLocked(destroyRecognizer = true)
                    }
                    recActive
                }
                abandonFocusOffLock(focusToAbandon)
                publishStateIfGen(gen) {
                    it.copy(
                        status = if (hasRec) VoiceCaptureStatus.Listening else VoiceCaptureStatus.Error,
                        isListening = hasRec,
                        aecAttached = false,
                        engineSource = if (hasRec) it.engineSource else VoiceEngineSource.None,
                        errorMessage = if (hasRec) null else "audio_record_init_failed",
                        inputRouteLabel = if (hasRec) it.inputRouteLabel else "",
                    )
                }
                return@launch
            }

            var aec: AcousticEchoCanceler? = null
            var ns: NoiseSuppressor? = null
            var aecEnabled = false
            try {
                if (AcousticEchoCanceler.isAvailable()) {
                    aec = runCatching {
                        AcousticEchoCanceler.create(audioRecord.audioSessionId)?.apply { enabled = true }
                    }.getOrNull()
                    aecEnabled = aec?.enabled == true
                }
                if (NoiseSuppressor.isAvailable()) {
                    ns = runCatching {
                        NoiseSuppressor.create(audioRecord.audioSessionId)?.apply { enabled = true }
                    }.getOrNull()
                }
                publishStateIfGen(gen) { it.copy(aecAttached = aecEnabled) }
                if (!isCurrentGen(gen)) return@launch
                audioRecord.startRecording()
                val routedLabel = runCatching {
                    audioRecord.routedDevice?.let { dev ->
                        VoiceAudioRouteDiagnostics.formatRouteLabel(dev.type, dev.productName)
                    }
                }.getOrNull()
                if (!routedLabel.isNullOrBlank()) {
                    publishStateIfGen(gen) { it.copy(inputRouteLabel = routedLabel) }
                }

                val pcmShorts = ShortArray(FRAME_SAMPLES)
                val pcmBytes = ByteArray(FRAME_SAMPLES * 2)
                val ring = FloatArray(VoiceRmsMath.WAVEFORM_BAND_COUNT)
                var ringWrite = 0
                var smoothedRms = 0f
                var lastUiPublishNs = 0L

                while (isActive && isCurrentGen(gen)) {
                    val read = audioRecord.read(pcmShorts, 0, pcmShorts.size)
                    if (read <= 0) {
                        if (read == AudioRecord.ERROR_INVALID_OPERATION || read == AudioRecord.ERROR_BAD_VALUE) break
                        continue
                    }

                    var pipeOut: OutputStream? = null
                    var hubSession: HubDictationSession? = null
                    synchronized(lock) {
                        if (sessionGen == gen) {
                            pipeOut = audioPipeOutput
                            hubSession = hubDictationSession
                        }
                    }
                    val hubReady = hubSession?.isReady == true
                    if (pipeOut != null || hubReady) {
                        for (i in 0 until read) {
                            val sample = pcmShorts[i].toInt()
                            pcmBytes[i * 2] = (sample and 0xFF).toByte()
                            pcmBytes[i * 2 + 1] = ((sample ushr 8) and 0xFF).toByte()
                        }
                        val byteCount = read * 2
                        if (hubSession != null && hubReady) {
                            hubSession.sendPcm(pcmBytes, byteCount) {
                                stop(autoSend = false)
                            }
                        }
                        if (pipeOut != null) {
                            try {
                                pipeOut.write(pcmBytes, 0, byteCount)
                            } catch (_: IOException) {
                                closePipeOutputLocked(gen)
                            }
                        }
                    }

                    val frameRms = VoiceRmsMath.computeNormalizedRms(pcmShorts, read)
                    smoothedRms = VoiceRmsMath.smoothEnvelope(smoothedRms, frameRms)

                    val nowNs = System.nanoTime()
                    if (nowNs - lastUiPublishNs >= UI_PUBLISH_INTERVAL_NS) {
                        lastUiPublishNs = nowNs
                        ring[ringWrite] = smoothedRms
                        ringWrite = (ringWrite + 1) % ring.size
                        val bands = ArrayList<Float>(ring.size)
                        for (k in 0 until ring.size) {
                            bands.add(ring[(ringWrite + k) % ring.size])
                        }
                        onMeterChanged(
                            VoiceMeterFrame(
                                rms = smoothedRms,
                                bands = bands,
                                speechDetected = VoiceRmsMath.isSpeechEnergy(smoothedRms),
                                aecAttached = aecEnabled,
                            ),
                        )
                    }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                val (hasRec, focusToAbandon) = synchronized(lock) {
                    val rec = speechRecognizer != null
                    val focus = if (!rec && sessionGen == gen) detachFocusLocked() else null
                    rec to focus
                }
                abandonFocusOffLock(focusToAbandon)
                publishStateIfGen(gen) { current ->
                    if (current.isListening && !hasRec) {
                        current.copy(
                            status = VoiceCaptureStatus.Error,
                            isListening = false,
                            errorMessage = "audio_record_failed",
                        )
                    } else {
                        current
                    }
                }
            } finally {
                ignoreError { audioRecord.stop() }
                ignoreError { aec?.release() }
                ignoreError { ns?.release() }
                ignoreError { audioRecord.release() }
                closePipeOutputLocked(gen)
            }
        }
        synchronized(lock) {
            if (sessionGen == gen) captureJob = job else job.cancel()
        }
    }

    @SuppressLint("MissingPermission")
    private fun createAudioRecord(): AudioRecord? {
        val minBytes = AudioRecord.getMinBufferSize(SAMPLE_RATE_HZ, CHANNEL_CONFIG, AUDIO_ENCODING)
        val bufferBytes = maxOf(if (minBytes > 0) minBytes * 2 else FRAME_SAMPLES * 4, FRAME_SAMPLES * 8)
        for (source in AUDIO_SOURCES) {
            val candidate = runCatching {
                AudioRecord(source, SAMPLE_RATE_HZ, CHANNEL_CONFIG, AUDIO_ENCODING, bufferBytes)
            }.getOrNull()
            if (candidate != null && candidate.state == AudioRecord.STATE_INITIALIZED) return candidate
            ignoreError { candidate?.release() }
        }
        return null
    }

    private fun startHubDictation(context: Context, gen: Long, config: HubDictationConfig, languageTag: String) {
        val bcp47 = SpatialLocale.toBcp47SpeechTag(languageTag)
        val session = HubDictationSession(
            config = config,
            languageTag = bcp47,
            onReady = {
                synchronized(lock) {
                    if (sessionGen != gen) return@HubDictationSession
                    hubReadyTimeoutJob?.cancel()
                    hubReadyTimeoutJob = null
                }
                publishStateIfGen(gen) {
                    it.copy(speechRecognizerAvailable = true, engineSource = VoiceEngineSource.HubDictation, errorMessage = null)
                }
            },
            onInterim = { text ->
                if (text.isNotBlank()) publishStateIfGen(gen) { it.copy(partialTranscript = text.trim(), errorMessage = null) }
            },
            onSentence = { text ->
                val clean = text.trim()
                if (clean.isNotEmpty()) {
                    publishStateIfGen(gen) {
                        it.copy(finalTranscript = VoiceRmsMath.appendTranscript(it.finalTranscript, clean), partialTranscript = "", errorMessage = null)
                    }
                }
            },
            onDone = {
                val (shouldFinalize, autoSend) = synchronized(lock) {
                    (sessionGen == gen && (currentState.status == VoiceCaptureStatus.Processing || currentState.isListening)) to autoSendWhenFinished
                }
                if (shouldFinalize) finalizeToIdle(gen, deliverAutoSend = autoSend)
            },
            onUnavailable = { fallbackFromHubDictation(context, gen) },
        )
        val started = synchronized(lock) {
            if (sessionGen != gen) return
            hubDictationSession = session
            hubReadyTimeoutJob?.cancel()
            hubReadyTimeoutJob = scope.launch {
                delay(HUB_READY_TIMEOUT_MS)
                val stillWaiting = synchronized(lock) { sessionGen == gen && hubDictationSession === session && !session.isReady }
                if (stillWaiting) fallbackFromHubDictation(context, gen, expectedSession = session)
            }
            session.start()
        }
        if (!started) fallbackFromHubDictation(context, gen)
    }

    private fun fallbackFromHubDictation(context: Context, gen: Long, expectedSession: HubDictationSession? = null) {
        val (wasListening, wasProcessing, autoSend) = synchronized(lock) {
            if (sessionGen != gen) return
            if (expectedSession != null && (hubDictationSession !== expectedSession || expectedSession.isReady)) return
            hubReadyTimeoutJob?.cancel()
            hubReadyTimeoutJob = null
            val previous = hubDictationSession
            hubDictationSession = null
            ignoreError { previous?.cancel() }
            Triple(currentState.isListening, currentState.status == VoiceCaptureStatus.Processing, autoSendWhenFinished)
        }
        if (!wasListening) {
            if (wasProcessing) finalizeToIdle(gen, deliverAutoSend = autoSend)
            return
        }
        val allowDevice = runCatching { allowDeviceFallbackProvider() }.getOrDefault(true)
        if (allowDevice && isAnyRecognizerAvailable(context)) {
            publishStateIfGen(gen) { it.copy(speechRecognizerAvailable = true, engineSource = VoiceEngineSource.DeviceRecognizer) }
            startSpeechRecognizer(context, gen, useOnDevice = isOnDeviceAvailable(context), usePipe = true)
        } else {
            publishStateIfGen(gen) { it.copy(speechRecognizerAvailable = false, engineSource = VoiceEngineSource.MicOnly) }
        }
    }

    private fun startSpeechRecognizer(context: Context, gen: Long, useOnDevice: Boolean, usePipe: Boolean) {
        mainHandler.post {
            if (!isCurrentGen(gen)) return@post
            destroyRecognizerOnMain()

            val recognizer = runCatching {
                if (useOnDevice) SpeechRecognizer.createOnDeviceSpeechRecognizer(context)
                else SpeechRecognizer.createSpeechRecognizer(context)
            }.getOrNull()

            if (recognizer == null) {
                val retrySystem = synchronized(lock) {
                    if (sessionGen == gen && useOnDevice && !fallenBackToSystemRecognizer && SpeechRecognizer.isRecognitionAvailable(context)) {
                        fallenBackToSystemRecognizer = true
                        true
                    } else false
                }
                if (retrySystem) {
                    startSpeechRecognizer(context, gen, useOnDevice = false, usePipe = usePipe)
                } else {
                    enterMicOnlyFallback(context, gen)
                }
                return@post
            }

            var readFd: ParcelFileDescriptor? = null
            var writeFd: ParcelFileDescriptor? = null
            if (usePipe) {
                runCatching { ParcelFileDescriptor.createPipe() }.getOrNull()?.let { pipe ->
                    readFd = pipe[0]
                    writeFd = pipe[1]
                }
            }
            val langTag = synchronized(lock) { activeLanguageTag }
            val intent = buildRecognizerIntent(langTag, readFd)
            synchronized(lock) {
                if (sessionGen != gen) {
                    ignoreError { recognizer.destroy() }
                    ignoreError { readFd?.close() }
                    ignoreError { writeFd?.close() }
                    return@post
                }
                closePipeLocked()
                speechRecognizer = recognizer
                audioPipeReadFd = readFd
                audioPipeWriteFd = writeFd
                audioPipeOutput = writeFd?.let { ParcelFileDescriptor.AutoCloseOutputStream(it) }
            }
            recognizer.setRecognitionListener(createRecognitionListener(context, gen, useOnDevice, readFd != null))
            val started = runCatching { recognizer.startListening(intent); true }.getOrDefault(false)
            if (!started) handleRecognizerFallback(context, gen, useOnDevice, readFd != null)
        }
    }

    private fun createRecognitionListener(
        context: Context,
        gen: Long,
        usingOnDevice: Boolean,
        usingPipe: Boolean,
    ): RecognitionListener = object : RecognitionListener {
        override fun onReadyForSpeech(params: Bundle?) = Unit
        override fun onBeginningOfSpeech() = Unit
        override fun onBufferReceived(buffer: ByteArray?) = Unit
        override fun onEvent(eventType: Int, params: Bundle?) = Unit
        override fun onEndOfSpeech() = Unit

        override fun onRmsChanged(rmsdB: Float) {
            val needFallbackRms = synchronized(lock) {
                sessionGen == gen && captureJob?.isActive != true && currentState.isListening
            }
            if (!needFallbackRms) return
            val target = VoiceRmsMath.normalizeRecognizerRmsDb(rmsdB)
            onMeterChanged(
                VoiceMeterFrame(
                    rms = target,
                    bands = List(VoiceRmsMath.WAVEFORM_BAND_COUNT) { target },
                    speechDetected = VoiceRmsMath.isSpeechEnergy(target),
                ),
            )
        }

        override fun onPartialResults(partialResults: Bundle?) {
            val words = extractPartialText(partialResults)
            if (words.isNotEmpty()) publishStateIfGen(gen) { it.copy(partialTranscript = words, errorMessage = null) }
        }

        override fun onResults(results: Bundle?) {
            val recognized = extractFinalText(results)
            var shouldRestart = false
            var shouldFinalize = false
            var deliverAutoSend = false
            var useOnDeviceNext = false
            var usePipeNext = false
            val emitted = synchronized(lock) {
                if (sessionGen != gen) return
                val utterance = recognized.ifEmpty { currentState.partialTranscript }
                val merged = VoiceRmsMath.appendTranscript(currentState.finalTranscript, utterance)
                currentState = currentState.copy(finalTranscript = merged, partialTranscript = "", errorMessage = null)
                if (currentState.status == VoiceCaptureStatus.Processing) {
                    shouldFinalize = true
                    deliverAutoSend = autoSendWhenFinished
                } else if (currentState.isListening) {
                    shouldRestart = true
                    useOnDeviceNext = !fallenBackToSystemRecognizer && isOnDeviceAvailable(context)
                    usePipeNext = !fallenBackFromPipe
                }
                currentState
            }
            onStateChanged(emitted)
            when {
                shouldFinalize -> finalizeToIdle(gen, deliverAutoSend)
                shouldRestart -> startSpeechRecognizer(context, gen, useOnDeviceNext, usePipeNext)
            }
        }

        override fun onError(error: Int) {
            if (!isCurrentGen(gen)) return
            val (isProcessing, autoSend, stillListening, useOnDeviceNext, usePipeNext) = synchronized(lock) {
                if (sessionGen != gen) return
                Quintuple(
                    currentState.status == VoiceCaptureStatus.Processing,
                    autoSendWhenFinished,
                    currentState.isListening,
                    !fallenBackToSystemRecognizer && isOnDeviceAvailable(context),
                    !fallenBackFromPipe,
                )
            }
            if (isProcessing) {
                finalizeToIdle(gen, deliverAutoSend = autoSend)
                return
            }
            if (error == SpeechRecognizer.ERROR_NO_MATCH || error == SpeechRecognizer.ERROR_SPEECH_TIMEOUT) {
                if (stillListening) startSpeechRecognizer(context, gen, useOnDeviceNext, usePipeNext)
                return
            }
            handleRecognizerFallback(context, gen, usingOnDevice, usingPipe)
        }
    }

    private fun handleRecognizerFallback(context: Context, gen: Long, usingOnDevice: Boolean, usingPipe: Boolean) {
        if (!isCurrentGen(gen)) return
        val retrySystem = synchronized(lock) {
            if (sessionGen == gen && usingOnDevice && !fallenBackToSystemRecognizer && SpeechRecognizer.isRecognitionAvailable(context)) {
                fallenBackToSystemRecognizer = true
                true
            } else false
        }
        if (retrySystem) {
            startSpeechRecognizer(context, gen, useOnDevice = false, usePipe = usingPipe)
            return
        }
        val (retryUnpiped, useOnDeviceNext) = synchronized(lock) {
            if (sessionGen == gen && usingPipe && !fallenBackFromPipe && isAnyRecognizerAvailable(context)) {
                fallenBackFromPipe = true
                closePipeLocked()
                captureJob?.cancel()
                captureJob = null
                true to (!fallenBackToSystemRecognizer && isOnDeviceAvailable(context))
            } else false to false
        }
        if (retryUnpiped) {
            startSpeechRecognizer(context, gen, useOnDevice = useOnDeviceNext, usePipe = false)
            return
        }
        enterMicOnlyFallback(context, gen)
    }

    /** Transitions cleanly to live-mic fallback and restarts AudioRecord if unpiped STT previously cancelled it. */
    private fun enterMicOnlyFallback(context: Context, gen: Long) {
        val needRestartAudio = synchronized(lock) {
            if (sessionGen != gen) return
            closePipeLocked()
            currentState.isListening && captureJob?.isActive != true
        }
        mainHandler.post { destroyRecognizerOnMain() }
        publishStateIfGen(gen) { it.copy(speechRecognizerAvailable = false, engineSource = VoiceEngineSource.MicOnly) }
        if (needRestartAudio) startAudioRecordLoop(context, gen)
    }

    private fun finalizeToIdle(gen: Long, deliverAutoSend: Boolean) {
        var textToSend: String? = null
        var focusToAbandon: Pair<Context, Any>? = null
        val emitted = synchronized(lock) {
            if (sessionGen != gen) return
            finishTimeoutJob?.cancel()
            finishTimeoutJob = null
            focusToAbandon = teardownLocked(destroyRecognizer = true)
            val merged = VoiceRmsMath.appendTranscript(currentState.finalTranscript, currentState.partialTranscript)
            textToSend = if (deliverAutoSend && merged.isNotBlank()) merged else null
            currentState = currentState.copy(
                status = VoiceCaptureStatus.Idle,
                isListening = false,
                aecAttached = false,
                isSpeechDetected = false,
                engineSource = VoiceEngineSource.None,
                partialTranscript = "",
                finalTranscript = if (textToSend != null) "" else merged,
                inputRouteLabel = "",
            )
            currentState
        }
        abandonFocusOffLock(focusToAbandon)
        if (!isCurrentGen(gen)) return
        onMeterChanged(VoiceMeterFrame.Silent)
        onStateChanged(emitted)
        textToSend?.let(onAutoSendTranscript)
    }

    private fun buildRecognizerIntent(languageTag: String, audioReadFd: ParcelFileDescriptor?): Intent =
        Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH).apply {
            val bcp47 = SpatialLocale.toBcp47SpeechTag(languageTag)
            putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
            putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
            putExtra(RecognizerIntent.EXTRA_MAX_RESULTS, 3)
            putExtra(RecognizerIntent.EXTRA_LANGUAGE, bcp47)
            putExtra(RecognizerIntent.EXTRA_LANGUAGE_PREFERENCE, bcp47)
            if (audioReadFd != null) {
                putExtra(RecognizerIntent.EXTRA_AUDIO_SOURCE, audioReadFd)
                putExtra(RecognizerIntent.EXTRA_AUDIO_SOURCE_CHANNEL_COUNT, 1)
                putExtra(RecognizerIntent.EXTRA_AUDIO_SOURCE_ENCODING, AUDIO_ENCODING)
                putExtra(RecognizerIntent.EXTRA_AUDIO_SOURCE_SAMPLING_RATE, SAMPLE_RATE_HZ)
            }
        }

    private fun isOnDeviceAvailable(context: Context): Boolean =
        runCatching { SpeechRecognizer.isOnDeviceRecognitionAvailable(context) }.getOrDefault(false)

    private fun isAnyRecognizerAvailable(context: Context): Boolean =
        isOnDeviceAvailable(context) || runCatching { SpeechRecognizer.isRecognitionAvailable(context) }.getOrDefault(false)

    private fun stopAudioCaptureOnlyLocked() {
        captureJob?.cancel()
        captureJob = null
        closePipeLocked()
    }

    private fun detachFocusLocked(): Pair<Context, Any>? {
        val ctx = activeFocusContext
        val tok = activeFocusToken
        activeFocusContext = null
        activeFocusToken = null
        return if (ctx != null && tok != null) ctx to tok else null
    }

    private fun abandonFocusOffLock(focus: Pair<Context, Any>?) {
        val (ctx, tok) = focus ?: return
        ignoreError { audioFocusBridge.abandonFocus(ctx, tok) }
    }

    private fun teardownLocked(destroyRecognizer: Boolean): Pair<Context, Any>? {
        finishTimeoutJob?.cancel(); finishTimeoutJob = null
        hubReadyTimeoutJob?.cancel(); hubReadyTimeoutJob = null
        captureJob?.cancel(); captureJob = null
        closePipeLocked()
        val hubSession = hubDictationSession
        hubDictationSession = null
        hubSession?.let { ignoreError { it.cancel() } }
        if (destroyRecognizer) {
            val rec = speechRecognizer
            speechRecognizer = null
            if (rec != null) mainHandler.post { ignoreError { rec.cancel() }; ignoreError { rec.destroy() } }
        }
        return detachFocusLocked()
    }

    private fun destroyRecognizerOnMain() {
        val rec = synchronized(lock) { speechRecognizer.also { speechRecognizer = null } }
        rec?.let { ignoreError { it.cancel() }; ignoreError { it.destroy() } }
    }

    private fun closePipeOutputLocked(gen: Long) {
        synchronized(lock) {
            if (sessionGen != gen) return
            ignoreError { audioPipeOutput?.close() }; audioPipeOutput = null
            ignoreError { audioPipeWriteFd?.close() }; audioPipeWriteFd = null
        }
    }

    private fun closePipeLocked() {
        ignoreError { audioPipeOutput?.close() }; audioPipeOutput = null
        ignoreError { audioPipeWriteFd?.close() }; audioPipeWriteFd = null
        ignoreError { audioPipeReadFd?.close() }; audioPipeReadFd = null
    }

    private inline fun ignoreError(block: () -> Unit) {
        try { block() } catch (_: Throwable) {}
    }

    private fun isCurrentGen(gen: Long): Boolean = synchronized(lock) { sessionGen == gen }

    private fun publishState(transform: (VoiceOrbState) -> VoiceOrbState) {
        val next = synchronized(lock) {
            currentState = transform(currentState)
            currentState
        }
        onStateChanged(next)
    }

    private fun publishStateIfGen(gen: Long, transform: (VoiceOrbState) -> VoiceOrbState) {
        val next = synchronized(lock) {
            if (sessionGen != gen) return
            currentState = transform(currentState)
            currentState
        }
        onStateChanged(next)
    }

    private fun extractFinalText(results: Bundle?): String =
        results?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)?.firstOrNull { it.isNotBlank() }?.trim().orEmpty()

    private fun extractPartialText(partial: Bundle?): String {
        if (partial == null) return ""
        val stable = extractFinalText(partial)
        val unstable = partial.getStringArrayList(EXTRA_UNSTABLE_TEXT)?.firstOrNull { it.isNotBlank() }?.trim().orEmpty()
        return VoiceRmsMath.appendTranscript(stable, unstable)
    }

    private data class Quintuple<A, B, C, D, E>(val a: A, val b: B, val c: C, val d: D, val e: E)

    companion object {
        const val SAMPLE_RATE_HZ = 16_000
        private const val CHANNEL_CONFIG = AudioFormat.CHANNEL_IN_MONO
        private const val AUDIO_ENCODING = AudioFormat.ENCODING_PCM_16BIT
        private const val FRAME_SAMPLES = 320 // 20 ms at 16 kHz
        private const val UI_PUBLISH_INTERVAL_NS = 33_000_000L // ~30 fps meter updates
        private const val FINISH_GRACE_MS = 1_800L
        private const val HUB_READY_TIMEOUT_MS = 8_000L
        private const val EXTRA_UNSTABLE_TEXT = "android.speech.extra.UNSTABLE_TEXT"
        private val AUDIO_SOURCES = listOf(
            MediaRecorder.AudioSource.VOICE_COMMUNICATION,
            MediaRecorder.AudioSource.VOICE_RECOGNITION,
            MediaRecorder.AudioSource.MIC,
        )
    }
}
