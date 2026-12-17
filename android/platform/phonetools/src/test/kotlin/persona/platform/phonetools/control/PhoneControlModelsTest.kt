package persona.platform.phonetools.control

import kotlinx.coroutines.async
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneControlModelsTest {

    @Test
    fun relayPayloadReadsOpKeyAndArgs() {
        val call = PhoneControlCall.fromRelayPayload(
            callId = "c1",
            deadlineMs = 5_000L,
            payload = buildJsonObject {
                put("op", " observe ")
                put("idempotency_key", "task-1:s3:observe")
                put("args", buildJsonObject { put("task_id", "task-1") })
            },
        )!!
        assertEquals("observe", call.op)
        assertEquals("task-1:s3:observe", call.idempotencyKey)
        assertEquals("task-1", call.args["task_id"]!!.jsonPrimitive.content)
        assertEquals(5_000L, call.deadlineMs)
    }

    @Test
    fun relayPayloadTreatsMissingOrNullArgsAsEmptyAndRejectsBadShapes() {
        val noArgs = PhoneControlCall.fromRelayPayload("c1", 1_000L, buildJsonObject { put("op", "device_state") })!!
        assertEquals(JsonObject(emptyMap()), noArgs.args)
        val nullArgs = PhoneControlCall.fromRelayPayload(
            "c2",
            1_000L,
            JsonObject(mapOf("op" to JsonPrimitive("device_state"), "args" to kotlinx.serialization.json.JsonNull)),
        )!!
        assertEquals(JsonObject(emptyMap()), nullArgs.args)

        assertNull(PhoneControlCall.fromRelayPayload("c3", 1_000L, buildJsonObject { put("op", "  ") }))
        assertNull(PhoneControlCall.fromRelayPayload("c4", 1_000L, buildJsonObject { put("op", 7) }))
        assertNull(
            PhoneControlCall.fromRelayPayload(
                "c5",
                1_000L,
                JsonObject(mapOf("op" to JsonPrimitive("action"), "args" to JsonArray(emptyList()))),
            ),
        )
    }

    @Test
    fun resultMapsToRelayResult() {
        val ok = PhoneControlResult.ok(buildJsonObject { put("status", "ready") }).toRelayResult()
        assertTrue(ok.ok)
        assertNull(ok.error)
        val failed = PhoneControlResult.error("control_disabled", "off").toRelayResult()
        assertFalse(failed.ok)
        assertEquals("control_disabled", failed.error?.code)
        assertEquals("off", failed.error?.message)
    }

    @Test
    fun relayMetaCarriesTheKeysTheExtensionReads() {
        val meta = buildPhoneControlRelayMeta(
            manufacturer = "Example",
            model = "Phone 1",
            androidRelease = "15",
            androidSdk = 35,
            ready = true,
            capabilities = listOf("device_state", "observe"),
            permissions = PhoneControlPermissions(accessibility = true),
            safetyPolicy = SafetyGateConfig(blockRealPayment = false).toContract(),
            runtime = PhoneControlRuntimeInfo(interactive = true, residentConnection = true),
        )
        assertEquals(
            setOf(
                "manufacturer", "model", "android_release", "android_sdk", "ready",
                "capabilities", "permissions", "safety_policy", "runtime",
            ),
            meta.keys,
        )
        assertEquals(listOf("device_state", "observe"), meta["capabilities"]!!.jsonArray.map { it.jsonPrimitive.content })
        assertTrue(meta["permissions"]!!.jsonObject["accessibility"]!!.jsonPrimitive.boolean)
        val policy = meta["safety_policy"]!!.jsonObject
        assertFalse(policy["block_real_payment"]!!.jsonPrimitive.boolean)
        assertTrue(policy["require_phone_for_biometric_or_captcha"]!!.jsonPrimitive.boolean)
        assertTrue(meta["runtime"]!!.jsonObject["resident_connection"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun runtimeWireCarriesAdbAndVirtualDisplayStateTheExtensionReads() {
        val runtime = PhoneControlRuntimeInfo(
            interactive = true,
            virtualDisplayActive = false,
            virtualDisplayBackend = "builtin_wireless_adb",
            virtualDisplayReady = true,
            wirelessAdbPaired = true,
            shizukuReady = false,
        )
        val wire = runtime.toWire()
        assertTrue(wire["wireless_adb_paired"]!!.jsonPrimitive.boolean)
        assertFalse(wire["shizuku_ready"]!!.jsonPrimitive.boolean)
        assertTrue(wire["virtual_display_ready"]!!.jsonPrimitive.boolean)
        assertEquals("builtin_wireless_adb", wire["virtual_display_backend"]!!.jsonPrimitive.content)

        val deviceJson = DeviceControlSnapshot(
            masterEnabled = true,
            interactive = true,
            keyguardShowing = false,
            deviceLocked = false,
            secure = true,
            helperAvailable = true,
            userUnlocked = true,
            wirelessAdbPaired = true,
            shizukuReady = true,
            virtualDisplayBackend = "shizuku",
            virtualDisplayReady = true,
        ).toDeviceJson()
        assertTrue(deviceJson["wireless_adb_paired"]!!.jsonPrimitive.boolean)
        assertTrue(deviceJson["shizuku_ready"]!!.jsonPrimitive.boolean)
        assertEquals("shizuku", deviceJson["virtual_display_backend"]!!.jsonPrimitive.content)
    }

    @Test
    fun snapshotStatusFollowsSwitchThenAccessibilityThenLock() {
        val base = DeviceControlSnapshot(
            masterEnabled = true,
            interactive = true,
            keyguardShowing = false,
            deviceLocked = false,
            secure = true,
            helperAvailable = true,
            userUnlocked = true,
            permissions = PhoneControlPermissions(accessibility = true),
        )
        assertEquals("ready", base.status)
        assertTrue(base.ready)
        assertEquals("control_disabled", base.copy(masterEnabled = false, keyguardShowing = true).status)
        assertEquals("accessibility_disabled", base.copy(helperAvailable = false, keyguardShowing = true).status)
        assertEquals("locked", base.copy(keyguardShowing = true).status)
        assertFalse(base.copy(keyguardShowing = true).ready)

        val json = base.toResultJson("task-1", OverlayControlState(taskId = "task-1", paused = true))
        assertEquals("ready", json["status"]!!.jsonPrimitive.content)
        assertEquals("task-1", json["active_task_id"]!!.jsonPrimitive.content)
        assertTrue(json["overlay_control"]!!.jsonObject["paused"]!!.jsonPrimitive.boolean)
        assertFalse("user_cancelled" in json["overlay_control"]!!.jsonObject)
        assertTrue(json["device"]!!.jsonObject["helper_available"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun otpMetaNeverCarriesTheCode() {
        val meta = ExtractedOtp(
            otpId = "n1",
            code = "482913",
            packageName = "com.example.sms",
            senderOrTitle = "Shop",
            postedAtMs = 1L,
            redactedPreview = "Your code is [otp-redacted]",
        ).toMeta().toJson()
        assertFalse(meta.toString().contains("482913"))
        assertEquals(setOf("available"), OtpMeta(available = false).toJson().keys)
    }

    @Test
    fun callGateReplaysCompletedResultsAndSharesInFlightOnes() = runTest {
        var now = 0L
        val gate = PhoneControlCallGate(capacity = 2, ttlMs = 1_000L, clock = { now })
        assertEquals(PhoneControlCallGate.Begin.Leader, gate.begin("a"))
        val follower = gate.begin("a") as PhoneControlCallGate.Begin.Follower
        val awaited = async { follower.deferred.await() }
        val value = buildJsonObject { put("ok", true) }
        gate.complete("a", value)
        assertEquals(value, awaited.await())
        assertEquals(PhoneControlCallGate.Begin.Cached(value), gate.begin("a"))

        now = 2_000L
        assertEquals(PhoneControlCallGate.Begin.Leader, gate.begin("a"))
    }

    @Test
    fun callGateFailureReleasesTheKeyForARetry() = runTest {
        val gate = PhoneControlCallGate()
        assertEquals(PhoneControlCallGate.Begin.Leader, gate.begin("k"))
        val follower = gate.begin("k") as PhoneControlCallGate.Begin.Follower
        gate.fail("k", IllegalStateException("boom"))
        val failure = runCatching { follower.deferred.await() }.exceptionOrNull()
        assertEquals("boom", failure?.message)
        assertEquals(PhoneControlCallGate.Begin.Leader, gate.begin("k"))
    }
}
