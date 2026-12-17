package persona.platform.phonetools.control

import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneControlExecutorTest {

    private class FakeScreenPort(
        var snapshot: ScreenSnapshot = sampleSnapshot(),
        val notifications: NotificationBuffer = NotificationBuffer(),
    ) : ScreenPort {
        var tapRefCount = 0
        var tapXYCount = 0
        var beforeInput: () -> Unit = {}
        var currentRisk = ActionRiskContext("input_text", currentPackage = "com.example.shop")
        var inputTextCalls = mutableListOf<String>()
        var pasteCalls = mutableListOf<Triple<String, String?, String?>>()
        var pasteOutcome: ActionOutcome = ActionOutcome.Ok("Pasted verified text")
        var filledCodes = mutableListOf<String>()
        var launchedApps = mutableListOf<String>()
        var cachesCleared = 0
        var captureCount = 0
        var fieldAcceptsText = true

        override suspend fun captureSnapshot(
            includeScreenshot: Boolean,
            screenshotMaxEdge: Int,
            screenshotQuality: Int,
        ): ScreenSnapshot {
            captureCount++
            return snapshot
        }

        override suspend fun tapRef(ref: String, snapshotId: String): ActionOutcome {
            tapRefCount++
            return ActionOutcome.Ok("Tapped $ref")
        }

        override suspend fun tapXY(x: Int, y: Int): ActionOutcome {
            tapXYCount++
            return ActionOutcome.Ok("Tapped ($x,$y)")
        }

        override suspend fun doubleTapRef(ref: String, snapshotId: String) = ActionOutcome.Ok("Double tapped $ref")
        override suspend fun longPressRef(ref: String, snapshotId: String) = ActionOutcome.Ok("Long pressed $ref")
        override suspend fun swipe(x1: Int, y1: Int, x2: Int, y2: Int, durationMs: Long) = ActionOutcome.Ok("Swiped")
        override suspend fun scroll(ref: String?, snapshotId: String?, down: Boolean) = ActionOutcome.Ok("Scrolled")

        override suspend fun inputText(ref: String?, snapshotId: String?, text: String, clearFirst: Boolean, authorize: (ActionRiskContext) -> Boolean): ActionOutcome {
            beforeInput()
            if (!authorize(currentRisk)) return ActionOutcome.Failed("refused")
            val _ = inputTextCalls.add(text)
            return ActionOutcome.Ok("Entered text")
        }

        override suspend fun pasteVerified(
            ref: String?,
            snapshotId: String?,
            expectedSha256: String,
            expectedNonce: String?,
            authorize: (ActionRiskContext) -> Boolean,
        ): ActionOutcome {
            if (!authorize(ActionRiskContext("paste", currentPackage = "com.example.shop"))) {
                return ActionOutcome.Failed("refused")
            }
            pasteCalls.add(Triple(expectedSha256, expectedNonce, ref))
            return pasteOutcome
        }

        override suspend fun pressBack() = ActionOutcome.Ok("Back")
        override suspend fun pressHome() = ActionOutcome.Ok("Home")
        override suspend fun pressRecents() = ActionOutcome.Ok("Recents")

        override suspend fun launchApp(packageOrName: String): ActionOutcome {
            val _ = launchedApps.add(packageOrName)
            return ActionOutcome.Ok("Launched $packageOrName")
        }

        override suspend fun listLaunchableApps(): List<LaunchableApp> =
            listOf(LaunchableApp("com.example.shop", "Shop"))

        override suspend fun findLatestOtp(windowMs: Long, sinceMs: Long, appHint: String?, otpId: String?): ExtractedOtp? =
            notifications.findLatestOtp(windowMs, sinceMs, appHint, otpId)

        override suspend fun consumeOtp(
            windowMs: Long,
            sinceMs: Long,
            appHint: String?,
            otpId: String?,
            consume: Boolean,
        ): ExtractedOtp? = notifications.consumeOtp(windowMs, sinceMs, appHint, otpId, consume)

        override suspend fun fillVerificationCode(
            ref: String?,
            snapshotId: String?,
            otpId: String?,
            appHint: String?,
            sinceMs: Long,
            clearFirst: Boolean,
        ): ActionOutcome = fillOtpThenConsume(notifications, otpId = otpId, appHint = appHint, sinceMs = sinceMs) { code ->
            if (fieldAcceptsText) {
                val _ = filledCodes.add(code)
            }
            fieldAcceptsText
        }

        override suspend fun waitMs(ms: Long) = Unit
        override fun clearCaches() {
            cachesCleared++
        }
    }

    private fun sampleDeviceState(masterEnabled: Boolean = true) = DeviceControlStateProvider {
        DeviceControlSnapshot(
            masterEnabled = masterEnabled,
            interactive = true,
            keyguardShowing = false,
            deviceLocked = false,
            secure = true,
            helperAvailable = true,
            userUnlocked = true,
            overlayActive = false,
            residentConnection = true,
            permissions = PhoneControlPermissions(
                accessibility = true,
                notificationListener = true,
                overlay = true,
                screenCapture = false,
                batteryOptimizationIgnored = true,
            ),
            safetyPolicy = SafetyGateConfig(),
        )
    }

    @Test
    fun masterSwitchOffReturnsControlDisabledWithoutTouchingScreen() = runTest {
        var factoryCalled = false
        val executor = PhoneControlExecutor(
            screenFactory = {
                factoryCalled = true
                FakeScreenPort()
            },
            masterEnabledProvider = { false },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(masterEnabled = false),
        )
        val res = executor.execute(testCall("c1", "observe"))
        assertFalse(res.ok)
        assertEquals("control_disabled", res.error?.code)
        assertFalse(factoryCalled)
    }

    @Test
    fun keyboardBoundsProtectUnderlyingRefsButAllowUnindexedWebContent() = runTest {
        val fake = FakeScreenPort(sampleSnapshot().copy(
            imeVisible = true,
            imeBounds = listOf(listOf(120, 250, 700, 600), listOf(800, 400, 1080, 600)),
        ))
        val executor = PhoneControlExecutor({ fake }, { true }, { SafetyGateConfig() }, sampleDeviceState())
        val observed = executor.execute(testCall("observe", "observe")).result!!
        assertEquals("[[120,250,700,600],[800,400,1080,600]]", observed["ime_bounds"].toString())
        suspend fun tap(id: String, x: Int, y: Int, byRef: Boolean = false) =
            executor.execute(testCall(id, "action", buildJsonObject {
                put("action", if (byRef) "tap" else "tap_xy")
                putJsonObject("params") {
                    put("x", x)
                    put("y", y)
                    if (byRef) put("ref", "@e1")
                }
            })).result!!["ok"]!!.jsonPrimitive.boolean
        assertTrue(tap("suggestion", 500, 249))
        assertTrue(tap("gap", 700, 400))
        assertFalse(tap("edge", 120, 250))
        assertFalse(tap("covered", 200, 300))
        assertFalse(tap("underlying", 10, 10, byRef = true))
        assertFalse(tap("second", 900, 420))
        fake.snapshot = fake.snapshot.copy(imeBounds = emptyList())
        val _ = executor.execute(testCall("again", "observe"))
        assertFalse(tap("unknown", 10, 10))
        assertEquals(2, fake.tapXYCount)
        assertEquals(0, fake.tapRefCount)
    }

    @Test
    fun tapXyCannotBypassPaymentConfirmationGate() = runTest {
        val fake = FakeScreenPort(
            snapshot = ScreenSnapshot(
                snapshotId = "snap-pay",
                displayId = 0,
                width = 1080,
                height = 2400,
                topPackage = "com.example.shop",
                elements = listOf(
                    UiElement(
                        ref = "@e1",
                        role = "button",
                        name = "立即支付", // i18n-ignore: test third-party payment button
                        centerX = 540,
                        centerY = 2100,
                        bounds = listOf(100, 2000, 980, 2200),
                        clickable = true,
                    ),
                ),
                visibleTexts = listOf("收银台", "立即支付"), // i18n-ignore: test third-party payment screen
                hasPasswordField = false,
                uiHash = 42L,
            ),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(blockRealPayment = true) },
            deviceStateProvider = sampleDeviceState(),
        )

        val obs = executor.execute(testCall("obs-1", "observe"))
        assertTrue(obs.ok)

        val tap = executor.execute(
            testCall(
                callId = "act-1",
                op = "action",
                args = buildJsonObject {
                    put("action", "tap_xy")
                    putJsonObject("params") {
                        put("x", 540)
                        put("y", 2100)
                    }
                },
            ),
        )
        assertTrue(tap.ok)
        val data = tap.result!!
        assertFalse(data["ok"]!!.jsonPrimitive.boolean)
        assertTrue(data["gated"]!!.jsonPrimitive.boolean)
        assertEquals("payment_confirmation", data["waiting_for"]!!.jsonPrimitive.content)
        assertEquals(0, fake.tapXYCount)
    }

    private fun paymentSnapshot() = ScreenSnapshot(
        snapshotId = "snap-pay",
        displayId = 0,
        width = 1080,
        height = 2400,
        topPackage = "com.example.shop",
        elements = listOf(
            UiElement(
                ref = "@e1",
                role = "button",
                name = "立即支付", // i18n-ignore: test third-party payment button
                centerX = 540,
                centerY = 2100,
                bounds = listOf(100, 2000, 980, 2200),
                clickable = true,
            ),
        ),
        visibleTexts = listOf("收银台", "立即支付"), // i18n-ignore: test third-party payment screen
        hasPasswordField = false,
        uiHash = 42L,
    )

    private fun tapXyCall(callId: String, taskId: String? = null) = testCall(
        callId = callId,
        op = "action",
        args = buildJsonObject {
            taskId?.let { put("task_id", it) }
            put("action", "tap_xy")
            putJsonObject("params") {
                put("x", 540)
                put("y", 2100)
            }
        },
    )

    @Test
    fun tapXyWithoutAnObserveStillMeetsThePaymentGate() = runTest {
        val fake = FakeScreenPort(snapshot = paymentSnapshot())
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(blockRealPayment = true) },
            deviceStateProvider = sampleDeviceState(),
        )

        // The very first call of a task is a blind tap_xy: the executor reads the screen before the gate.
        val blind = executor.execute(tapXyCall("blind-1", taskId = "task-1")).result!!
        assertTrue(blind["gated"]!!.jsonPrimitive.boolean)
        assertEquals("payment_confirmation", blind["waiting_for"]!!.jsonPrimitive.content)
        assertEquals(1, fake.captureCount)
        assertEquals(0, fake.tapXYCount)

        // A terminal session call drops the held screen; the next blind tap_xy reads it again.
        val _ = executor.execute(
            testCall("end-1", "session", buildJsonObject {
                put("task_id", "task-1")
                put("status", "done")
            }),
        )
        val afterEnd = executor.execute(tapXyCall("blind-2")).result!!
        assertTrue(afterEnd["gated"]!!.jsonPrimitive.boolean)
        assertEquals(2, fake.captureCount)
        assertEquals(0, fake.tapXYCount)

        // On an ordinary screen the read lets the tap through.
        executor.resetSession()
        fake.snapshot = sampleSnapshot()
        val ordinary = executor.execute(tapXyCall("blind-3")).result!!
        assertTrue(ordinary["ok"]!!.jsonPrimitive.boolean)
        assertEquals(3, fake.captureCount)
        assertEquals(1, fake.tapXYCount)

        // With a screen held, tap_xy reuses it and does not read the screen again.
        val _ = executor.execute(tapXyCall("held-1")).result!!
        assertEquals(3, fake.captureCount)
        assertEquals(2, fake.tapXYCount)
    }

    @Test
    fun nonPrimitiveArgumentsAnswerInvalidParams() = runTest {
        val fake = FakeScreenPort()
        fake.notifications.record(
            NotificationEntry("sms-1", "com.android.mms", "ShopApp", "Your verification code is 552901", postedAtMs = System.currentTimeMillis()),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
        )

        val observe = executor.execute(testCall("o1", "observe", buildJsonObject { putJsonObject("include_screenshot") {} }))
        assertFalse(observe.ok)
        assertEquals("invalid_params", observe.error?.code)
        assertTrue(observe.error!!.message.contains("include_screenshot"))

        val tap = executor.execute(
            testCall("a1", "action", buildJsonObject {
                put("action", "tap_xy")
                putJsonObject("params") {
                    put("x", JsonArray(listOf(JsonPrimitive(1), JsonPrimitive(2))))
                    put("y", 10)
                }
            }),
        )
        assertFalse(tap.ok)
        assertEquals("invalid_params", tap.error?.code)
        assertEquals(0, fake.tapXYCount)

        val session = executor.execute(testCall("s1", "session", buildJsonObject { putJsonObject("task_id") {} }))
        assertEquals("invalid_params", session.error?.code)

        val otp = executor.execute(testCall("c1", "otp_consume", buildJsonObject { put("otp_id", JsonArray(emptyList())) }))
        assertEquals("invalid_params", otp.error?.code)
        assertNotNull("a refused call spends nothing", fake.notifications.findLatestOtp())

        // A failed call is not cached: the corrected retry under the same call id goes through.
        val retried = executor.execute(testCall("c1", "otp_consume", buildJsonObject { put("otp_id", "sms-1") }))
        assertTrue(retried.ok)
        assertEquals("552901", retried.result!!["code"]!!.jsonPrimitive.content)

        // JSON null still reads as absent.
        val nullArg = executor.execute(testCall("o2", "observe", buildJsonObject { put("include_screenshot", JsonNull) }))
        assertTrue(nullArg.ok)
    }

    @Test
    fun observeNeverLeaksACodeCarriedInTheNotificationTitle() = runTest {
        val fake = FakeScreenPort()
        fake.notifications.record(
            NotificationEntry("sms-7", "com.example.sms", "640273", "is your verification code", postedAtMs = System.currentTimeMillis()),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(allowNotificationOtpAutoLogin = true) },
            deviceStateProvider = sampleDeviceState(),
        )
        val obs = executor.execute(testCall("obs-title", "observe"))
        assertTrue(obs.ok)
        assertFalse("observe must never leak the code", obs.result!!.toString().contains("640273"))
        val meta = obs.result!!["otp_meta"]!!.jsonObject
        assertTrue(meta["available"]!!.jsonPrimitive.boolean)
        assertEquals("com.example.sms", meta["sender"]!!.jsonPrimitive.content)
    }

    @Test
    fun aRejectedFillLeavesTheCodeForTheRetry() = runTest {
        val fake = FakeScreenPort()
        fake.notifications.record(
            NotificationEntry("sms-8", "com.android.mms", "ShopApp", "Your login code is 718263", postedAtMs = System.currentTimeMillis()),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(allowNotificationOtpAutoLogin = true) },
            deviceStateProvider = sampleDeviceState(),
        )
        fun fill(callId: String) = testCall(callId, "action", buildJsonObject {
            put("action", "fill_verification_code")
            putJsonObject("params") { put("otp_id", "sms-8") }
        })

        fake.fieldAcceptsText = false
        val rejected = executor.execute(fill("fill-1")).result!!
        assertFalse(rejected["ok"]!!.jsonPrimitive.boolean)
        assertTrue(fake.filledCodes.isEmpty())

        fake.fieldAcceptsText = true
        val retried = executor.execute(fill("fill-2")).result!!
        assertTrue(retried["ok"]!!.jsonPrimitive.boolean)
        assertEquals(listOf("718263"), fake.filledCodes)

        val again = executor.execute(fill("fill-3")).result!!
        assertFalse("the filled code is spent", again["ok"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun textRequiresCurrentOwnerAndSnapshotAndOnlyOneAttempt() = runTest {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor({ fake }, { true }, { SafetyGateConfig() }, sampleDeviceState())
        suspend fun observe() = executor.execute(testCall("observe", "observe", buildJsonObject { put("task_id", "t") }))
        suspend fun write(key: String, task: String = "t", sid: String = "snap-1", ref: String? = null) =
            executor.execute(testCall(key, "action", buildJsonObject {
                put("task_id", task)
                put("snapshot_id", sid)
                put("action", "input_text")
                putJsonObject("params") {
                    if (ref != null) put("ref", ref)
                    put("text", "fixture")
                }
            })).result!!["ok"]!!.jsonPrimitive.boolean

        assertFalse(write("missing"))
        observe()
        assertFalse(write("wrong-owner", task = "other"))
        assertEquals("t", executor.activeTaskId)
        observe()
        assertFalse(write("stale", sid = "old"))
        observe()
        assertFalse(write("empty", sid = ""))
        observe()
        assertFalse(write("blank", ref = " "))
        observe()
        assertTrue(write("once"))
        assertTrue(write("once")) // idempotency replay returns the original result without another write
        assertFalse(write("twice"))
        assertEquals(listOf("fixture"), fake.inputTextCalls)
    }

    @Test
    fun rechecksOwnerDeviceAndGateImmediatelyBeforeWrite() = runTest {
        for (change in listOf("pause", "takeover", "stop", "disconnect", "package", "captcha", "payment", "lock", "disabled")) {
            val fake = FakeScreenPort()
            var state = sampleDeviceState().snapshot()
            val executor = PhoneControlExecutor({ fake }, { true }, { SafetyGateConfig() }, DeviceControlStateProvider { state })
            val _ = executor.execute(testCall("o", "observe", buildJsonObject { put("task_id", "t") }))
            fake.beforeInput = {
                when (change) {
                    "pause" -> { val _ = executor.togglePauseFromPhone() }
                    "takeover" -> { val _ = executor.takeOverFromPhone() }
                    "stop" -> { val _ = executor.stopFromPhone() }
                    "disconnect" -> executor.resetSession()
                    "package" -> fake.currentRisk = fake.currentRisk.copy(currentPackage = "other")
                    "captcha" -> fake.currentRisk = fake.currentRisk.copy(visibleTexts = listOf("slide to verify"))
                    "payment" -> fake.currentRisk = fake.currentRisk.copy(targetLabel = "pay now")
                    "lock" -> state = state.copy(deviceLocked = true)
                    "disabled" -> state = state.copy(masterEnabled = false)
                }
            }
            val result = executor.execute(testCall("a", "action", buildJsonObject {
                put("task_id", "t")
                put("action", "input_text")
                put("snapshot_id", "snap-1")
                putJsonObject("params") { put("text", "fixture") }
            }))
            assertFalse(change, result.result!!["ok"]!!.jsonPrimitive.boolean)
            assertTrue(change, fake.inputTextCalls.isEmpty())
            assertFalse(change, result.result.toString().contains("fixture"))
        }
    }

    @Test
    fun inputTextDoesNotFalseTriggerPaymentGateOnSearchBox() = runTest {
        val fake = FakeScreenPort(
            snapshot = ScreenSnapshot(
                snapshotId = "snap-search",
                displayId = 0,
                width = 1080,
                height = 2400,
                topPackage = "com.example.shop",
                elements = listOf(
                    UiElement(
                        ref = "@e1",
                        role = "input",
                        name = "Search orders",
                        centerX = 540,
                        centerY = 200,
                        bounds = listOf(50, 140, 1030, 260),
                        editable = true,
                    ),
                ),
                visibleTexts = listOf("Search orders"),
                hasPasswordField = false,
                uiHash = 7L,
            ),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(blockRealPayment = true) },
            deviceStateProvider = sampleDeviceState(),
        )
        val _ = executor.execute(testCall("obs-2", "observe", buildJsonObject { put("task_id", "search") }))

        val typed = executor.execute(
            testCall(
                callId = "act-input",
                op = "action",
                args = buildJsonObject {
                    put("action", "input_text")
                    put("task_id", "search")
                    put("snapshot_id", "snap-search")
                    putJsonObject("params") {
                        put("ref", "@e1")
                        put("text", "立即支付教程") // i18n-ignore: test search query containing payment word
                    }
                },
            ),
        )
        assertTrue(typed.ok)
        assertTrue(typed.result!!["ok"]!!.jsonPrimitive.boolean)
        assertFalse(typed.result!!["gated"]!!.jsonPrimitive.boolean)
        assertEquals(listOf("立即支付教程"), fake.inputTextCalls) // i18n-ignore: test assertion
    }

    @Test
    fun launchAppRejectsUriSchemesUnconditionally() = runTest {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(blockRealPayment = false) },
            deviceStateProvider = sampleDeviceState(),
        )
        val res = executor.execute(
            testCall(
                callId = "act-uri",
                op = "action",
                args = buildJsonObject {
                    put("action", "launch_app")
                    putJsonObject("params") {
                        put("app", "example://checkout?id=1")
                    }
                },
            ),
        )
        assertTrue(res.ok)
        assertFalse(res.result!!["ok"]!!.jsonPrimitive.boolean)
        assertTrue(res.result!!["error"]!!.jsonPrimitive.content.contains("URI scheme"))
        assertTrue(fake.launchedApps.isEmpty())
    }

    @Test
    fun observeRedactsOtpWhileFillVerificationCodeAndOtpConsumeAreOneTimeAndIdempotent() = runTest {
        val fake = FakeScreenPort()
        fake.notifications.record(
            NotificationEntry(
                id = "sms-99",
                packageName = "com.android.mms",
                title = "ShopApp",
                text = "Your verification code is 847291",
                postedAtMs = System.currentTimeMillis(),
            ),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig(allowNotificationOtpAutoLogin = true) },
            deviceStateProvider = sampleDeviceState(),
        )

        // observe exposes otp_meta with redacted preview ONLY — never plaintext 847291.
        val obs = executor.execute(testCall("obs-otp", "observe"))
        assertTrue(obs.ok)
        val obsJson = obs.result!!.toString()
        assertFalse("observe must never leak plaintext OTP", obsJson.contains("847291"))
        val otpMeta = obs.result!!["otp_meta"]!!.jsonObject
        assertTrue(otpMeta["available"]!!.jsonPrimitive.boolean)
        assertEquals("sms-99", otpMeta["otp_id"]!!.jsonPrimitive.content)

        // First otp_consume with idempotency_key returns code and consumes it.
        val consume1 = executor.execute(
            testCall(
                callId = "otp-c1",
                op = "otp_consume",
                idempotencyKey = "idem-otp-1",
                args = buildJsonObject { put("otp_id", "sms-99") },
            ),
        )
        assertTrue(consume1.ok)
        assertEquals("847291", consume1.result!!["code"]!!.jsonPrimitive.content)

        // Replay with SAME idempotency_key returns cached response cleanly.
        val replay = executor.execute(
            testCall(
                callId = "otp-c1-retry",
                op = "otp_consume",
                idempotencyKey = "idem-otp-1",
                args = buildJsonObject { put("otp_id", "sms-99") },
            ),
        )
        assertTrue(replay.ok)
        assertEquals("847291", replay.result!!["code"]!!.jsonPrimitive.content)

        // New call with different idempotency_key sees already-consumed OTP -> available=false.
        val consume2 = executor.execute(
            testCall(
                callId = "otp-c2",
                op = "otp_consume",
                idempotencyKey = "idem-otp-2",
                args = buildJsonObject { put("otp_id", "sms-99") },
            ),
        )
        assertTrue(consume2.ok)
        assertFalse(consume2.result!!["available"]!!.jsonPrimitive.boolean)

        // Record a second OTP and fill locally via fill_verification_code without exposing plaintext in response.
        fake.notifications.record(
            NotificationEntry(
                id = "sms-100",
                packageName = "com.android.mms",
                title = "ShopApp",
                text = "Your login code is 319044",
                postedAtMs = System.currentTimeMillis(),
            ),
        )
        val fillRes = executor.execute(
            testCall(
                callId = "act-fill",
                op = "action",
                args = buildJsonObject {
                    put("action", "fill_verification_code")
                    putJsonObject("params") { put("otp_id", "sms-100") }
                },
            ),
        )
        assertTrue(fillRes.ok)
        assertTrue(fillRes.result!!["ok"]!!.jsonPrimitive.boolean)
        assertEquals(listOf("319044"), fake.filledCodes)
        assertFalse("fill_verification_code response must not leak raw code", fillRes.result!!.toString().contains("319044"))
    }

    @Test
    fun observeMasksACodeAlreadyHandedOutWhereItReappearsOnScreen() = runTest {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
            handedOutCodes = fake.notifications::consumedCodes,
        )
        fake.notifications.record(
            NotificationEntry("sms-7", "com.android.mms", "ShopApp", "Your login code is 640512", postedAtMs = System.currentTimeMillis()),
        )
        val fill = executor.execute(
            testCall(
                callId = "fill-7",
                op = "action",
                args = buildJsonObject {
                    put("action", "fill_verification_code")
                    putJsonObject("params") { put("otp_id", "sms-7") }
                },
            ),
        )
        assertTrue(fill.result!!["ok"]!!.jsonPrimitive.boolean)
        assertEquals(listOf("640512"), fake.filledCodes)

        // The field now shows the code; the next observe must not send it back.
        fake.snapshot = sampleSnapshot().copy(
            elements = sampleSnapshot().elements + UiElement(
                ref = "@e2",
                role = "edit",
                name = "640512",
                centerX = 500,
                centerY = 900,
                bounds = listOf(100, 850, 900, 950),
                editable = true,
                placeholder = "Code 640512",
            ),
            visibleTexts = listOf("Cart", "640512", "Enter code"),
        )
        val obs = executor.execute(testCall("obs-7", "observe"))
        assertTrue(obs.ok)
        val body = obs.result!!.toString()
        assertFalse("observe must not echo a code it already handed out", body.contains("640512"))
        assertTrue(body.contains("[otp-redacted]"))
        assertTrue("other text is kept", body.contains("Enter code"))
    }

    /** A fake cover that records what it was asked to hide and returns a recognisable image. */
    private class RecordingRedactor(private val result: ScreenshotPayload? = coveredShot) : ScreenshotRedactor {
        val calls = mutableListOf<List<PixelRect>>()

        override fun cover(shot: ScreenshotPayload, rects: List<PixelRect>, quality: Int): ScreenshotPayload? {
            val _ = calls.add(rects)
            return result
        }
    }

    /** Fills the code from a notification, then shows [screen] (with a screenshot) to the next observe. */
    private suspend fun observeAfterFilling(screen: ScreenSnapshot, redactor: ScreenshotRedactor): JsonObject {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
            handedOutCodes = fake.notifications::consumedCodes,
            screenshotRedactor = redactor,
        )
        fake.notifications.record(
            NotificationEntry("sms-8", "com.android.mms", "ShopApp", "Your login code is 640512", postedAtMs = System.currentTimeMillis()),
        )
        val fill = executor.execute(
            testCall(
                callId = "fill-8",
                op = "action",
                args = buildJsonObject {
                    put("action", "fill_verification_code")
                    putJsonObject("params") { put("otp_id", "sms-8") }
                },
            ),
        )
        assertTrue(fill.result!!["ok"]!!.jsonPrimitive.boolean)
        fake.snapshot = screen
        val obs = executor.execute(testCall("obs-8", "observe", buildJsonObject { put("include_screenshot", true) }))
        assertTrue(obs.ok)
        return obs.result!!
    }

    private fun withCodeField(texts: List<String> = listOf("Cart", "640512")) = sampleSnapshot().copy(
        elements = sampleSnapshot().elements + UiElement(
            ref = "@e2",
            role = "edit",
            name = "640512",
            centerX = 500,
            centerY = 900,
            bounds = listOf(100, 850, 900, 950),
            editable = true,
        ),
        visibleTexts = texts,
        screenshot = capturedShot,
    )

    @Test
    fun observeCoversAHandedOutCodeInTheScreenshot() = runTest {
        val redactor = RecordingRedactor()
        val res = observeAfterFilling(withCodeField(), redactor)
        assertEquals(1, redactor.calls.size)
        assertEquals(listOf(PixelRect(32, 416, 464, 480)), redactor.calls.single())
        assertEquals(coveredShot.dataBase64, res["screenshot"]!!.jsonObject["data_base64"]!!.jsonPrimitive.content)
        assertTrue(res["screenshot_redacted"]!!.jsonPrimitive.boolean)
        assertEquals(JsonNull, res["screenshot_omitted_reason"])
    }

    @Test
    fun observeOmitsTheScreenshotWhenTheCodeCannotBeLocatedOrCovered() = runTest {
        // Shown in text that no element with bounds carries.
        val unplaced = observeAfterFilling(withCodeField(listOf("Cart", "640512", "Code 640512 sent")), RecordingRedactor())
        assertEquals(JsonNull, unplaced["screenshot"])
        assertEquals(OtpScreenshotGuard.OMIT_REASON, unplaced["screenshot_omitted_reason"]!!.jsonPrimitive.content)
        assertFalse(unplaced["screenshot_redacted"]!!.jsonPrimitive.boolean)

        // Located, but the image could not be covered: never sent uncovered.
        val failed = observeAfterFilling(withCodeField(), RecordingRedactor(result = null))
        assertEquals(JsonNull, failed["screenshot"])
        assertEquals(OtpScreenshotGuard.OMIT_REASON, failed["screenshot_omitted_reason"]!!.jsonPrimitive.content)
    }

    @Test
    fun observeReturnsTheScreenshotAsCapturedWhenNoHandedOutCodeIsOnScreen() = runTest {
        val redactor = RecordingRedactor()
        val res = observeAfterFilling(sampleSnapshot().copy(screenshot = capturedShot), redactor)
        assertTrue("nothing to cover", redactor.calls.isEmpty())
        assertEquals(capturedShot.dataBase64, res["screenshot"]!!.jsonObject["data_base64"]!!.jsonPrimitive.content)
        assertFalse(res["screenshot_redacted"]!!.jsonPrimitive.boolean)
        assertEquals(JsonNull, res["screenshot_omitted_reason"])
    }

    @Test
    fun idempotencyDeduplicatesActionRetries() = runTest {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
        )
        val _ = executor.execute(testCall("obs-i", "observe"))

        val call1 = testCall(
            callId = "a1",
            op = "action",
            idempotencyKey = "tap-e1-once",
            args = buildJsonObject {
                put("action", "tap")
                putJsonObject("params") {
                    put("ref", "@e1")
                    put("snapshot_id", "snap-1")
                }
            },
        )
        val call2 = call1.copy(callId = "a2")

        val r1 = executor.execute(call1)
        val r2 = executor.execute(call2)
        assertTrue(r1.ok && r2.ok)
        assertEquals(1, fake.tapRefCount)
        assertNotNull(r2.result)
        assertEquals(r1.result!!["detail"], r2.result!!["detail"])
    }

    @Test
    fun sessionTracksTheTaskAndEndsItOnATerminalStatus() = runTest {
        val fake = FakeScreenPort()
        val lifecycle = mutableListOf<Pair<Boolean, Boolean>>()
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
            onSessionLifecycle = { active, terminal -> val _ = lifecycle.add(active to terminal) },
        )
        val start = executor.execute(
            testCall(
                callId = "sess-1",
                op = "session",
                args = buildJsonObject {
                    put("task_id", "task-42")
                    put("status", "running")
                    put("step", 7)
                },
            ),
        )
        assertTrue(start.ok)
        assertEquals("task-42", start.result!!["task_id"]!!.jsonPrimitive.content)
        assertEquals("task-42", executor.activeTaskId)
        assertEquals(true to false, lifecycle.last())
        val state = executor.execute(testCall("ds-1", "device_state"))
        assertEquals("task-42", state.result!!["active_task_id"]!!.jsonPrimitive.content)
        assertEquals("ready", state.result!!["status"]!!.jsonPrimitive.content)

        val _ = executor.execute(testCall("obs-s", "observe", buildJsonObject { put("task_id", "task-42") }))
        val done = executor.execute(
            testCall(
                callId = "sess-2",
                op = "session",
                args = buildJsonObject {
                    put("task_id", "task-42")
                    put("status", "done")
                },
            ),
        )
        assertTrue(done.ok)
        assertFalse(executor.hasActiveSession)
        assertNull(executor.controlState.value.taskId)
        assertEquals(false to true, lifecycle.last())
        assertEquals(1, fake.cachesCleared)

        val missingTask = executor.execute(testCall("sess-3", "session", buildJsonObject { put("status", "running") }))
        assertFalse(missingTask.ok)
        assertEquals("invalid_params", missingTask.error?.code)
    }

    @Test
    fun accessibilityOfflineAndUnknownOpsAreErrors() = runTest {
        val offline = DeviceControlStateProvider {
            sampleDeviceState().snapshot().copy(helperAvailable = false)
        }
        val executor = PhoneControlExecutor(
            screenFactory = { FakeScreenPort() },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = offline,
        )
        val observe = executor.execute(testCall("o", "observe"))
        assertEquals("accessibility_offline", observe.error?.code)
        val unknown = executor.execute(testCall("u", "reboot"))
        assertEquals("invalid_params", unknown.error?.code)
        val state = executor.execute(testCall("d", "device_state"))
        assertTrue(state.ok)
        assertEquals("accessibility_disabled", state.result!!["status"]!!.jsonPrimitive.content)
    }

    @Test
    fun observeReportsAPassiveGateOnABiometricScreen() = runTest {
        val fake = FakeScreenPort(
            snapshot = sampleSnapshot().copy(visibleTexts = listOf("Verify your fingerprint")),
        )
        val executor = PhoneControlExecutor(
            screenFactory = { fake },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = sampleDeviceState(),
        )
        val obs = executor.execute(testCall("obs-b", "observe"))
        val gate = obs.result!!["screen_gate"]!!.jsonObject
        assertEquals("biometric_or_captcha", gate["waiting_for"]!!.jsonPrimitive.content)
        assertFalse(obs.result!!["using_virtual_display"]!!.jsonPrimitive.boolean)
    }

    @Test
    fun pasteRequiresFreshTaskSnapshotAndValidProof() = runTest {
        val fake = FakeScreenPort()
        val executor = PhoneControlExecutor({ fake }, { true }, { SafetyGateConfig() }, sampleDeviceState())
        val proof = "a".repeat(64)
        suspend fun observe() = executor.execute(testCall("observe", "observe", buildJsonObject { put("task_id", "t") }))
        suspend fun paste(key: String, sid: String = "snap-1", hash: String? = proof) =
            executor.execute(testCall(key, "action", buildJsonObject {
                put("task_id", "t")
                put("snapshot_id", sid)
                put("action", "paste")
                putJsonObject("params") {
                    if (hash != null) put("expected_sha256", hash)
                }
            })).result!!["ok"]!!.jsonPrimitive.boolean

        assertFalse(paste("missing"))
        observe()
        assertFalse(paste("bad-hash", hash = "zzz"))
        assertFalse(paste("stale", sid = "old"))
        observe()
        assertTrue(paste("ok"))
        assertEquals(1, fake.pasteCalls.size)
        assertEquals(Triple(proof, null, null), fake.pasteCalls.single())
        observe()
        // A text argument must never be accepted on paste.
        val withText = executor.execute(testCall("text-arg", "action", buildJsonObject {
            put("task_id", "t"); put("snapshot_id", "snap-1"); put("action", "paste")
            putJsonObject("params") { put("expected_sha256", proof); put("text", "injected") }
        })).result!!
        assertFalse(withText["ok"]!!.jsonPrimitive.boolean)
        assertEquals(1, fake.pasteCalls.size)
    }

    @Test
    fun pasteForwardsNonceAndFailureWithoutRetrying() = runTest {
        val fake = FakeScreenPort()
        fake.pasteOutcome = ActionOutcome.Failed("clipboard_hash_mismatch")
        val executor = PhoneControlExecutor({ fake }, { true }, { SafetyGateConfig() }, sampleDeviceState())
        executor.execute(testCall("observe", "observe", buildJsonObject { put("task_id", "t") }))
        val res = executor.execute(testCall("p", "action", buildJsonObject {
            put("task_id", "t"); put("snapshot_id", "snap-1"); put("action", "paste")
            putJsonObject("params") {
                put("expected_sha256", "b".repeat(64))
                put("clip_nonce", "nonce-123")
                put("ref", "@e1")
            }
        })).result!!
        assertFalse(res["ok"]!!.jsonPrimitive.boolean)
        val call = fake.pasteCalls.single()
        assertEquals("b".repeat(64), call.first)
        assertEquals("nonce-123", call.second)
        assertEquals("@e1", call.third)
    }

    private companion object {
        fun testCall(
            callId: String,
            op: String,
            args: JsonObject = JsonObject(emptyMap()),
            idempotencyKey: String = "",
            deadlineMs: Long = 30_000L,
        ): PhoneControlCall = PhoneControlCall(
            callId = callId,
            idempotencyKey = idempotencyKey,
            op = op,
            deadlineMs = deadlineMs,
            args = args,
        )
        /** A 1080x2400 screen sent at half size. */
        val capturedShot = ScreenshotPayload("image/jpeg", 540, 1200, 2.0, 2.0, 4, "Y2FwdHVyZWQ=")
        val coveredShot = ScreenshotPayload("image/jpeg", 540, 1200, 2.0, 2.0, 4, "Y292ZXJlZA==")

        fun sampleSnapshot() = ScreenSnapshot(
            snapshotId = "snap-1",
            displayId = 0,
            width = 1080,
            height = 2400,
            topPackage = "com.example.shop",
            elements = listOf(
                UiElement(
                    ref = "@e1",
                    role = "button",
                    name = "Cart",
                    centerX = 200,
                    centerY = 300,
                    bounds = listOf(100, 250, 300, 350),
                    clickable = true,
                ),
            ),
            visibleTexts = listOf("Cart"),
            hasPasswordField = false,
            uiHash = 1234L,
        )
    }
}
