package persona.platform.phonetools.control

import android.app.KeyguardManager
import android.content.Context
import android.os.Build
import android.os.PowerManager
import android.os.UserManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import persona.platform.phonetools.PhoneToolSettings
import persona.platform.phonetools.control.shell.PrivilegedShellController
import persona.platform.phonetools.control.shell.PrivilegedShellUiState
import java.util.concurrent.ConcurrentHashMap

/**
 * Remote screen control for one pairing: owns the [PhoneControlExecutor] and the `phone_control` channel on the
 * device relay [transport].
 *
 * - Switch off (the default): nothing is registered, and the accessibility callbacks do no work.
 * - Switch on and connected: the channel is registered with its meta (readiness, permissions, safety policy, device
 *   state), registered again whenever one of those inputs changes and after every reconnect, and retried with backoff
 *   when the socket refuses the frame. Turning the switch off unregisters it and ends any running task.
 * - Calls run with the relay's deadline; a relay cancel cancels the call. A task holds a keep-alive lease
 *   ([onKeepAliveLeaseChanged]) so the hub connection survives the person switching apps. When the hub goes away the
 *   task is paused at once, and ended on the phone if it stays away past [disconnectGraceMs].
 * - While a task runs, [TaskStatusOverlay] shows its status with the person's controls (pause, take over, hand back,
 *   stop), and a request for the person (`waiting_on_phone`) is also posted as a notification
 *   ([PhoneControlNotifications]).
 */
