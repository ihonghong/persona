package persona.platform.phonetools.control

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.DeviceRelayError
import persona.core.contracts.api.DeviceRelayResult

/**
 * Wire models of the `phone_control` device relay channel (remote screen control).
 *
 * The hub forwards an extension's `device.relay.call(channel = "phone_control", payload)` to the phone unchanged;
 * these types read that payload (`op`, `idempotency_key`, `args`) and build the result and the registration `meta`.
 * Key names match the persona-phone extension in nwverse/persona-extensions (`extensions/persona-phone/model.go`).
 */

/** System permissions the channel reports in its registration meta and in `device_state`. */
data class PhoneControlPermissions(
    val accessibility: Boolean = false,
    val notificationListener: Boolean = false,
    val overlay: Boolean = false,
    val screenCapture: Boolean = false,
    val batteryOptimizationIgnored: Boolean = false,
    val postNotifications: Boolean = false,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("accessibility", accessibility)
        put("notification_listener", notificationListener)
        put("overlay", overlay)
        put("screen_capture", screenCapture)
        put("battery_optimization_ignored", batteryOptimizationIgnored)
        put("post_notifications", postNotifications)
    }
}

/** The phone-side safety policy as the extension reads it (read-only on the hub side). */
data class PhoneControlSafetyPolicy(
    val allowNotificationOtpAutoLogin: Boolean = true,
    val blockRealPayment: Boolean = true,
    val allowNormalActionsDirectly: Boolean = true,
    val requirePhoneForBiometricOrCaptcha: Boolean = true,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("allow_notification_otp_auto_login", allowNotificationOtpAutoLogin)
        put("block_real_payment", blockRealPayment)
        put("allow_normal_actions_directly", allowNormalActionsDirectly)
        put("require_phone_for_biometric_or_captcha", requirePhoneForBiometricOrCaptcha)
    }
}

/** Live device state carried in the registration meta under `runtime`. */
data class PhoneControlRuntimeInfo(
    val interactive: Boolean = false,
    val keyguardShowing: Boolean = false,
    val deviceLocked: Boolean = false,
    val overlayActive: Boolean = false,
    val residentConnection: Boolean = false,
    // The extension's doctor/state model decodes these exact keys; they were
    // dropped during the DeviceControlSnapshot refactor and always rendered
    // false even when wireless ADB/Shizuku was connected on the phone.
    val virtualDisplayActive: Boolean = false,
    val virtualDisplayBackend: String = "none",
    val virtualDisplayReady: Boolean = false,
    val wirelessAdbPaired: Boolean = false,
    val shizukuReady: Boolean = false,
) {
    fun toWire(): JsonObject = buildJsonObject {
        put("interactive", interactive)
        put("keyguard_showing", keyguardShowing)
        put("device_locked", deviceLocked)
        put("overlay_active", overlayActive)
        put("resident_connection", residentConnection)
        put("virtual_display_active", virtualDisplayActive)
        put("virtual_display_backend", virtualDisplayBackend)
        put("virtual_display_ready", virtualDisplayReady)
        put("wireless_adb_paired", wirelessAdbPaired)
        put("shizuku_ready", shizukuReady)
    }
}

