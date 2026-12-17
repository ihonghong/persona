package persona.platform.phonetools.control

import android.accessibilityservice.AccessibilityService
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.SystemClock
import android.view.Display
import android.view.KeyEvent
import android.view.accessibility.AccessibilityNodeInfo
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.isActive
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import persona.platform.phonetools.control.shell.IPhoneControlShell
import persona.platform.phonetools.control.shell.PhoneControlShellService
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import kotlin.math.roundToInt

/**
 * [ScreenPort] driven through [PhoneControlAccessibilityService] on the default display, with
 * optional lazy delegation to an isolated background [PhoneControlVirtualDisplay] when a
 * privileged uid-2000 [IPhoneControlShell] is active and ready.
 *
 * When no privileged shell is available or virtual-display creation/launch fails, all operations
 * fall back automatically and cleanly to the foreground accessibility flow on [Display.DEFAULT_DISPLAY].
 */
internal class AndroidScreenController(
    private val context: Context,
    private val notifications: NotificationBuffer,
    private val serviceProvider: () -> PhoneControlAccessibilityService? = { PhoneControlAccessibilityService.instance.value },
    private val virtualDisplay: PhoneControlVirtualDisplay? = null,
    private val shellProvider: () -> IPhoneControlShell? = { null },
    private val actionSettleMs: Long = ACTION_SETTLE_MS,
    private val launchSettleMs: Long = LAUNCH_SETTLE_MS,
    private val emptyTreeRetryDelayMs: Long = EMPTY_TREE_RETRY_DELAY_MS,
    private val virtualFrameRetryDelayMs: Long = VIRTUAL_FRAME_RETRY_DELAY_MS,
    private val pasteKeySettleMs: Long = PASTE_KEY_SETTLE_MS,
    private val pasteReadbackRetryMs: Long = PASTE_READBACK_RETRY_MS,
) : ScreenPort {

    private val nodeCache = ConcurrentHashMap<String, List<CollectedNode>>()

    @Volatile
    private var textTarget: TextObservation? = null

    @Volatile
    private var activeDisplayId: Int = Display.DEFAULT_DISPLAY

    private fun requireA11y(): PhoneControlAccessibilityService =
        serviceProvider() ?: throw PhoneControlException("accessibility_offline", "Accessibility service is not connected")

    override fun isUsingVirtualDisplay(): Boolean = isOnVirtualDisplay()

    private fun isOnVirtualDisplay(): Boolean {
        val vdId = virtualDisplay?.displayId?.value ?: return false
        return activeDisplayId == vdId && vdId > Display.DEFAULT_DISPLAY
    }

    override suspend fun captureSnapshot(
        includeScreenshot: Boolean,
        screenshotMaxEdge: Int,
        screenshotQuality: Int,
    ): ScreenSnapshot = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        textTarget = null
        val observedAt = SystemClock.elapsedRealtime()
        val editor = a11y.activeEditor()
        var targetDisplay: Int
        var usingVirtual: Boolean
        var width: Int
        var height: Int
        var collected: CollectedScreen
        var topPkg: String?
        var attempt = 0
        var windowId: Int?
        var imeBounds: List<List<Int>>
        while (true) {
            val vd = virtualDisplay
            val vdId = vd?.displayId?.value
            if (vd != null && vdId != null && (!vd.canUseVirtualDisplay() || shellProvider() == null)) {
                vd.release()
                activeDisplayId = Display.DEFAULT_DISPLAY
            }
            val liveVdId = vd?.displayId?.value
            val vdTopPkg = if (liveVdId != null) vd.topTaskPackage() else null
            usingVirtual = liveVdId != null && liveVdId > Display.DEFAULT_DISPLAY &&
                (vdTopPkg != null || activeDisplayId == liveVdId)
            targetDisplay = if (usingVirtual && liveVdId != null) liveVdId else Display.DEFAULT_DISPLAY
            activeDisplayId = targetDisplay
            width = if (usingVirtual && vd != null) vd.currentWidth else context.resources.displayMetrics.widthPixels
            height = if (usingVirtual && vd != null) vd.currentHeight else context.resources.displayMetrics.heightPixels

            val windows = a11y.windowsOnDisplay(targetDisplay)
            imeBounds = ScreenTreeCollector.imeBounds(windows)
            collected = ScreenTreeCollector.collect(
                windows = windows,
                width = width,
                height = height,
                ownPackage = context.packageName,
                imeVisible = imeBounds.isNotEmpty(),
            )
            // On the foreground display, some launchers/system screens expose no interactive window list;
            // fall back to active root only on DEFAULT_DISPLAY so virtual mode never leaks the user's screen.
            if (!usingVirtual && collected.nodes.isEmpty()) {
                val activeRoot = runCatching { a11y.rootInActiveWindow }.getOrNull()
                if (activeRoot != null) {
                    val fromRoot = ScreenTreeCollector.collectFromRootNode(activeRoot, width, height, collected.imeVisible)
                    if (fromRoot.nodes.isNotEmpty() || fromRoot.topPackage != null) {
                        collected = fromRoot
                    }
                }
            }
            topPkg = if (usingVirtual) {
                collected.topPackage ?: vdTopPkg
            } else {
                collected.topPackage
                    ?: runCatching { a11y.rootInActiveWindow?.packageName?.toString() }.getOrNull()
            }
            windowId = topPkg?.let { windows.textWindow(it) }
            // A screen in transition can briefly report nothing: retry a couple of times before answering empty.
            if (collected.nodes.isNotEmpty() || !topPkg.isNullOrBlank() || attempt >= EMPTY_TREE_RETRY_COUNT) break
            attempt++
            delay(emptyTreeRetryDelayMs)
        }

        val snapshotId = "snap_${UUID.randomUUID().toString().take(8)}"
        if (!topPkg.isNullOrBlank() && topPkg != context.packageName && windowId != null) {
            val searchEditor = if (!usingVirtual) editor?.takeIf { collected.safeForSearch() } else null
            textTarget = TextObservation(snapshotId, topPkg, windowId, collected.uiHash, searchEditor, observedAt)
        }
        nodeCache.clear()
        val _ = nodeCache.put(snapshotId, collected.nodes)

        val capture = if (includeScreenshot) {
            captureVisual(a11y, targetDisplay, usingVirtual, screenshotMaxEdge, screenshotQuality)
        } else {
            ScreenshotCaptureResult()
        }

        ScreenSnapshot(
            snapshotId = snapshotId,
            displayId = targetDisplay,
            width = width,
            height = height,
            topPackage = topPkg,
            elements = collected.nodes.map { it.element },
            visibleTexts = collected.visibleTexts,
            hasPasswordField = collected.hasPasswordField,
            uiHash = collected.uiHash,
            imeVisible = collected.imeVisible,
            imeBounds = imeBounds,
            windowDiagnostics = collected.diagnostics,
            screenshot = capture.payload,
            screenshotOmittedReason = capture.omittedReason,
            usingVirtualDisplay = usingVirtual,
        )
    }

    private suspend fun captureVisual(
        a11y: PhoneControlAccessibilityService,
        displayId: Int,
        usingVirtual: Boolean,
        maxEdge: Int,
        quality: Int,
    ): ScreenshotCaptureResult {
        val vd = virtualDisplay
        if (usingVirtual && vd != null) {
            vd.latestFrameJpeg(maxEdge = maxEdge, quality = quality)?.let { return it }
            // The first frame of a freshly created virtual display may arrive shortly after launch;
            // never fall back to capturing the user's foreground screen.
            if (virtualFrameRetryDelayMs > 0L) delay(virtualFrameRetryDelayMs)
            vd.latestFrameJpeg(maxEdge = maxEdge, quality = quality)?.let { return it }
            return ScreenshotCaptureResult(omittedReason = "virtual_frame_pending")
        }
        return a11y.captureScreenshotJpeg(displayId, maxEdge, quality)
    }

    override suspend fun tapRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        val targetDisplay = activeDisplayId
        if (!a11y.tapOutsideIme(targetDisplay, entry.element.centerX, entry.element.centerY)) {
            return@withContext ActionOutcome.Failed("Keyboard may cover this target; re-observe")
        }
        val route = tapRoute(entry, ancestorChain(entry.node))
        if (route is TapRoute.Click && route.node.performAction(AccessibilityNodeInfo.ACTION_CLICK)) {
            delay(actionSettleMs)
            return@withContext ActionOutcome.Ok("Clicked $ref (${entry.element.name.take(24)})")
        }
        val x = entry.element.centerX
        val y = entry.element.centerY
        val ok = dispatchTap(a11y, x, y)
        delay(actionSettleMs)
        if (ok) ActionOutcome.Ok("Tapped $ref at ($x,$y)") else ActionOutcome.Failed("Failed to tap $ref")
    }

    override suspend fun tapXY(x: Int, y: Int): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = dispatchTap(requireA11y(), x, y)
        delay(actionSettleMs)
        if (ok) ActionOutcome.Ok("Tapped ($x,$y)") else ActionOutcome.Failed("Gesture cancelled")
    }

    override suspend fun doubleTapRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        val x = entry.element.centerX
        val y = entry.element.centerY
        val ok = if (isOnVirtualDisplay()) {
            val sh = shellProvider()
            val vdId = activeDisplayId
            sh != null && runCatching { sh.injectTap(vdId, x, y) }.getOrDefault(false) && run {
                delay(DOUBLE_TAP_INTERVAL_MS)
                runCatching { sh.injectTap(vdId, x, y) }.getOrDefault(false)
            }
        } else {
            a11y.doubleTap(Display.DEFAULT_DISPLAY, x.toFloat(), y.toFloat())
        }
        delay(actionSettleMs)
        if (ok) ActionOutcome.Ok("Double tapped $ref") else ActionOutcome.Failed("Double tap cancelled")
    }

    override suspend fun longPressRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        val x = entry.element.centerX
        val y = entry.element.centerY
        val ok = if (isOnVirtualDisplay()) {
            val sh = shellProvider()
            val vdId = activeDisplayId
            sh != null && runCatching {
                sh.injectStroke(vdId, intArrayOf(x, x), intArrayOf(y, y), longArrayOf(0L, LONG_PRESS_DURATION_MS))
            }.getOrDefault(false)
        } else {
            a11y.longPress(Display.DEFAULT_DISPLAY, x.toFloat(), y.toFloat())
        }
        delay(LONG_PRESS_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Long pressed $ref") else ActionOutcome.Failed("Long press cancelled")
    }

    override suspend fun swipe(x1: Int, y1: Int, x2: Int, y2: Int, durationMs: Long): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = dispatchSwipe(requireA11y(), x1, y1, x2, y2, durationMs)
        delay(SCROLL_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Swiped ($x1,$y1)->($x2,$y2)") else ActionOutcome.Failed("Swipe cancelled")
    }

    override suspend fun scroll(ref: String?, snapshotId: String?, down: Boolean): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = if (ref != null && snapshotId != null) resolveNode(ref, snapshotId) else null
        val scrollable = entry?.node?.let { findScrollableAncestor(it) }
        if (scrollable != null) {
            val action = if (down) AccessibilityNodeInfo.ACTION_SCROLL_FORWARD else AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD
            if (scrollable.performAction(action)) {
                delay(SCROLL_SETTLE_MS)
                return@withContext ActionOutcome.Ok("Scrolled ${if (down) "down" else "up"}")
            }
        }
        val vd = virtualDisplay
        val useVirtualSize = isOnVirtualDisplay() && vd != null
        val w = if (useVirtualSize) vd.currentWidth else context.resources.displayMetrics.widthPixels
        val h = if (useVirtualSize) vd.currentHeight else context.resources.displayMetrics.heightPixels
        val upper = (h * 0.28f).roundToInt()
        val lower = (h * 0.72f).roundToInt()
        val (y1, y2) = if (down) lower to upper else upper to lower
        val ok = dispatchSwipe(a11y, w / 2, y1, w / 2, y2, 360L)
        delay(SCROLL_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Swiped to scroll ${if (down) "down" else "up"}") else ActionOutcome.Failed("Scroll failed")
    }

    override suspend fun inputText(
        ref: String?,
        snapshotId: String?,
        text: String,
        clearFirst: Boolean,
        authorize: (ActionRiskContext) -> Boolean,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        val failed = ActionOutcome.Failed("Text target unavailable or changed; hand to user")
        val target = textTarget?.takeIf { it.snapshotId == snapshotId } ?: return@withContext failed
        val nodes = nodeCache[snapshotId] ?: return@withContext failed
        val a11y = requireA11y()
        val targetDisplay = activeDisplayId
        val onVirtual = isOnVirtualDisplay()
        val vd = virtualDisplay
        val actionContext = coroutineContext
        fun allowed(risk: ActionRiskContext) = actionContext.isActive && textTarget === target &&
            target.fresh(SystemClock.elapsedRealtime()) &&
            serviceProvider() === a11y && PhoneControlGateState.isMasterEnabled() && authorize(risk)
        fun freshScreen(): CollectedScreen? {
            val windows = a11y.windowsOnDisplay(targetDisplay)
            if (windows.textWindow(target.owner) != target.windowId) return null
            val w = if (onVirtual && vd != null) vd.currentWidth else context.resources.displayMetrics.widthPixels
            val h = if (onVirtual && vd != null) vd.currentHeight else context.resources.displayMetrics.heightPixels
            return ScreenTreeCollector.collect(windows, w, h, context.packageName)
                .takeIf { it.topPackage == target.owner && it.uiHash == target.uiHash }
        }
        try {
            val node = if (ref != null) {
                editableTarget(nodes, ref, { it.acceptsDirectText() }, ::findEditableDescendant)
                    ?: return@withContext failed
            } else {
                nodes.singleOrNull { it.element.editable && it.element.focused }?.node
            }
            val outcome = if (node != null) {
                val screen = freshScreen() ?: return@withContext failed
                val wasFocused = node.isFocused
                if (!node.refresh() || wasFocused != node.isFocused ||
                    (!wasFocused && screen.nodes.any { it.element.focused && it.element.editable })
                ) return@withContext failed
                fun valid(): Boolean {
                    if (!node.refresh() || node.windowId != target.windowId || node.packageName?.toString() != target.owner ||
                        !node.isEnabled || !node.isVisibleToUser || !node.acceptsDirectText() || node.isSensitiveField() ||
                        !safeTextTarget(node.inputType, node.targetLabel()) ||
                        a11y.windowsOnDisplay(targetDisplay).textWindow(target.owner) != target.windowId
                    ) return false
                    return allowed(ActionRiskContext("input_text", node.targetLabel(), node.viewIdResourceName.orEmpty(),
                        target.owner, screen.visibleTexts, screen.hasPasswordField))
                }
                // ACTION_SET_TEXT already replaces the entire value. Do not clear separately:
                // a failed second action would leave the original field empty.
                if (!valid() || wasFocused != node.isFocused) return@withContext failed
                val setOk = a11y.setNodeText(node, text, clearFirst = false) { valid() && node.isFocused }
                if (!setOk) {
                    val shell = if (onVirtual) shellProvider() else null
                    val injected = shell != null &&
                        node.text.isNullOrEmpty() &&
                        PhoneControlShellService.isValidInjectText(text) &&
                        valid() &&
                        node.isFocused &&
                        runCatching { shell.injectText(targetDisplay, text) }.getOrDefault(false)
                    if (!injected) return@withContext failed
                }
                ActionOutcome.Ok("Entered text")
            } else {
                if (onVirtual || Build.VERSION.SDK_INT < 33 || ref != null || nodes.any { it.element.editable } ||
                    !a11y.commitSearch(target, text, ::allowed, ::freshScreen)
                ) return@withContext failed
                ActionOutcome.Ok("Text entry verified")
            }
            delay(TEXT_SETTLE_MS)
            outcome
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: RuntimeException) {
            failed
        } finally {
            if (textTarget === target) textTarget = null
        }
    }

    override suspend fun pasteVerified(
        ref: String?,
        snapshotId: String?,
        expectedSha256: String,
        expectedNonce: String?,
        authorize: (ActionRiskContext) -> Boolean,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        val failed = ActionOutcome.Failed("Verified paste unavailable; hand to user")
        if (!SafePaste.validHash(expectedSha256)) return@withContext ActionOutcome.Failed("invalid_params")
        val a11y = requireA11y()
        // Hard provenance gate: the write ledger must contain this exact
        // digest/nonce from a Persona clipboard write in this process.
        if (!ClipboardProvenanceLedger.shared.verify(expectedSha256, expectedNonce)) {
            return@withContext ActionOutcome.Failed("clipboard_not_written_by_persona")
        }
        // Best-effort live-clip check. Android 10+ may deny clipboard reads while
        // the app is backgrounded/virtual-display; in that case the post-paste
        // field readback below is the authoritative integrity check. A readable
        // clip that already mismatches fails immediately.
        val liveHash = withContext(Dispatchers.Main.immediate) {
            SafePaste.currentClipSha256(context)
        }
        if (liveHash != null && !liveHash.equals(expectedSha256.trim().lowercase(), ignoreCase = true)) {
            return@withContext ActionOutcome.Failed("clipboard_hash_mismatch")
        }
        val entry = ref?.takeIf { it.isNotBlank() && snapshotId != null }
            ?.let { resolveNode(it, snapshotId!!) }
        val expectedOwner = entry?.node?.packageName?.toString()
            ?: snapshotId?.let { sid ->
                nodeCache[sid]?.firstNotNullOfOrNull { it.node.packageName?.toString() }
            }

        // 1) Accessibility-node route first: named/placeholder node with
        // ACTION_PASTE or an editable descendant, then the long-press system
        // Paste menu. Most fields resolve here.
        val root = entry?.node ?: resolveEditableNode(null, snapshotId)
        val target = SafePaste.pasteTargetNode(root, ::findEditableDescendant)
        if (target != null) {
            val nodeOutcome = pasteViaAccessibilityNode(target, expectedSha256, authorize, failed)
            if (nodeOutcome != null) return@withContext nodeOutcome
        }

        // 2) Self-drawn editor with no paste-capable node (or whose node actions
        // were rejected): with the uid-2000 privileged shell attached, inject
        // KEYCODE_PASTE on the foreground display. This reaches editors such as
        // Xianyu's new description box whose tree exposes no editable node or
        // ACTION_PASTE. The clip is ledger-verified; the result is proven by
        // whole-field hash readback.
        val shell = shellProvider()
        if (shell != null) {
            pasteViaPrivilegedKey(a11y, shell, expectedOwner, expectedSha256, authorize)
                ?.let { return@withContext it }
        }

        // 3) The InputConnection commitText fallback lands with the #32265 IME
        // work; until that stack is merged, a shell-less self-drawn editor fails
        // closed and is handed to the user.
        ActionOutcome.Failed("No paste-capable focused field found")
    }

    /**
     * KEYCODE_PASTE route through the privileged shell. Returns null when the
     * route cannot be attempted at all (virtual display / no resolvable owner /
     * shell rejected the call), so the caller can try another route; a non-null
     * outcome is authoritative (Ok or a closed failure that must not be retried).
     */
    private suspend fun pasteViaPrivilegedKey(
        a11y: PhoneControlAccessibilityService,
        shell: IPhoneControlShell,
        expectedOwner: String?,
        expectedSha256: String,
        authorize: (ActionRiskContext) -> Boolean,
    ): ActionOutcome? {
        if (isOnVirtualDisplay()) return null // foreground key route only
        val editor = if (Build.VERSION.SDK_INT >= 33) a11y.activeEditor() else null
        val fresh = collectForegroundScreen(a11y)
        val owner = editor?.packageName?.takeIf { it.isNotBlank() } ?: fresh?.topPackage
        if (owner.isNullOrBlank()) return null
        // A named ref anchors the target package; never send the key when the
        // live IME/foreground owner moved to a different app.
        if (expectedOwner != null && !expectedOwner.equals(owner, ignoreCase = true)) {
            return ActionOutcome.Failed("paste target owner changed before key injection")
        }
        if (fresh?.hasPasswordField == true) {
            return ActionOutcome.Failed("Paste target is a sensitive password/OTP field")
        }
        val label = listOfNotNull(editor?.hintText, editor?.label, editor?.fieldName).joinToString(" ")
        if (editor != null && editorInfoIsSensitive(editor.inputType, label)) {
            return ActionOutcome.Failed("Paste target is a sensitive non-safe editor")
        }
        val risk = ActionRiskContext(
            "paste", label.ifBlank { "focused field" }, editor?.fieldName.orEmpty(),
            owner, fresh?.visibleTexts.orEmpty(), fresh?.hasPasswordField ?: false,
        )
        if (!authorize(risk)) return ActionOutcome.Failed("paste refused by safety gate")
        val injected = runCatching {
            shell.injectKey(Display.DEFAULT_DISPLAY, KeyEvent.KEYCODE_PASTE)
        }.getOrDefault(false)
        if (!injected) return null // shell rejected/unsupported this display/key -> no further route
        delay(pasteKeySettleMs)
        // Integrity proof via the live IME whole-field slice when available.
        repeat(PASTE_READBACK_ATTEMPTS) { attempt ->
            val verdict = if (Build.VERSION.SDK_INT >= 33) {
                runCatching { a11y.focusedTextHashVerdict(expectedSha256) }.getOrNull()
            } else null
            if (verdict != null) {
                return if (verdict) ActionOutcome.Ok("Pasted verified text via privileged key")
                else ActionOutcome.Failed("paste_readback_hash_mismatch")
            }
            val treeHash = focusedTreeTextHash(a11y, expectedOwner, expectedSha256)
            if (treeHash != null) {
                return if (treeHash) ActionOutcome.Ok("Pasted verified text via privileged key")
                else ActionOutcome.Failed("paste_readback_hash_mismatch")
            }
            if (attempt < PASTE_READBACK_ATTEMPTS - 1) delay(pasteReadbackRetryMs)
        }
        return ActionOutcome.Failed("paste_readback_unavailable")
    }

    /** Hash-only readback of the focused/named field text from a fresh accessibility tree. */
    private suspend fun focusedTreeTextHash(
        a11y: PhoneControlAccessibilityService,
        expectedOwner: String?,
        expectedSha256: String,
    ): Boolean? {
        val fresh = collectForegroundScreen(a11y) ?: return null
        val candidate = fresh.nodes.firstOrNull {
            it.element.focused && it.element.editable
        }?.node ?: fresh.nodes.firstOrNull { it.node.isFocused && it.node.text != null }?.node
        ?: return null
        if (expectedOwner != null && candidate.packageName?.toString()?.equals(expectedOwner, true) != true) return null
        val text = runCatching { candidate.text?.toString() }.getOrNull() ?: return null
        val actual = ClipboardProvenanceLedger.sha256Hex(text.toByteArray(Charsets.UTF_8))
        return actual.equals(expectedSha256.trim().lowercase(), ignoreCase = true)
    }

    private fun collectForegroundScreen(a11y: PhoneControlAccessibilityService): CollectedScreen? = runCatching {
        val windows = a11y.windowsOnDisplay(Display.DEFAULT_DISPLAY)
        val width = context.resources.displayMetrics.widthPixels
        val height = context.resources.displayMetrics.heightPixels
        ScreenTreeCollector.collect(
            windows = windows,
            width = width,
            height = height,
            ownPackage = context.packageName,
        )
    }.getOrNull()

    private suspend fun pasteViaAccessibilityNode(
        target: AccessibilityNodeInfo,
        expectedSha256: String,
        authorize: (ActionRiskContext) -> Boolean,
        failed: ActionOutcome,
    ): ActionOutcome? {
        if (!target.isEnabled || !target.isVisibleToUser || target.isSensitiveField()) {
            return ActionOutcome.Failed("Paste target is not a safe non-sensitive field")
        }
        val label = target.targetLabel()
        val risk = ActionRiskContext(
            "paste", label, target.viewIdResourceName.orEmpty(),
            target.packageName?.toString().orEmpty(), emptyList(),
        )
        if (!authorize(risk)) return ActionOutcome.Failed("paste refused by safety gate")
        return try {
            // The outer catch turns a focus failure into the closed failure outcome.
            if (!target.isFocused) {
                target.performAction(AccessibilityNodeInfo.ACTION_FOCUS)
            }
            val pasted = if (SafePaste.supportsPaste(target)) {
                target.performAction(AccessibilityNodeInfo.ACTION_PASTE)
            } else {
                pasteViaSystemMenu(requireA11y(), target)
            }
            if (!pasted) {
                // Capability failure rather than a safety verdict: let the caller try the
                // privileged shell route.
                return null
            }
            delay(TEXT_SETTLE_MS)
            // End-to-end integrity check: the text now in the field must hash to
            // the proof. A mismatch means the clip changed or the wrong field got
            // the paste; report failure without repeating.
            val readback = runCatching {
                target.refresh()
                target.text?.toString()
            }.getOrNull()
            if (readback != null) {
                val actual = ClipboardProvenanceLedger.sha256Hex(readback.toByteArray(Charsets.UTF_8))
                if (!actual.equals(expectedSha256.trim().lowercase(), ignoreCase = true)) {
                    return ActionOutcome.Failed("paste_readback_hash_mismatch")
                }
            }
            ActionOutcome.Ok("Pasted verified text")
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: RuntimeException) {
            failed
        }
    }

    /**
     * Fallback for custom fields without ACTION_PASTE: long-press the field and
     * activate the system Paste menu node. Only the system menu item is used;
     * IME clipboard candidates/keys are never tapped.
     */
    private suspend fun pasteViaSystemMenu(a11y: PhoneControlAccessibilityService, target: AccessibilityNodeInfo): Boolean {
        val ok = runCatching { target.performAction(AccessibilityNodeInfo.ACTION_LONG_CLICK) }.getOrDefault(false)
        if (!ok) return false
        delay(LONG_PRESS_SETTLE_MS)
        val menuNode = collectWindowNodes(a11y)
            .firstOrNull { SafePaste.isPasteMenuNode(it) }
            ?: return false
        val clicked = runCatching { menuNode.performAction(AccessibilityNodeInfo.ACTION_CLICK) }.getOrDefault(false)
        if (clicked) delay(TEXT_SETTLE_MS)
        return clicked
    }

    private fun collectWindowNodes(a11y: PhoneControlAccessibilityService): List<AccessibilityNodeInfo> {
        val roots = mutableListOf<AccessibilityNodeInfo>()
        runCatching { a11y.rootInActiveWindow }?.getOrNull()?.let { roots.add(it) }
        runCatching { a11y.windowsOnDisplay(activeDisplayId) }.getOrNull()
            ?.forEach { w -> runCatching { w.root }.getOrNull()?.let { roots.add(it) } }
        val out = mutableListOf<AccessibilityNodeInfo>()
        val queue = ArrayDeque(roots)
        var visited = 0
        while (queue.isNotEmpty() && visited++ < 400) {
            val node = queue.removeFirst()
            out.add(node)
            for (i in 0 until node.childCount) {
                node.getChild(i)?.let { queue.add(it) }
            }
        }
        return out
    }

    override suspend fun fillVerificationCode(
        ref: String?,
        snapshotId: String?,
        otpId: String?,
        appHint: String?,
        sinceMs: Long,
        clearFirst: Boolean,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val node = resolveEditableNode(ref, snapshotId)
            ?: return@withContext ActionOutcome.Failed("No editable field found for verification code")
        fillOtpThenConsume(notifications, otpId = otpId, appHint = appHint, sinceMs = sinceMs) { code ->
            val ok = a11y.setNodeText(node, code, clearFirst)
            delay(TEXT_SETTLE_MS)
            ok
        }
    }

    override suspend fun pressBack(): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = if (isOnVirtualDisplay()) {
            val sh = shellProvider()
            sh != null && runCatching { sh.injectKey(activeDisplayId, KeyEvent.KEYCODE_BACK) }.getOrDefault(false)
        } else {
            requireA11y().performControlGlobalAction(AccessibilityService.GLOBAL_ACTION_BACK)
        }
        delay(actionSettleMs)
        if (ok) ActionOutcome.Ok("Pressed Back") else ActionOutcome.Failed("Back action failed")
    }

    override suspend fun pressHome(): ActionOutcome =
        guardedGlobalAction(AccessibilityService.GLOBAL_ACTION_HOME, "main Home screen", "Pressed Home", "Home action failed")

    override suspend fun pressRecents(): ActionOutcome =
        guardedGlobalAction(AccessibilityService.GLOBAL_ACTION_RECENTS, "main Recents", "Opened Recents", "Recents action failed")

    private suspend fun guardedGlobalAction(
        action: Int,
        surfaceName: String,
        done: String,
        failed: String,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        if (isOnVirtualDisplay()) {
            return@withContext ActionOutcome.Ok(
                "Background virtual display mode keeps $surfaceName untouched; call launch_app directly to open an app.",
                uiChanged = false,
            )
        }
        val ok = requireA11y().performControlGlobalAction(action)
        delay(actionSettleMs)
        if (ok) ActionOutcome.Ok(done) else ActionOutcome.Failed(failed)
    }

    override suspend fun launchApp(packageOrName: String): ActionOutcome = withContext(Dispatchers.IO) {
        val query = packageOrName.trim()
        if (query.isEmpty()) {
            return@withContext ActionOutcome.Failed("launch_app requires params.app")
        }
        if (query.contains("://")) {
            return@withContext ActionOutcome.Failed("URI scheme deep links are forbidden; launch apps by package or app name only")
        }
        val pm = context.packageManager
        val resolvedPkg = if (pm.getLaunchIntentForPackage(query) != null) {
            query
        } else {
            listLaunchableApps().firstOrNull {
                it.label.equals(query, ignoreCase = true) ||
                    it.label.contains(query, ignoreCase = true) ||
                    it.packageName.equals(query, ignoreCase = true)
            }?.packageName
        } ?: return@withContext ActionOutcome.Failed("App not found: $query")

        val vd = virtualDisplay
        val shell = shellProvider()
        if (vd != null && shell != null && vd.canUseVirtualDisplay()) {
            val wasActive = vd.isActive
            val vdId = vd.ensureCreated()
            if (vdId != null) {
                try {
                    val startCode = runCatching { shell.startApp(vdId, resolvedPkg) }
                        .getOrDefault(PhoneControlShellService.START_ERROR)
                    if (startCode == PhoneControlShellService.START_OK) {
                        activeDisplayId = vdId
                        delay(launchSettleMs)
                        return@withContext ActionOutcome.Ok("Launched $resolvedPkg")
                    }
                    // Release freshly created empty virtual display before falling back to foreground.
                    if (!wasActive || vd.topTaskPackage().isNullOrBlank()) {
                        vd.release()
                    }
                } catch (cancelled: CancellationException) {
                    if (!wasActive || vd.topTaskPackage().isNullOrBlank()) {
                        vd.release()
                    }
                    throw cancelled
                }
            }
        }

        val intent = pm.getLaunchIntentForPackage(resolvedPkg)
            ?: return@withContext ActionOutcome.Failed("App has no launcher activity: $resolvedPkg")
        val _ = intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        runCatching { context.startActivity(intent) }.exceptionOrNull()?.let {
            return@withContext ActionOutcome.Failed("Launch failed: ${it.message}")
        }
        activeDisplayId = Display.DEFAULT_DISPLAY
        delay(launchSettleMs)
        ActionOutcome.Ok("Launched $resolvedPkg")
    }

    override suspend fun listLaunchableApps(): List<LaunchableApp> = withContext(Dispatchers.IO) {
        val pm = context.packageManager
        val intent = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER)
        pm.queryIntentActivities(intent, 0)
            .map { info ->
                LaunchableApp(
                    packageName = info.activityInfo.packageName,
                    label = info.loadLabel(pm)?.toString()?.trim().orEmpty().ifBlank { info.activityInfo.packageName },
                )
            }
            .distinctBy { it.packageName }
            .sortedBy { it.label.lowercase() }
    }

    override suspend fun findLatestOtp(
        windowMs: Long,
        sinceMs: Long,
        appHint: String?,
        otpId: String?,
    ): ExtractedOtp? = notifications.findLatestOtp(windowMs = windowMs, sinceMs = sinceMs, appHint = appHint, otpId = otpId)

    override suspend fun consumeOtp(
        windowMs: Long,
        sinceMs: Long,
        appHint: String?,
        otpId: String?,
        consume: Boolean,
    ): ExtractedOtp? = notifications.consumeOtp(
        windowMs = windowMs,
        sinceMs = sinceMs,
        appHint = appHint,
        otpId = otpId,
        consume = consume,
    )

    override suspend fun waitMs(ms: Long) {
        delay(ms)
    }

    override fun clearCaches() {
        textTarget = null
        nodeCache.clear()
        activeDisplayId = Display.DEFAULT_DISPLAY
    }

    override fun releaseVirtualDisplay() {
        virtualDisplay?.release()
        textTarget = null
        nodeCache.clear()
        activeDisplayId = Display.DEFAULT_DISPLAY
    }

    override fun bringVirtualTaskToForeground(): Boolean {
        val vd = virtualDisplay ?: return false
        if (vd.displayId.value == null && !isOnVirtualDisplay()) return false
        val topPkg = vd.topTaskPackage()
        var handedOff = vd.moveTopTaskToDefaultDisplay()
        if (!handedOff && !topPkg.isNullOrBlank()) {
            val launchIntent = context.packageManager.getLaunchIntentForPackage(topPkg)
            if (launchIntent != null) {
                val _ = launchIntent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                handedOff = runCatching {
                    context.startActivity(launchIntent)
                    true
                }.getOrDefault(false)
            }
        }
        releaseVirtualDisplay()
        return handedOff
    }

    private suspend fun dispatchTap(a11y: PhoneControlAccessibilityService, x: Int, y: Int): Boolean {
        if (isOnVirtualDisplay()) {
            val sh = shellProvider()
            return sh != null && runCatching { sh.injectTap(activeDisplayId, x, y) }.getOrDefault(false)
        }
        return a11y.tap(Display.DEFAULT_DISPLAY, x.toFloat(), y.toFloat())
    }

    private suspend fun dispatchSwipe(
        a11y: PhoneControlAccessibilityService,
        x1: Int,
        y1: Int,
        x2: Int,
        y2: Int,
        durationMs: Long,
    ): Boolean {
        if (isOnVirtualDisplay()) {
            val sh = shellProvider() ?: return false
            val dur = durationMs.coerceIn(80L, 2_000L)
            val steps = 10
            val xs = IntArray(steps + 1) { i -> x1 + ((x2 - x1) * i) / steps }
            val ys = IntArray(steps + 1) { i -> y1 + ((y2 - y1) * i) / steps }
            val times = LongArray(steps + 1) { i -> (dur * i) / steps }
            return runCatching { sh.injectStroke(activeDisplayId, xs, ys, times) }.getOrDefault(false)
        }
        return a11y.swipe(Display.DEFAULT_DISPLAY, x1.toFloat(), y1.toFloat(), x2.toFloat(), y2.toFloat(), durationMs)
    }

    private fun nodesFor(snapshotId: String?): List<CollectedNode>? =
        if (snapshotId == null) nodeCache.values.firstOrNull() else nodeCache[snapshotId]

    private fun resolveNode(ref: String, snapshotId: String): CollectedNode? =
        nodesFor(snapshotId)?.let { findNodeByRef(it, ref) }

    private fun resolveEditableNode(ref: String?, snapshotId: String?): AccessibilityNodeInfo? =
        editableTarget(nodesFor(snapshotId), ref, isEditable = { it.isEditable }, editableDescendant = ::findEditableDescendant)

    private fun findEditableDescendant(root: AccessibilityNodeInfo): AccessibilityNodeInfo? {
        val queue = ArrayDeque<AccessibilityNodeInfo>()
        queue.add(root)
        var visited = 0
        while (queue.isNotEmpty() && visited++ < 32) {
            val cur = queue.removeFirst()
            if (cur.isEditable) return cur
            for (i in 0 until cur.childCount) {
                cur.getChild(i)?.let { queue.add(it) }
            }
        }
        return null
    }

    /** [node] and its ancestors, nearest first, as far up as a page's DOM can nest inside its WebView. */
    private fun ancestorChain(node: AccessibilityNodeInfo): List<AccessibilityNodeInfo> = buildList {
        var cur: AccessibilityNodeInfo? = node
        while (cur != null && size < MAX_ANCESTOR_DEPTH) {
            val _ = add(cur)
            cur = cur.parent
        }
    }

    private fun findScrollableAncestor(node: AccessibilityNodeInfo): AccessibilityNodeInfo? =
        findAncestor(node) { it.isScrollable }

    private inline fun findAncestor(node: AccessibilityNodeInfo, predicate: (AccessibilityNodeInfo) -> Boolean): AccessibilityNodeInfo? {
        var cur: AccessibilityNodeInfo? = node
        var depth = 0
        while (cur != null && depth++ < 8) {
            if (predicate(cur)) return cur
            cur = cur.parent
        }
        return null
    }

    private companion object {
        const val MAX_ANCESTOR_DEPTH = 64
        const val EMPTY_TREE_RETRY_COUNT = 2
        const val EMPTY_TREE_RETRY_DELAY_MS = 350L
        const val ACTION_SETTLE_MS = 220L
        const val LONG_PRESS_SETTLE_MS = 250L
        const val SCROLL_SETTLE_MS = 260L
        const val TEXT_SETTLE_MS = 180L
        const val LAUNCH_SETTLE_MS = 700L
        const val VIRTUAL_FRAME_RETRY_DELAY_MS = 150L
        const val DOUBLE_TAP_INTERVAL_MS = 80L
        const val LONG_PRESS_DURATION_MS = 650L
        const val PASTE_KEY_SETTLE_MS = 260L
        const val PASTE_READBACK_ATTEMPTS = 3
        const val PASTE_READBACK_RETRY_MS = 220L
    }
}

