package persona.platform.phonetools.control

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.add
import kotlinx.serialization.json.addJsonObject
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonArray
import kotlinx.serialization.json.putJsonObject
import java.util.concurrent.atomic.AtomicReference

/**
 * Runs the five `phone_control` operations on the phone's default display:
 *
 * - `device_state`: the switch, permissions, lock state and active task.
 * - `observe`: the element table, prompt summary, optional screenshot, the passive safety verdict and verification-code
 *   metadata (never the code).
 * - `action`: one UI action, after the [SafetyGatePolicy] (a `tap_xy` is checked against the element under the point,
 *   on a freshly read screen when no `observe` came first).
 *   A gated action does nothing and answers `gated: true` with `waiting_for`; `launch_app` never accepts `://`.
 * - `session`: task id, step, status, summary and what the task waits for; `waiting_on_phone` asks the person for help,
 *   `done` / `failed` / `cancelled` end the task, `clear_flags` resets the person's choices, and a call with only
 *   `task_id` reads them (`overlay_control`) without changing anything.
 * - `otp_consume`: hands one verification code to the caller, once, while OTP auto-login is allowed.
 *
 * The person steers a task from the overlay or the notification ([togglePauseFromPhone], [takeOverFromPhone],
 * [handBackFromPhone], [stopFromPhone]); every change is published through [onOverlayUpdate] and [onAttention], and
 * an `action` is refused while the task is paused (`paused_on_phone`), taken over (`gated`, `manual_takeover`) or
 * stopped (`cancelled_on_phone`).
 *
 * Every call is refused with `control_disabled` while the switch is off, and an object or array where an argument must
 * be a primitive with `invalid_params`. `observe` and `action` run one at a time;
 * `action` and `otp_consume` are idempotent per `idempotency_key` (or call id) through [PhoneControlCallGate].
 */