/** One `phone_control` call: the relay's call id and deadline plus the payload's `op`, `idempotency_key` and `args`. */
data class PhoneControlCall(
    val callId: String,
    val idempotencyKey: String,
    val op: String,
    val deadlineMs: Long,
    val args: JsonObject,
) {
    companion object {
        /** Reads a relay payload; null when `op` is missing or blank, or `args` is present but not an object. */
        fun fromRelayPayload(callId: String, deadlineMs: Long, payload: JsonObject): PhoneControlCall? {
            val op = (payload["op"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
            if (op.isEmpty()) return null
            val idempotencyKey = (payload["idempotency_key"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
            val args = when (val raw = payload["args"]) {
                null, JsonNull -> JsonObject(emptyMap())
                else -> raw as? JsonObject ?: return null
            }
            return PhoneControlCall(
                callId = callId,
                idempotencyKey = idempotencyKey,
                op = op,
                deadlineMs = deadlineMs,
                args = args,
            )
        }
    }
}

data class PhoneControlError(
    val code: String,
    val message: String,
)

data class PhoneControlResult(
    val ok: Boolean,
    val result: JsonObject? = null,
    val error: PhoneControlError? = null,
) {
    fun toRelayResult(): DeviceRelayResult = DeviceRelayResult(
        ok = ok,
        result = result,
        error = error?.let { DeviceRelayError(code = it.code, message = it.message) },
    )

    companion object {
        fun ok(result: JsonObject): PhoneControlResult = PhoneControlResult(ok = true, result = result, error = null)
        fun error(code: String, message: String): PhoneControlResult =
            PhoneControlResult(ok = false, result = null, error = PhoneControlError(code, message))
    }
}

/** The `meta` object of the channel's `device_relay_register` frame. */
fun buildPhoneControlRelayMeta(
    manufacturer: String,
    model: String,
    androidRelease: String,
    androidSdk: Int,
    ready: Boolean,
    capabilities: List<String>,
    permissions: PhoneControlPermissions,
    safetyPolicy: PhoneControlSafetyPolicy,
    runtime: PhoneControlRuntimeInfo,
): JsonObject = buildJsonObject {
    put("manufacturer", manufacturer)
    put("model", model)
    put("android_release", androidRelease)
    put("android_sdk", androidSdk)
    put("ready", ready)
    put("capabilities", JsonArray(capabilities.map(::JsonPrimitive)))
    put("permissions", permissions.toWire())
    put("safety_policy", safetyPolicy.toWire())
    put("runtime", runtime.toWire())
}

/** The two safety switches the user controls on the phone. */
data class SafetyGateConfig(
    val allowNotificationOtpAutoLogin: Boolean = true,
    val blockRealPayment: Boolean = true,
) {
    fun toContract(): PhoneControlSafetyPolicy = PhoneControlSafetyPolicy(
        allowNotificationOtpAutoLogin = allowNotificationOtpAutoLogin,
        blockRealPayment = blockRealPayment,
        allowNormalActionsDirectly = true,
        requirePhoneForBiometricOrCaptcha = true,
    )

    fun toJson(): JsonObject = toContract().toWire()
}

/**
 * Where a handover stands (`handover_phase` in `overlay_control`): the task asked for the person
 * ([PENDING_ATTENTION]), the person handles it in place with the status capsule ([INLINE]), or on the full screen with
 * Persona's assistant overlay out of the way ([FULLSCREEN]). Names match the persona-phone extension.
 */
enum class HandoverPhase(val wire: String) {
    NONE(""),
    PENDING_ATTENTION("pending_attention"),
    INLINE("inline"),
    FULLSCREEN("fullscreen"),
}

/** What the person on the phone asked for during a task (`overlay_control` in results). */
data class OverlayControlState(
    val taskId: String? = null,
    val paused: Boolean = false,
    val takeoverRequested: Boolean = false,
    val stopRequested: Boolean = false,
    val resumedFromPhone: Boolean = false,
    val userCancelled: Boolean = false,
    val handoverPhase: HandoverPhase = HandoverPhase.NONE,
) {
    fun toJson(): JsonObject = buildJsonObject {
        put("paused", paused)
        put("takeover_requested", takeoverRequested)
        put("stop_requested", stopRequested)
        put("resumed_from_phone", resumedFromPhone)
        if (userCancelled) {
            put("user_cancelled", true)
        }
        if (handoverPhase != HandoverPhase.NONE) {
            put("handover_phase", handoverPhase.wire)
        }
    }
}

/** An encoded screenshot attached to an `observe` result. */
data class ScreenshotPayload(
    val mimeType: String,
    val width: Int,
    val height: Int,
    val scaleX: Double,
    val scaleY: Double,
    val bytes: Int,
    val dataBase64: String,
) {
    fun toJson(): JsonObject = buildJsonObject {
        put("mime_type", mimeType)
        put("width", width)
        put("height", height)
        put("scale_x", scaleX)
        put("scale_y", scaleY)
        put("bytes", bytes)
        put("data_base64", dataBase64)
    }
}

/** Metadata of the newest unconsumed verification code; never carries the code itself. */
data class OtpMeta(
    val available: Boolean,
    val otpId: String? = null,
    val packageName: String? = null,
    val sender: String? = null,
    val postedAtMs: Long? = null,
    val redactedPreview: String? = null,
) {
    fun toJson(): JsonObject = buildJsonObject {
        put("available", available)
        if (available) {
            otpId?.let { put("otp_id", it) }
            packageName?.let { put("package_name", it) }
            sender?.let { put("sender", it) }
            postedAtMs?.let { put("posted_at_ms", it) }
            redactedPreview?.let { put("redacted_preview", it) }
        }
    }
}

/** A point-in-time view of everything that decides whether the phone can run a UI task. */
data class DeviceControlSnapshot(
    val masterEnabled: Boolean,
    val interactive: Boolean,
    val keyguardShowing: Boolean,
    val deviceLocked: Boolean,
    val secure: Boolean,
    val helperAvailable: Boolean,
    val userUnlocked: Boolean,
    val overlayActive: Boolean = false,
    val residentConnection: Boolean = false,
    val permissions: PhoneControlPermissions = PhoneControlPermissions(),
    val safetyPolicy: SafetyGateConfig = SafetyGateConfig(),
    val virtualDisplayActive: Boolean = false,
    val virtualDisplayBackend: String = "none",
    val virtualDisplayReady: Boolean = false,
    val wirelessAdbPaired: Boolean = false,
    val shizukuReady: Boolean = false,
) {
    val ready: Boolean
        get() = masterEnabled && permissions.accessibility && helperAvailable && userUnlocked && !deviceLocked && !keyguardShowing

    val status: String
        get() = when {
            !masterEnabled -> "control_disabled"
            !permissions.accessibility || !helperAvailable -> "accessibility_disabled"
            !userUnlocked || deviceLocked || keyguardShowing -> "locked"
            else -> "ready"
        }

    val message: String
        get() = when (status) {
            "control_disabled" -> "Remote phone control is turned off on the phone."
            "accessibility_disabled" -> "Accessibility service is not enabled on the phone."
            "locked" -> "Phone screen is locked. Unlock the phone to run UI tasks."
            else -> "Ready for remote phone control."
        }

    fun toRuntimeInfo(): PhoneControlRuntimeInfo = PhoneControlRuntimeInfo(
        interactive = interactive,
        keyguardShowing = keyguardShowing,
        deviceLocked = deviceLocked,
        overlayActive = overlayActive,
        residentConnection = residentConnection,
        virtualDisplayActive = virtualDisplayActive,
        virtualDisplayBackend = virtualDisplayBackend,
        virtualDisplayReady = virtualDisplayReady,
        wirelessAdbPaired = wirelessAdbPaired,
        shizukuReady = shizukuReady,
    )

    fun toDeviceJson(): JsonObject = buildJsonObject {
        put("interactive", interactive)
        put("keyguard_showing", keyguardShowing)
        put("device_locked", deviceLocked)
        put("secure", secure)
        put("helper_available", helperAvailable)
        put("user_unlocked", userUnlocked)
        put("ready", ready)
        put("virtual_display_active", virtualDisplayActive)
        put("virtual_display_backend", virtualDisplayBackend)
        put("virtual_display_ready", virtualDisplayReady)
        put("wireless_adb_paired", wirelessAdbPaired)
        put("shizuku_ready", shizukuReady)
        put("overlay_active", overlayActive)
        put("resident_connection", residentConnection)
    }

    /** The `device_state` result. */
    fun toResultJson(activeTaskId: String, overlayControl: OverlayControlState): JsonObject = buildJsonObject {
        put("status", status)
        put("ready", ready)
        put("message", message)
        put("device", toDeviceJson())
        put("permissions", permissions.toWire())
        put("safety_policy", safetyPolicy.toJson())
        put("active_task_id", activeTaskId)
        put("overlay_control", overlayControl.toJson())
    }
}

fun interface DeviceControlStateProvider {
    fun snapshot(): DeviceControlSnapshot
}

/** A failure answered as `{ok: false, error: {code, message}}` on the relay. */
class PhoneControlException(
    val code: String,
    override val message: String,
) : RuntimeException(message)