/** How `tap` with a ref reaches its element: an accessibility click on a node, or a tap gesture on the screen. */
internal sealed interface TapRoute {
    data class Click(val node: AccessibilityNodeInfo) : TapRoute

    data class Gesture(val x: Int, val y: Int) : TapRoute
}

/**
 * How `tap` reaches [entry], given its [chain] of nodes (itself first, then its ancestors). An element of a web page
 * (any node under an `android.webkit.WebView`, which is how Chrome and app WebViews expose page content) gets a tap
 * gesture at the center of its visible part: Chrome answers `ACTION_CLICK` on a page element from a service like this
 * one with success but dispatches no DOM event (no click, focus or pointer event), so the page never reacts, while a
 * real tap does. Anywhere else the nearest clickable node within eight levels gets `ACTION_CLICK`, and an element
 * without one gets the gesture.
 */
internal fun tapRoute(
    entry: CollectedNode,
    chain: List<AccessibilityNodeInfo>,
    className: (AccessibilityNodeInfo) -> CharSequence? = { it.className },
    isClickable: (AccessibilityNodeInfo) -> Boolean = { it.isClickable },
): TapRoute {
    val gesture = TapRoute.Gesture(entry.element.centerX, entry.element.centerY)
    if (chain.any { className(it)?.toString() == WEB_VIEW_CLASS }) return gesture
    val clickable = chain.take(CLICKABLE_ANCESTOR_DEPTH).firstOrNull(isClickable) ?: return gesture
    return TapRoute.Click(clickable)
}