class PhoneControlRuntime(
    context: Context,
    private val deviceId: String,
    private val settings: PhoneToolSettings,
    private val connection: HubConnection,
    private val transport: DeviceRelayTransport?,
    parentScope: CoroutineScope,
    private val automation: Boolean = false,
    private val deviceName: String = listOf(Build.MANUFACTURER, Build.MODEL)
        .filter { it.isNotBlank() }.joinToString(" ").ifBlank { "Android" },
    private val appVersion: String = runCatching {
        context.packageManager.getPackageInfo(context.packageName, 0).versionName.orEmpty()
    }.getOrDefault(""),
    private val onKeepAliveLeaseChanged: (Boolean) -> Unit = {},
    private val permissionsProvider: () -> PhoneControlPermissions = { PhoneControlPermissionsChecker.check(context.applicationContext) },
    screenFactoryOverride: (() -> ScreenPort)? = null,
    deviceStateProviderOverride: DeviceControlStateProvider? = null,
    private val disconnectGraceMs: Long = DISCONNECT_GRACE_MS,
    overlayFactory: ((TaskOverlayActions) -> TaskStatusOverlay)? = { actions -> TaskStatusOverlay(context.applicationContext, actions) },
    /** Optional privileged shell controller (built-in wireless ADB / Shizuku); stays dormant until explicitly gated on. */
    val privilegedShell: PrivilegedShellController = PrivilegedShellController.NoOp,
    previewOverlayFactory: ((VirtualDisplayPreviewActions) -> VirtualDisplayPreviewOverlay)? = { actions ->
        VirtualDisplayPreviewOverlay(context.applicationContext, actions)
    },
) : AutoCloseable {

    private val appContext = context.applicationContext
    private val job = SupervisorJob(parentScope.coroutineContext[Job])
    private val scope = CoroutineScope(parentScope.coroutineContext + job + Dispatchers.Main.immediate)
    private val resident = MutableStateFlow(false)
    private val permissionRevision = MutableStateFlow(0)
    private val keepAliveActive = MutableStateFlow(false)
    private val inFlightJobs = ConcurrentHashMap<String, Job>()
    private var disconnectGraceJob: Job? = null
    private val notifications = PhoneControlNotifications(appContext)
    private val overlay: TaskStatusOverlay? = if (automation) null else overlayFactory?.invoke(OverlayActions())
    internal val previewOverlay: VirtualDisplayPreviewOverlay? =
        if (automation) null else previewOverlayFactory?.invoke(PreviewActions())
    private var previewFrameJob: Job? = null
    @Volatile
    private var lastOverlaySummary: OverlayTaskSummary = OverlayTaskSummary.Idle
    @Volatile
    private var previewOwnsOverlay: Boolean = false
    private val notificationHandler = PhoneControlNotificationHandler { action, taskId ->
        if (taskId.isEmpty() || taskId != executor.activeTaskId) return@PhoneControlNotificationHandler
        val _ = when (action) {
            PhoneControlNotifications.ACTION_TAKE_OVER -> executor.takeOverFromPhone()
            PhoneControlNotifications.ACTION_STOP -> executor.stopFromPhone()
            else -> false
        }
    }

    @Volatile
    private var registered = false

    /** True while a task keeps the hub connection's foreground service alive. */
    val isKeepAliveHeld: StateFlow<Boolean> = keepAliveActive.asStateFlow()

    /** Observable state of the optional privileged shell layer (dormant by default). */
    val privilegedShellState: StateFlow<PrivilegedShellUiState> = privilegedShell.state

    /** Strictly lazy background virtual display holder; allocates zero resources while idle or gated off. */
    internal val virtualDisplay: PhoneControlVirtualDisplay = PhoneControlVirtualDisplay(
        context = appContext,
        shellProvider = { privilegedShell.activeShell() },
        masterEnabledProvider = ::isEffectiveEnabled,
        privilegedShellActiveProvider = PhoneControlGateState::isPrivilegedShellActive,
        safePausedProvider = { PrivacySafePauseStore.paused.value },
        accessibilityReadyProvider = { PhoneControlAccessibilityService.instance.value != null },
    )

    private val deviceStateProvider: DeviceControlStateProvider = deviceStateProviderOverride ?: DeviceControlStateProvider {
        val pm = appContext.getSystemService(PowerManager::class.java)
        val km = appContext.getSystemService(KeyguardManager::class.java)
        val um = appContext.getSystemService(UserManager::class.java)
        // The extension's doctor renders these fields; surface the live privileged-shell state
        // instead of the zero defaults (the refactor that introduced DeviceControlSnapshot
        // stopped populating them, so wireless ADB looked disconnected in the extension).
        val shellUi = privilegedShell.state.value
        val shellReady = privilegedShell.isReady
        DeviceControlSnapshot(
            masterEnabled = isEffectiveEnabled(),
            interactive = pm?.isInteractive ?: true,
            keyguardShowing = km?.isKeyguardLocked ?: false,
            deviceLocked = km?.isDeviceLocked ?: false,
            secure = km?.isDeviceSecure ?: false,
            helperAvailable = PhoneControlAccessibilityService.instance.value != null,
            userUnlocked = um?.isUserUnlocked ?: true,
            overlayActive = (overlay?.isShowing == true) || (previewOverlay?.isShowing == true),
            residentConnection = resident.value,
            permissions = permissionsProvider(),
            safetyPolicy = currentSafetyConfig(),
            virtualDisplayActive = virtualDisplay.isActive,
            // The extension's backend formatter understands the short wire names; map the
            // controller's internal enum wire names to that vocabulary.
            virtualDisplayBackend = when (shellUi.backend) {
                "shizuku" -> "shizuku"
                "none" -> "none"
                else -> "wireless_adb"
            },
            virtualDisplayReady = shellReady,
            wirelessAdbPaired = shellUi.wirelessPaired,
            shizukuReady = shellUi.shizukuRunning && shellUi.shizukuPermissionGranted,
        )
    }

    val executor: PhoneControlExecutor = PhoneControlExecutor(
        screenFactory = screenFactoryOverride ?: {
            AndroidScreenController(
                context = appContext,
                notifications = PhoneControlGateState.notificationBuffer,
                virtualDisplay = virtualDisplay,
                shellProvider = { privilegedShell.activeShell() },
            )
        },
        masterEnabledProvider = ::isEffectiveEnabled,
        safetyPolicyProvider = ::currentSafetyConfig,
        deviceStateProvider = deviceStateProvider,
        onSessionLifecycle = ::handleSessionLifecycle,
        handedOutCodes = PhoneControlGateState.notificationBuffer::consumedCodes,
        onOverlayUpdate = ::handleOverlayUpdate,
        onAttention = ::showAttention,
        copy = OverlayCopy.fromResources(appContext),
    )

    init {
        PhoneControlNotificationBridge.register(notificationHandler)
        val initialMaster = isEffectiveEnabled()
        val initialPrivileged = !automation && !PrivacySafePauseStore.paused.value && settings.privilegedShellEnabled.value
        PhoneControlGateState.update(master = initialMaster, otp = settings.allowNotificationOtpAutoLogin.value)
        PhoneControlGateState.updatePrivilegedShell(initialPrivileged)
        privilegedShell.setActive(initialMaster && initialPrivileged)
        scope.launch {
            combine(
                settings.remoteControlEnabled,
                settings.allowNotificationOtpAutoLogin,
                settings.privilegedShellEnabled,
                PrivacySafePauseStore.paused,
            ) { master, otp, privileged, safePaused ->
                val effectiveMaster = !automation && master && !safePaused
                val effectivePrivileged = !automation && privileged && !safePaused
                Triple(effectiveMaster, otp, effectivePrivileged)
            }.distinctUntilChanged().collect { (master, otp, privileged) ->
                PhoneControlGateState.update(master, otp)
                PhoneControlGateState.updatePrivilegedShell(privileged)
                if (!master || !privileged) {
                    stopVirtualPreview()
                    virtualDisplay.release()
                    privilegedShell.releaseAllDisplays()
                }
                privilegedShell.setActive(master && privileged)
                if (!master) {
                    tearDown(sendUnregister = registered)
                } else if (!privileged) {
                    syncOverlays(lastOverlaySummary)
                }
            }
        }
        scope.launch {
            combine(
                privilegedShell.state,
                PhoneControlAccessibilityService.instance,
            ) { shellState, a11y ->
                shellState.isReady && a11y != null
            }.distinctUntilChanged().collect { ready ->
                if (!ready && (virtualDisplay.isActive || previewOwnsOverlay)) {
                    virtualDisplay.release()
                    syncOverlays(lastOverlaySummary)
                }
            }
        }
        scope.launch {
            virtualDisplay.displayId.collect {
                syncOverlays(lastOverlaySummary)
            }
        }
        if (transport != null && !automation) {
            scope.launch { serve(transport) }
        }
    }

    private suspend fun serve(transport: DeviceRelayTransport) {
        connection.currentHello.collectLatest { hello ->
            transport.discardPending(CHANNEL)
            registered = false
            if (hello == null) {
                if (executor.hasActiveSession) {
                    executor.pauseForDisconnect()
                    startDisconnectGraceTimer()
                }
                return@collectLatest
            }
            cancelDisconnectGraceTimer()
            coroutineScope {
                launch {
                    // Any change of these may change the meta; the registration itself is rebuilt from a fresh snapshot.
                    combine(
                        listOf(
                            settings.remoteControlEnabled,
                            settings.allowNotificationOtpAutoLogin,
                            settings.blockRealPayment,
                            resident,
                            permissionRevision,
                            PhoneControlAccessibilityService.instance,
                            PhoneControlNotificationListener.isConnected,
                            PrivacySafePauseStore.paused,
                            // Wireless ADB/Shizuku attach and ready transitions must refresh the
                            // meta's wireless_adb_paired/shizuku_ready/virtual_display_* fields.
                            privilegedShell.state,
                        ),
                    ) { _ -> buildRegistrationOrNull() }
                        .distinctUntilChanged()
                        .collectLatest { registration ->
                            if (registration != null) {
                                registerWithRetry(transport, registration)
                            } else if (registered) {
                                val _ = transport.unregister(CHANNEL)
                                registered = false
                            }
                        }
                }
                launch {
                    transport.cancelsFor(CHANNEL).collect { cancel ->
                        inFlightJobs.remove(cancel.callId)?.cancel(CancellationException(cancel.reason))
                    }
                }
                transport.callsFor(CHANNEL).collect { relayCall ->
                    cancelDisconnectGraceTimer()
                    val call = PhoneControlCall.fromRelayPayload(relayCall.callId, relayCall.deadlineMs, relayCall.payload)
                    if (call == null) {
                        val _ = transport.result(
                            CHANNEL,
                            relayCall.callId,
                            DeviceRelayResult.error("invalid_params", "op must be non-empty and args must be a JSON object"),
                        )
                        return@collect
                    }
                    val callJob = scope.launch {
                        try {
                            val result = try {
                                withTimeout(call.deadlineMs) { executor.execute(call) }
                            } catch (_: TimeoutCancellationException) {
                                PhoneControlResult.error("timeout", "Phone control call timed out")
                            } catch (cancelled: CancellationException) {
                                if (job.isActive) {
                                    val _ = transport.result(
                                        CHANNEL,
                                        call.callId,
                                        DeviceRelayResult.error("cancelled", "Phone control call cancelled"),
                                    )
                                }
                                throw cancelled
                            }
                            val _ = transport.result(CHANNEL, call.callId, result.toRelayResult())
                        } finally {
                            val _ = inFlightJobs.remove(call.callId)
                        }
                    }
                    val _ = inFlightJobs.put(call.callId, callJob)
                }
            }
        }
    }

    fun isEffectiveEnabled(): Boolean = !automation && settings.remoteControlEnabled.value && !PrivacySafePauseStore.paused.value

    fun currentSafetyConfig(): SafetyGateConfig = SafetyGateConfig(
        allowNotificationOtpAutoLogin = settings.allowNotificationOtpAutoLogin.value,
        blockRealPayment = settings.blockRealPayment.value,
    )

    /** What the settings screen shows: the switch, permissions and readiness right now. */
    fun currentSnapshot(): DeviceControlSnapshot = deviceStateProvider.snapshot()

    fun setResidentConnection(value: Boolean) {
        resident.value = value
    }

    /** Re-reads permissions (the person may have returned from Android's settings) and re-registers if they changed. */
    fun refreshPermissions() {
        permissionRevision.value += 1
    }

    private fun buildRegistrationOrNull(): DeviceRelayChannelRegistration? {
        val snap = deviceStateProvider.snapshot()
        if (!snap.masterEnabled) return null
        return DeviceRelayChannelRegistration(
            channel = CHANNEL,
            deviceId = deviceId,
            deviceName = deviceName,
            platform = "android",
            appVersion = appVersion,
            meta = buildPhoneControlRelayMeta(
                manufacturer = Build.MANUFACTURER.orEmpty(),
                model = Build.MODEL.orEmpty(),
                androidRelease = Build.VERSION.RELEASE.orEmpty(),
                androidSdk = Build.VERSION.SDK_INT,
                ready = snap.ready,
                capabilities = CAPABILITIES,
                permissions = snap.permissions,
                safetyPolicy = snap.safetyPolicy.toContract(),
                runtime = snap.toRuntimeInfo(),
            ),
        )
    }

    private suspend fun registerWithRetry(transport: DeviceRelayTransport, registration: DeviceRelayChannelRegistration) {
        if (transport.register(registration)) {
            registered = true
            return
        }
        for (backoffMs in REGISTER_RETRY_BACKOFF_MILLIS) {
            delay(backoffMs)
            if (transport.register(registration)) {
                registered = true
                return
            }
        }
    }

    private fun showAttention(request: AttentionRequest?) {
        if (request == null) {
            notifications.cancelAttention()
        } else if (!automation) {
            val _ = notifications.showAttention(request, appLabel(request.app))
        }
    }

    private fun appLabel(packageName: String?): String? {
        if (packageName.isNullOrBlank()) return null
        return runCatching {
            val pm = appContext.packageManager
            pm.getApplicationLabel(pm.getApplicationInfo(packageName, 0)).toString()
        }.getOrNull()?.takeIf { it.isNotBlank() }
    }

    /** The overlay's buttons, on the main thread. */
    private inner class OverlayActions : TaskOverlayActions {
        override fun onPause() {
            val _ = executor.togglePauseFromPhone()
        }

        override fun onResume() {
            val _ = executor.togglePauseFromPhone()
        }

        override fun onTakeOver() {
            val _ = executor.takeOverFromPhone()
        }

        override fun onHandBack() {
            val _ = executor.handBackFromPhone()
        }

        override fun onFullScreen() {
            val _ = executor.switchToFullScreenFromPhone()
        }

        override fun onStop() {
            val _ = executor.stopFromPhone()
        }
    }

    private inner class PreviewActions : VirtualDisplayPreviewActions {
        override fun onTakeOver() {
            val _ = executor.takeOverFromPhone()
        }

        override fun onStop() {
            val _ = executor.stopFromPhone()
        }
    }

    private fun handleOverlayUpdate(summary: OverlayTaskSummary) {
        lastOverlaySummary = summary
        syncOverlays(summary)
    }

    private fun syncOverlays(summary: OverlayTaskSummary) {
        val gateAllowed = isEffectiveEnabled() && PhoneControlGateState.isPrivilegedShellActive()
        val usingVirtual = virtualDisplay.isActive || executor.isUsingVirtualDisplay
        val preview = previewOverlay
        val shouldUsePreview = preview != null &&
            gateAllowed &&
            usingVirtual &&
            summary.active &&
            !summary.takenOver &&
            summary.taskId != null

        if (shouldUsePreview) {
            previewOwnsOverlay = true
            overlay?.hide()
            val _ = preview.update(summary, usingVirtualDisplay = true, gateAllowed = true)
            startPreviewFrameCollection()
            return
        }

        val wasPreviewOwned = previewOwnsOverlay
        previewOwnsOverlay = false
        stopVirtualPreview()
        if (wasPreviewOwned && (!summary.active || !isEffectiveEnabled())) {
            overlay?.hide()
        } else {
            overlay?.update(summary)
        }
    }

    private fun startPreviewFrameCollection() {
        virtualDisplay.setPreviewEnabled(true)
        if (previewFrameJob?.isActive == true) return
        previewFrameJob = scope.launch {
            combine(
                virtualDisplay.previewFrames,
                virtualDisplay.previewProtected,
            ) { frame, isProtected -> frame to isProtected }.collect { (frame, isProtected) ->
                previewOverlay?.updateFrame(frame, isProtected)
            }
        }
    }

    private fun stopVirtualPreview() {
        previewFrameJob?.cancel()
        previewFrameJob = null
        virtualDisplay.setPreviewEnabled(false)
        previewOverlay?.hide()
    }

    private fun handleSessionLifecycle(active: Boolean, terminal: Boolean) {
        cancelDisconnectGraceTimer()
        when {
            active -> setKeepAlive(true)
            terminal -> setKeepAlive(false)
        }
    }

    private fun startDisconnectGraceTimer() {
        if (disconnectGraceJob != null) return
        disconnectGraceJob = scope.launch {
            delay(disconnectGraceMs)
            if (connection.currentHello.value == null && executor.hasActiveSession) {
                executor.resetSession()
                setKeepAlive(false)
            }
            disconnectGraceJob = null
        }
    }

    private fun cancelDisconnectGraceTimer() {
        disconnectGraceJob?.cancel()
        disconnectGraceJob = null
    }

    private fun setKeepAlive(active: Boolean) {
        if (keepAliveActive.value != active) {
            keepAliveActive.value = active
            onKeepAliveLeaseChanged(active)
        }
    }

    private fun tearDown(sendUnregister: Boolean) {
        cancelDisconnectGraceTimer()
        inFlightJobs.values.forEach { it.cancel(CancellationException("control_disabled")) }
        inFlightJobs.clear()
        lastOverlaySummary = OverlayTaskSummary.Idle
        previewOwnsOverlay = false
        stopVirtualPreview()
        executor.resetSession()
        virtualDisplay.release()
        privilegedShell.releaseAllDisplays()
        setKeepAlive(false)
        if (sendUnregister && transport != null) {
            val _ = transport.unregister(CHANNEL)
            registered = false
        }
    }

    override fun close() {
        PhoneControlNotificationBridge.unregister(notificationHandler)
        stopVirtualPreview()
        virtualDisplay.release()
        privilegedShell.releaseAllDisplays()
        privilegedShell.setActive(false)
        tearDown(sendUnregister = registered)
        previewOverlay?.close()
        overlay?.close()
        notifications.cancelAttention()
        PhoneControlGateState.resetForShutdown()
        job.cancel()
        transport?.discardPending(CHANNEL)
    }

    companion object {
        const val CHANNEL = "phone_control"
        const val DISCONNECT_GRACE_MS = 40_000L
        val REGISTER_RETRY_BACKOFF_MILLIS = longArrayOf(250L, 500L, 1_000L)
        val CAPABILITIES: List<String> = listOf(
            "device_state",
            "observe",
            "screenshot_a11y_jpeg",
            "action",
            "session",
            "otp_consume",
            "fill_verification_code",
            "safe_paste",
        )
    }
}