class PhoneControlExecutor(
    private val screenFactory: () -> ScreenPort,
    private val masterEnabledProvider: () -> Boolean,
    private val safetyPolicyProvider: () -> SafetyGateConfig,
    private val deviceStateProvider: DeviceControlStateProvider,
    private val onSessionLifecycle: (active: Boolean, terminal: Boolean) -> Unit = { _, _ -> },
    private val callGate: PhoneControlCallGate = PhoneControlCallGate(),
    private val handedOutCodes: () -> Set<String> = { emptySet() },
    private val onOverlayUpdate: (OverlayTaskSummary) -> Unit = {},
    private val onAttention: (AttentionRequest?) -> Unit = {},
    private val copy: OverlayCopy = OverlayCopy(),
    private val screenshotRedactor: ScreenshotRedactor = AndroidScreenshotRedactor,
) {
    private val gate = SafetyGatePolicy(safetyPolicyProvider)
    private val screenRef = AtomicReference<ScreenPort?>(null)
    private val executionMutex = Mutex()

    @Volatile
    private var lastSnapshot: ScreenSnapshot? = null

    @Volatile
    private var textOwner: OverlayControlState? = null

    @Volatile
    private var lastKnownStep: Int = 0

    /** What the task waits for while `waiting_on_phone`; null otherwise. */
    @Volatile
    private var attention: AttentionRequest? = null

    @Volatile
    private var lastApp: String? = null

    /** This executor's hold on [AssistOverlayHandoverBus]. */
    private val assistHoldKey = "phone_control:${System.identityHashCode(this)}"

    private val _controlState = MutableStateFlow(OverlayControlState())
    val controlState: StateFlow<OverlayControlState> = _controlState.asStateFlow()

    val activeTaskId: String
        get() = _controlState.value.taskId.orEmpty()

    val hasActiveSession: Boolean
        get() = _controlState.value.taskId != null

    val isUsingVirtualDisplay: Boolean
        get() = screenRef.get()?.isUsingVirtualDisplay() == true

    private fun screen(): ScreenPort {
        screenRef.get()?.let { return it }
        val created = screenFactory()
        return if (screenRef.compareAndSet(null, created)) created else screenRef.get()!!
    }

    suspend fun execute(call: PhoneControlCall): PhoneControlResult {
        if (!masterEnabledProvider()) {
            return PhoneControlResult.error("control_disabled", "Remote phone control is turned off on phone")
        }
        return try {
            val payload = when (call.op) {
                "device_state" -> deviceState()
                "observe" -> executionMutex.withLock { observe(call.args) }
                "action" -> executeIdempotent(call) { executionMutex.withLock { executeAction(call.args) } }
                "session" -> syncSession(call.args)
                "otp_consume" -> executeIdempotent(call) { consumeOtp(call.args) }
                else -> throw PhoneControlException("invalid_params", "Unsupported op: ${call.op}")
            }
            PhoneControlResult.ok(payload)
        } catch (err: PhoneControlException) {
            PhoneControlResult.error(err.code, err.message)
        }
    }

    private suspend fun executeIdempotent(call: PhoneControlCall, block: suspend () -> JsonObject): JsonObject {
        val key = call.idempotencyKey.ifBlank { call.callId }
        return when (val begin = callGate.begin(key)) {
            is PhoneControlCallGate.Begin.Cached -> begin.value
            is PhoneControlCallGate.Begin.Follower -> begin.deferred.await()
            PhoneControlCallGate.Begin.Leader -> {
                try {
                    val result = block()
                    callGate.complete(key, result)
                    result
                } catch (t: Throwable) {
                    callGate.fail(key, t)
                    throw t
                }
            }
        }
    }

    private fun ensureAccessibilityReady() {
        val snap = deviceStateProvider.snapshot()
        if (!snap.masterEnabled) {
            throw PhoneControlException("control_disabled", "Remote phone control is turned off on phone")
        }
        if (!snap.permissions.accessibility || !snap.helperAvailable) {
            throw PhoneControlException("accessibility_offline", "Accessibility service is not enabled on phone")
        }
    }

    fun deviceState(): JsonObject =
        deviceStateProvider.snapshot().toResultJson(activeTaskId, _controlState.value)

    private suspend fun observe(body: JsonObject): JsonObject {
        ensureAccessibilityReady()
        val taskId = body.string("task_id")
        val includeScreenshot = body.bool("include_screenshot") ?: false
        val maxEdge = (body.int("screenshot_max_edge") ?: ScreenshotEncoder.DEFAULT_MAX_EDGE)
            .coerceIn(ScreenshotEncoder.MIN_MAX_EDGE, ScreenshotEncoder.MAX_MAX_EDGE)
        val quality = (body.int("screenshot_quality") ?: ScreenshotEncoder.DEFAULT_QUALITY)
            .coerceIn(ScreenshotEncoder.MIN_QUALITY, ScreenshotEncoder.MAX_QUALITY)
        val includeOtpMeta = body.bool("include_otp_meta")
            ?: body.bool("include_notifications")
            ?: true
        val appHint = body.string("app_hint")
        val sinceMs = body.long("since_ms") ?: 0L

        if (taskId != null) {
            ensureSessionTaskId(taskId)
            rememberStep(body.int("step") ?: lastKnownStep)
            markActive()
            val ctrl = _controlState.value
            if (!ctrl.paused && !ctrl.takeoverRequested && !ctrl.stopRequested && attention == null) {
                publish(status = "running", summary = body.string("narration") ?: copy.readingScreen)
            }
        }

        val owner = _controlState.value
        val captured = screen().captureSnapshot(
            includeScreenshot = includeScreenshot,
            screenshotMaxEdge = maxEdge,
            screenshotQuality = quality,
        )
        lastSnapshot = captured
        textOwner = owner.takeIf { taskId != null && it.taskId == taskId && attention == null }
        // A code already read or filled stays on screen (in the field it was typed into); it is not sent again,
        // neither in the text nor in the screenshot.
        val codes = handedOutCodes()
        val snap = captured.maskingCodes(codes).guardingScreenshot(captured, codes, quality)

        val policy = safetyPolicyProvider()
        val otpMeta = if (includeOtpMeta && policy.allowNotificationOtpAutoLogin) {
            screen().findLatestOtp(sinceMs = sinceMs, appHint = appHint)?.toMeta() ?: OtpMeta(available = false)
        } else {
            OtpMeta(available = false)
        }
        val passiveVerdict = gate.evaluate(
            ActionRiskContext(
                actionName = "observe",
                currentPackage = snap.topPackage.orEmpty(),
                visibleTexts = snap.visibleTexts,
                hasPasswordField = snap.hasPasswordField,
            ),
        )

        return buildJsonObject {
            put("snapshot_id", snap.snapshotId)
            put("display_id", snap.displayId)
            put("width", snap.width)
            put("height", snap.height)
            snap.topPackage?.let { put("top_package", it) }
            put("using_virtual_display", snap.usingVirtualDisplay)
            put("has_password_field", snap.hasPasswordField)
            put("ime_visible", snap.imeVisible)
            if (snap.imeVisible) putJsonArray("ime_bounds") {
                snap.imeBounds.forEach { rect -> add(buildJsonArray { rect.forEach { add(it) } }) }
            }
            snap.windowDiagnostics?.let { put("window_diagnostics", it) }
            put("ui_hash", snap.uiHash)
            put("prompt_summary", snap.toPromptSummary())
            putJsonArray("elements") {
                snap.elements.take(MAX_ELEMENTS).forEach { e ->
                    addJsonObject {
                        put("ref", e.ref)
                        put("role", e.role)
                        put("name", if (e.secret) "[secret]" else e.name)
                        put("center_x", e.centerX)
                        put("center_y", e.centerY)
                        putJsonArray("bounds") { e.bounds.forEach { add(it) } }
                        e.resourceId?.let { put("resource_id", it) }
                        put("clickable", e.clickable)
                        put("editable", e.editable)
                        put("scrollable", e.scrollable)
                        put("focused", e.focused)
                        put("secret", e.secret)
                        put("placeholder", e.placeholder)
                        putJsonArray("states") { e.states.forEach { add(it) } }
                    }
                }
            }
            putJsonArray("visible_texts") { snap.visibleTexts.take(MAX_ELEMENTS).forEach { add(it) } }
            put("safety_policy", policy.toJson())
            put("otp_allowed", policy.allowNotificationOtpAutoLogin)
            put("otp_meta", otpMeta.toJson())
            put("screenshot", snap.screenshot?.toJson() ?: JsonNull)
            put("screenshot_omitted_reason", snap.screenshotOmittedReason)
            put("screenshot_redacted", snap.screenshotRedacted)
            if (passiveVerdict is GateDecision.RequirePhone) {
                putJsonObject("screen_gate") {
                    put("gated", true)
                    put("waiting_for", passiveVerdict.waitingFor)
                    put("reason", passiveVerdict.reason)
                    passiveVerdict.app?.let { put("app", it) }
                }
            } else {
                put("screen_gate", JsonNull)
            }
            put("overlay_control", _controlState.value.toJson())
        }
    }

    private suspend fun executeAction(body: JsonObject): JsonObject {
        ensureAccessibilityReady()
        val taskId = body.string("task_id")
        val snapshotId = body.string("snapshot_id").orEmpty()
        val action = body.string("action")?.lowercase().orEmpty()
        val params = (body["params"] as? JsonObject) ?: (body["args"] as? JsonObject) ?: JsonObject(emptyMap())
        // A text action cannot adopt a task: the exact observe and its owner are required.
        val observedOwner = textOwner
        textOwner = null
        if (action.isEmpty()) {
            throw PhoneControlException("invalid_params", "action is required")
        }
        if (taskId != null && action != "input_text") {
            ensureSessionTaskId(taskId)
            rememberStep(body.int("step") ?: lastKnownStep)
            markActive()
        }
        val ctrl = _controlState.value
        when {
            ctrl.stopRequested -> return actionResult(
                ok = false,
                cancelledOnPhone = true,
                detail = copy.stopped,
                error = copy.stopped,
            )
            ctrl.takeoverRequested -> return actionResult(
                ok = false,
                gated = true,
                waitingFor = WAITING_MANUAL_TAKEOVER,
                reason = copy.takenOver,
            )
            ctrl.paused -> return actionResult(
                ok = false,
                pausedOnPhone = true,
                detail = copy.paused,
                error = copy.paused,
            )
        }
        if (action == "input_text") {
            if (taskId == null || taskId != ctrl.taskId || observedOwner !== ctrl || attention != null ||
                snapshotId.isBlank() || snapshotId != lastSnapshot?.snapshotId ||
                ("ref" in params && params.string("ref") == null) || "x" in params || "y" in params ||
                params.rawString("text") in handedOutCodes()
            ) return actionFailed("Text target expired; hand to user", lastApp)
            rememberStep(body.int("step") ?: lastKnownStep)
            markActive()
        } else if (action == "paste") {
            // Paste is a write into a specific field: require the exact fresh
            // observation the planner acted on, the active task and no attention.
            val expectedHash = params.string("expected_sha256").orEmpty()
            if (taskId == null || taskId != ctrl.taskId || attention != null ||
                snapshotId.isBlank() || snapshotId != lastSnapshot?.snapshotId ||
                !SafePaste.validHash(expectedHash) || "x" in params || "y" in params ||
                params.rawString("text") != null
            ) return actionFailed("Paste target expired or proof invalid; hand to user", lastApp)
            rememberStep(body.int("step") ?: lastKnownStep)
            markActive()
            body.string("narration")?.let { if (attention == null) publish(status = "running", summary = it) }
        } else {
            body.string("narration")?.let { if (attention == null) publish(status = "running", summary = it) }
        }

        // With no screen held, a tap_xy would be checked against nothing (no package, label or visible text) and pass
        // every gate, payment blocking included. Read the screen first so the gate sees what the point lands on.
        val snap = lastSnapshot ?: if (action == "tap_xy") captureForGate() else null
        val app = snap?.topPackage
        if (app != null) lastApp = app
        val ref = params.string("ref")
        val tapX = params.int("x")
        val tapY = params.int("y")
        val targetEl = when {
            action == "tap_xy" && tapX != null && tapY != null -> snap?.findElementAt(tapX, tapY)
            ref != null -> snap?.findRef(ref)
            else -> null
        }
        if (snap?.imeVisible == true && action in setOf("tap_xy", "tap", "double_tap", "long_press")) {
            val x = if (action == "tap_xy") tapX else targetEl?.centerX
            val y = if (action == "tap_xy") tapY else targetEl?.centerY
            if (x == null || y == null || snap.imeBounds.blocksImeTap(x, y)) {
                return actionFailed("Keyboard may cover this target; dismiss and re-observe", app)
            }
        }
        val explicitReason = params.string("reason") ?: params.string("message")
        val targetLabel = listOfNotNull(
            targetEl?.name?.takeIf { it.isNotBlank() },
            // The text typed into a field is not a target label: a search for "pay now" must not trip the payment gate.
            params.string("text")?.takeIf { action != "input_text" },
            explicitReason,
        ).joinToString(" ")

        val verdict = gate.evaluate(
            ActionRiskContext(
                actionName = action,
                targetLabel = targetLabel,
                targetResourceId = targetEl?.resourceId.orEmpty(),
                currentPackage = app.orEmpty(),
                visibleTexts = snap?.visibleTexts.orEmpty(),
                hasPasswordField = snap?.hasPasswordField ?: false,
            ),
        )
        if (verdict is GateDecision.RequirePhone) {
            return actionResult(
                ok = false,
                gated = true,
                waitingFor = verdict.waitingFor,
                reason = verdict.reason,
                app = verdict.app ?: app,
            )
        }

        val port = screen()
        val sid = snapshotId.ifBlank { snap?.snapshotId.orEmpty() }
        var apps: JsonArray? = null
        var otp: ExtractedOtp? = null
        val outcome: ActionOutcome = when (action) {
            "tap" -> port.tapRef(ref ?: return actionFailed("tap requires params.ref", app), sid)
            "tap_xy" -> port.tapXY(
                tapX ?: return actionFailed("tap_xy requires params.x", app),
                tapY ?: return actionFailed("tap_xy requires params.y", app),
            )
            "double_tap" -> port.doubleTapRef(ref ?: return actionFailed("double_tap requires params.ref", app), sid)
            "long_press" -> port.longPressRef(ref ?: return actionFailed("long_press requires params.ref", app), sid)
            "swipe" -> {
                fun coord(name: String) = params.int(name)
                port.swipe(
                    coord("x1") ?: return actionFailed("swipe requires params.x1", app),
                    coord("y1") ?: return actionFailed("swipe requires params.y1", app),
                    coord("x2") ?: return actionFailed("swipe requires params.x2", app),
                    coord("y2") ?: return actionFailed("swipe requires params.y2", app),
                    (params.int("duration_ms") ?: 320).coerceIn(50, 2000).toLong(),
                )
            }
            "scroll" -> port.scroll(ref, sid.ifBlank { null }, down = !params.string("direction").equals("up", ignoreCase = true))
            "input_text" -> port.inputText(
                ref,
                sid.ifBlank { null },
                params.rawString("text") ?: return actionFailed("input_text requires params.text", app),
                params.bool("clear_first") ?: true,
            ) { risk ->
                val state = deviceStateProvider.snapshot()
                state.interactive && state.userUnlocked && !state.keyguardShowing && !state.deviceLocked &&
                    state.helperAvailable && state.permissions.accessibility && state.masterEnabled &&
                    masterEnabledProvider() && _controlState.value === observedOwner && attention == null &&
                    lastSnapshot === snap && risk.currentPackage == app && gate.evaluate(risk) == GateDecision.Allow
            }
            "paste" -> {
                val expectedHash = params.string("expected_sha256")
                    ?: return actionFailed("paste requires params.expected_sha256", app)
                val expectedNonce = params.string("clip_nonce")
                port.pasteVerified(
                    ref,
                    sid.ifBlank { null },
                    expectedHash,
                    expectedNonce,
                ) { risk ->
                    val state = deviceStateProvider.snapshot()
                    state.interactive && state.userUnlocked && !state.keyguardShowing && !state.deviceLocked &&
                        state.helperAvailable && state.permissions.accessibility && state.masterEnabled &&
                        masterEnabledProvider() && attention == null &&
                        lastSnapshot === snap && risk.currentPackage == app && gate.evaluate(risk) == GateDecision.Allow
                }
            }
            "press_back" -> port.pressBack()
            "press_home" -> port.pressHome()
            "press_recents" -> port.pressRecents()
            "launch_app" -> {
                val target = params.string("app") ?: return actionFailed("launch_app requires params.app", app)
                if (target.contains("://")) {
                    return actionFailed("URI scheme deep links are forbidden; launch apps by package or app name only", app)
                }
                port.launchApp(target)
            }
            "list_apps" -> {
                val listed = port.listLaunchableApps().take(MAX_LISTED_APPS)
                apps = buildJsonArray {
                    listed.forEach { a ->
                        addJsonObject {
                            put("package_name", a.packageName)
                            put("label", a.label)
                        }
                    }
                }
                ActionOutcome.Ok("Listed ${listed.size} launchable apps", uiChanged = false)
            }
            "wait" -> {
                val ms = (params.int("ms") ?: 1500).coerceIn(200, 10_000).toLong()
                port.waitMs(ms)
                ActionOutcome.Ok("Waited ${ms}ms", uiChanged = false)
            }
            "fill_verification_code" -> port.fillVerificationCode(
                ref = ref,
                snapshotId = sid.ifBlank { null },
                otpId = params.string("otp_id"),
                appHint = params.string("app_hint"),
                sinceMs = params.long("since_ms") ?: 0L,
                clearFirst = params.bool("clear_first") ?: true,
            )
            "read_verification_code" -> {
                val found = port.consumeOtp(
                    sinceMs = params.long("since_ms") ?: 0L,
                    appHint = params.string("app_hint"),
                    otpId = params.string("otp_id"),
                    consume = true,
                )
                if (found == null) {
                    ActionOutcome.Failed("No recent unconsumed verification code found in notifications")
                } else {
                    otp = found
                    ActionOutcome.Ok("Read verification code from ${found.senderOrTitle} (${found.packageName})", uiChanged = false)
                }
            }
            else -> return actionFailed("Unsupported action: $action", app)
        }

        return when (outcome) {
            is ActionOutcome.Ok -> actionResult(ok = true, app = app, detail = outcome.detail, uiChanged = outcome.uiChanged, apps = apps, otp = otp)
            is ActionOutcome.Failed -> actionResult(ok = false, app = app, detail = outcome.error, error = outcome.error, apps = apps)
        }
    }

    private suspend fun captureForGate(): ScreenSnapshot =
        screen().captureSnapshot(includeScreenshot = false).also { lastSnapshot = it }

    private suspend fun consumeOtp(body: JsonObject): JsonObject {
        if (!safetyPolicyProvider().allowNotificationOtpAutoLogin) {
            return buildJsonObject {
                put("ok", false)
                put("gated", true)
                put("waiting_for", "login_verification")
                put("reason", "Notification OTP auto-login is disabled on phone")
            }
        }
        val consume = body.bool("consume") ?: true
        val found = screen().consumeOtp(
            windowMs = (body.long("window_ms") ?: 180_000L).coerceIn(1_000L, 600_000L),
            sinceMs = body.long("since_ms") ?: 0L,
            appHint = body.string("app_hint"),
            otpId = body.string("otp_id"),
            consume = consume,
        ) ?: return buildJsonObject {
            put("ok", false)
            put("available", false)
            put("gated", false)
            put("reason", "No matching unconsumed OTP found")
        }
        return buildJsonObject {
            put("ok", true)
            put("available", true)
            put("gated", false)
            put("otp_id", found.otpId)
            put("code", found.code)
            put("package_name", found.packageName)
            put("sender", found.senderOrTitle)
            put("posted_at_ms", found.postedAtMs)
            put("redacted_preview", found.redactedPreview)
            put("consumed", consume)
        }
    }

    private fun syncSession(body: JsonObject): JsonObject {
        val taskId = body.string("task_id") ?: throw PhoneControlException("invalid_params", "task_id is required")
        val status = body.string("status")?.lowercase().orEmpty()
        val summary = body.string("summary").orEmpty()
        ensureSessionTaskId(taskId)
        rememberStep(body.int("step") ?: lastKnownStep)
        body.string("app")?.let { lastApp = it }
        // A stop on the phone is final: until the hub ends the task, a non-terminal update (a repeated
        // waiting_on_phone, a running sent before the hub read stop_requested, a retry) neither asks for the person
        // again, nor shows the task as running, nor clears the flags the hub has yet to read.
        val stopped = _controlState.value.stopRequested && status !in TERMINAL_STATUSES
        if (body.bool("clear_flags") == true && !stopped) {
            setControl(OverlayControlState(taskId = taskId))
            setAttention(null)
        }
        // The person's choices as they stand before this call; a poll (no status) reads them and changes nothing.
        val control = _controlState.value
        when {
            status.isEmpty() || stopped -> Unit
            status in TERMINAL_STATUSES -> {
                setAttention(null)
                publish(status = status, summary = summary.ifBlank { copy.labelFor(status) }, active = false)
                endSession()
                onSessionLifecycle(false, true)
            }
            status == STATUS_WAITING_ON_PHONE -> {
                val waitingFor = body.string("waiting_for") ?: WAITING_HAND_TO_USER
                val reason = summary.ifBlank { copy.attentionNeeded }
                // The hub's hint wins (`requires_foreground`, then `handover_hint`); otherwise only hardware and system
                // limits need the full screen.
                val fullscreen = body.bool("requires_foreground")
                    ?: (body.string("handover_hint").equals("fullscreen", ignoreCase = true) ||
                        HandoverRules.needsFullscreen(waitingFor, reason, lastApp))
                val request = AttentionRequest(taskId, waitingFor, reason, lastApp, fullscreen)
                // Once the person has taken over, the request is already answered on the phone.
                if (!_controlState.value.takeoverRequested) {
                    setAttention(request)
                    setControl(_controlState.value.copy(handoverPhase = HandoverPhase.PENDING_ATTENTION))
                }
                publish(status = status, summary = reason)
                markActive()
            }
            else -> {
                setAttention(null)
                val cur = _controlState.value
                if (!cur.takeoverRequested && cur.handoverPhase != HandoverPhase.NONE) {
                    setControl(cur.copy(handoverPhase = HandoverPhase.NONE))
                }
                publish(status = status, summary = summary.ifBlank { copy.labelFor(status) })
                markActive()
            }
        }
        if (status.isEmpty()) markActive()
        return buildJsonObject {
            put("task_id", taskId)
            put("overlay_control", control.toJson())
        }
    }

    /** Pause or resume from the phone. False when no task runs or it was stopped. */
    fun togglePauseFromPhone(): Boolean {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested) return false
        val paused = !cur.paused
        setControl(cur.copy(paused = paused, resumedFromPhone = false))
        publish(status = if (paused) "paused" else "running", summary = if (paused) copy.paused else copy.resumed)
        return true
    }

    /**
     * The person takes the phone: the task stops acting (actions return `manual_takeover`) until [handBackFromPhone].
     * Also answers a `waiting_on_phone` request: the person is now handling it.
     */
    fun takeOverFromPhone(): Boolean {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested) return false
        val currentScreen = screenRef.get()
        if (currentScreen?.isUsingVirtualDisplay() == true) {
            val _ = currentScreen.bringVirtualTaskToForeground()
        }
        // A request that needs the full screen gets it at once; anything else is handled in place first.
        val phase = if (attention?.fullscreen == true) HandoverPhase.FULLSCREEN else HandoverPhase.INLINE
        setControl(cur.copy(takeoverRequested = true, resumedFromPhone = false, handoverPhase = phase))
        setAttention(null)
        publish(status = STATUS_WAITING_ON_PHONE, summary = if (phase == HandoverPhase.FULLSCREEN) copy.fullScreen else copy.takenOver)
        return true
    }

    /**
     * From an inline handover to the full screen: Persona's assistant overlay steps aside ([AssistOverlayHandoverBus])
     * until the person hands back or stops. False unless the person has taken over in place.
     */
    fun switchToFullScreenFromPhone(): Boolean {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested || !cur.takeoverRequested || cur.handoverPhase != HandoverPhase.INLINE) return false
        setControl(cur.copy(handoverPhase = HandoverPhase.FULLSCREEN))
        publish(status = STATUS_WAITING_ON_PHONE, summary = copy.fullScreen)
        return true
    }

    /** The person is done on the phone: the task continues (`resumed_from_phone`), unpaused. */
    fun handBackFromPhone(): Boolean {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested) return false
        setControl(cur.copy(takeoverRequested = false, paused = false, resumedFromPhone = true, handoverPhase = HandoverPhase.NONE))
        setAttention(null)
        publish(status = "running", summary = copy.handedBack)
        return true
    }

    /**
     * Emergency stop: the task acts no more (`cancelled_on_phone`), the hub reads `stop_requested` on its next call,
     * and the phone stops keeping the connection for it. The task id stays until the hub ends it, so that read works.
     */
    fun stopFromPhone(): Boolean {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested) return false
        setControl(
            cur.copy(stopRequested = true, userCancelled = true, paused = false, takeoverRequested = false, handoverPhase = HandoverPhase.NONE),
        )
        setAttention(null)
        publish(status = "cancelled", summary = copy.stopped, active = false)
        lastSnapshot = null
        screenRef.get()?.releaseVirtualDisplay()
        screenRef.get()?.clearCaches()
        onSessionLifecycle(false, true)
        return true
    }

    /** The hub went away during a task: pause it so nothing runs on stale instructions; the person can resume or stop. */
    fun pauseForDisconnect() {
        val cur = _controlState.value
        if (cur.taskId == null || cur.stopRequested) return
        setControl(cur.copy(paused = true))
        publish(status = "paused", summary = copy.connectionLost)
    }

    /** Forgets the current task and its cached screen, for example when the switch turns off or the hub stays away. */
    fun resetSession() {
        val hadTask = _controlState.value.taskId != null
        endSession()
        if (hadTask) onOverlayUpdate(OverlayTaskSummary.Idle)
    }

    private fun endSession() {
        setControl(OverlayControlState())
        setAttention(null)
        lastKnownStep = 0
        lastSnapshot = null
        lastApp = null
        screenRef.get()?.releaseVirtualDisplay()
        screenRef.get()?.clearCaches()
    }

    private fun ensureSessionTaskId(taskId: String) {
        if (_controlState.value.taskId != taskId) {
            setControl(OverlayControlState(taskId = taskId))
            setAttention(null)
            lastKnownStep = 0
            lastApp = null
        }
    }

    /** Every change of the person's choices goes here, so the assistant overlay hold follows the handover phase. */
    private fun setControl(state: OverlayControlState) {
        _controlState.value = state
        if (state.handoverPhase == HandoverPhase.FULLSCREEN) {
            AssistOverlayHandoverBus.suspendForFullscreen(assistHoldKey)
        } else {
            AssistOverlayHandoverBus.releaseFullscreen(assistHoldKey)
        }
    }

    /** A call for the current task: keep the connection for it, unless the person stopped it on the phone. */
    private fun markActive() {
        if (!_controlState.value.stopRequested) onSessionLifecycle(true, false)
    }

    private fun setAttention(request: AttentionRequest?) {
        if (attention == request) return
        attention = request
        onAttention(request)
    }

    private fun publish(status: String, summary: String, active: Boolean = true) {
        val ctrl = _controlState.value
        onOverlayUpdate(
            OverlayTaskSummary(
                taskId = ctrl.taskId,
                status = status,
                step = lastKnownStep,
                summary = summary,
                paused = ctrl.paused,
                takenOver = ctrl.takeoverRequested,
                waitingOnPhone = attention != null,
                active = active,
                handoverPhase = ctrl.handoverPhase,
            ),
        )
    }

    private fun rememberStep(step: Int) {
        if (step > 0) {
            lastKnownStep = step
        }
    }

    private fun actionFailed(msg: String, app: String? = null): JsonObject =
        actionResult(ok = false, app = app, detail = msg, error = msg)

    private fun actionResult(
        ok: Boolean,
        gated: Boolean = false,
        waitingFor: String? = null,
        reason: String? = null,
        app: String? = null,
        detail: String? = null,
        uiChanged: Boolean = false,
        apps: JsonArray? = null,
        otp: ExtractedOtp? = null,
        error: String? = null,
        pausedOnPhone: Boolean = false,
        cancelledOnPhone: Boolean = false,
    ): JsonObject = buildJsonObject {
        put("ok", ok)
        put("gated", gated)
        put("waiting_for", waitingFor)
        put("reason", reason)
        put("app", app)
        put("detail", detail)
        put("ui_changed", uiChanged)
        put("paused_on_phone", pausedOnPhone)
        put("cancelled_on_phone", cancelledOnPhone)
        put("apps", apps ?: JsonArray(emptyList()))
        if (otp != null) {
            putJsonObject("otp") {
                put("available", true)
                put("otp_id", otp.otpId)
                put("code", otp.code)
                put("sender", otp.senderOrTitle)
                put("package_name", otp.packageName)
                put("posted_at_ms", otp.postedAtMs)
                put("redacted_preview", otp.redactedPreview)
            }
        } else {
            put("otp", JsonNull)
        }
        error?.let { put("error", it) }
        put("overlay_control", _controlState.value.toJson())
    }

    /**
     * The screenshot as `observe` may return it: unchanged, with the handed-out codes covered, or left out with
     * [OtpScreenshotGuard.OMIT_REASON] when they cannot be located or covered. [unmasked] is the frame before
     * [maskingCodes], where the codes can still be found.
     */
    private fun ScreenSnapshot.guardingScreenshot(unmasked: ScreenSnapshot, codes: Set<String>, quality: Int): ScreenSnapshot {
        val shot = screenshot ?: return this
        return when (val plan = OtpScreenshotGuard.plan(unmasked, codes)) {
            ScreenshotGuardPlan.Unchanged -> this
            is ScreenshotGuardPlan.Omit -> copy(screenshot = null, screenshotOmittedReason = plan.reason)
            is ScreenshotGuardPlan.Cover -> {
                val covered = screenshotRedactor.cover(shot, plan.rects, quality)
                if (covered == null) {
                    copy(screenshot = null, screenshotOmittedReason = OtpScreenshotGuard.OMIT_REASON)
                } else {
                    copy(screenshot = covered, screenshotRedacted = true)
                }
            }
        }
    }

    private fun ScreenSnapshot.maskingCodes(codes: Set<String>): ScreenSnapshot {
        if (codes.isEmpty()) return this
        fun mask(text: String): String = codes.fold(text) { acc, code -> OtpExtractor.redactCode(acc, code) }
        return copy(
            elements = elements.map { e ->
                val name = mask(e.name)
                val placeholder = e.placeholder?.let(::mask)
                if (name == e.name && placeholder == e.placeholder) e else e.copy(name = name, placeholder = placeholder)
            },
            visibleTexts = visibleTexts.map(::mask),
        )
    }

    /**
     * The primitive argument [key], or null when it is absent or JSON null. An object or array where a primitive belongs
     * is the caller's mistake and answers `invalid_params` instead of failing the whole relay call.
     */
    private fun JsonObject.primitive(key: String): JsonPrimitive? = when (val value = this[key]) {
        null, JsonNull -> null
        is JsonPrimitive -> value
        else -> throw PhoneControlException("invalid_params", "$key must be a string, number or boolean")
    }

    private fun JsonObject.bool(key: String): Boolean? = primitive(key)?.booleanOrNull

    private fun JsonObject.int(key: String): Int? = primitive(key)?.intOrNull

    private fun JsonObject.long(key: String): Long? = primitive(key)?.longOrNull

    private fun JsonObject.rawString(key: String): String? = primitive(key)?.contentOrNull

    private fun JsonObject.string(key: String): String? =
        rawString(key)?.trim()?.takeIf { it.isNotEmpty() }

    internal companion object {
        const val MAX_ELEMENTS = 100
        const val MAX_LISTED_APPS = 80
        val TERMINAL_STATUSES = setOf("done", "failed", "cancelled")
        const val STATUS_WAITING_ON_PHONE = "waiting_on_phone"
        const val WAITING_MANUAL_TAKEOVER = "manual_takeover"
        const val WAITING_HAND_TO_USER = "hand_to_user"
    }
}