private const val WEB_VIEW_CLASS = "android.webkit.WebView"
private const val CLICKABLE_ANCESTOR_DEPTH = 8

/**
 * Fills the newest matching verification code through [setText] and marks it consumed only once the fill succeeded:
 * segmented or custom code boxes often reject `ACTION_SET_TEXT`, and the code must stay available for a retry then.
 * Duplicate in-flight retries are already folded by [PhoneControlCallGate].
 */
internal suspend fun fillOtpThenConsume(
    notifications: NotificationBuffer,
    otpId: String?,
    appHint: String?,
    sinceMs: Long,
    setText: suspend (code: String) -> Boolean,
): ActionOutcome {
    val otp = notifications.findLatestOtp(sinceMs = sinceMs, appHint = appHint, otpId = otpId)
        ?: return ActionOutcome.Failed("No unconsumed verification code found in notifications")
    if (!setText(otp.code)) {
        return ActionOutcome.Failed("Failed to fill verification code into target field")
    }
    val _ = notifications.markConsumed(otp.otpId)
    return ActionOutcome.Ok("Filled verification code from ${otp.senderOrTitle} (${otp.packageName})")
}

/** The cached element [ref] names: an exact match first, then one that differs only by the leading "@" or by case. */
internal fun findNodeByRef(nodes: List<CollectedNode>, ref: String): CollectedNode? {
    val trimmed = ref.trim()
    if (trimmed.isEmpty()) return null
    val bare = trimmed.removePrefix("@")
    return nodes.firstOrNull { it.element.ref == trimmed }
        ?: nodes.firstOrNull { it.element.ref.removePrefix("@").equals(bare, ignoreCase = true) }
}

/**
 * The field `input_text` and `fill_verification_code` write into (#29602). A [ref] the caller names is the only
 * candidate: when it does not resolve, or neither it nor an editable descendant can take text, the answer is null and
 * nothing is written, rather than the text (a verification code) going into another field on screen, such as a browser's
 * address bar. Only a call without a ref falls back to the focused editable field, then the first editable one.
 */
internal fun editableTarget(
    nodes: List<CollectedNode>?,
    ref: String?,
    isEditable: (AccessibilityNodeInfo) -> Boolean,
    editableDescendant: (AccessibilityNodeInfo) -> AccessibilityNodeInfo?,
): AccessibilityNodeInfo? {
    if (!ref.isNullOrBlank()) {
        val named = nodes?.let { findNodeByRef(it, ref) }?.node ?: return null
        return if (isEditable(named)) named else editableDescendant(named)
    }
    return nodes?.firstOrNull { it.element.editable && it.element.focused }?.node
        ?: nodes?.firstOrNull { it.element.editable }?.node
}
