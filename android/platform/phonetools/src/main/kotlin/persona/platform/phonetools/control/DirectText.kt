package persona.platform.phonetools.control

import android.annotation.TargetApi
import android.os.Build
import android.text.InputType
import android.view.Display
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import android.view.inputmethod.EditorInfo
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.lang.ref.WeakReference

// Never retain an InputConnection or a copy of EditorInfo (it may contain surrounding text).
internal class TextObservation(
    val snapshotId: String,
    val owner: String,
    val windowId: Int,
    val uiHash: Long,
    editor: Any?,
    private val observedAt: Long,
) {
    private val observed = WeakReference(editor)
    fun fresh(now: Long): Boolean = now - observedAt in 0L..60_000L
    fun sameEditor(current: Any?): Boolean = current != null && observed.get() === current
}

private val sensitive = Regex(
    "password|passwd|passcode|passphrase|pwd|otp|one[ _-]?time|verification|verify|security[ _-]?code|" +
        "auth[ _-]?code|captcha|2fa|cvv|cvc|\\bpin|密码|口令|验证码|校验码|动态码|安全码|短信码|登录码|确认码|驗證碼|密碼|認証コード|パスワード", // i18n-ignore: field markers
    RegexOption.IGNORE_CASE,
)
private val search = Regex("search|搜索|搜一搜|查找", RegexOption.IGNORE_CASE) // i18n-ignore: field markers
private val code = Regex("[\\p{Nd}\\s-]{4,}")

internal fun safeSearchEditor(type: Int, options: Int, label: String, text: String): Boolean =
    type and (InputType.TYPE_MASK_CLASS or InputType.TYPE_MASK_VARIATION) == InputType.TYPE_CLASS_TEXT &&
        options and EditorInfo.IME_MASK_ACTION == EditorInfo.IME_ACTION_SEARCH &&
        options and EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING == 0 &&
        search.containsMatchIn(label) && !sensitive.containsMatchIn(label) &&
        text.isNotBlank() && text.length <= 1024 && text.none { it.isISOControl() } && !code.matches(text)

internal fun safeTextTarget(type: Int, label: String): Boolean {
    if (sensitive.containsMatchIn(label)) return false
    val variation = type and InputType.TYPE_MASK_VARIATION
    return when (type and InputType.TYPE_MASK_CLASS) {
        InputType.TYPE_CLASS_TEXT -> variation != InputType.TYPE_TEXT_VARIATION_PASSWORD &&
            variation != InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD && variation != InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD
        InputType.TYPE_CLASS_NUMBER -> variation != InputType.TYPE_NUMBER_VARIATION_PASSWORD
        else -> true
    }
}

internal fun List<AccessibilityWindowInfo>.textWindow(owner: String): Int? {
    val focused = singleOrNull { it.isFocused } ?: return null
    return focused.id.takeIf {
        it >= 0 && focused.type == AccessibilityWindowInfo.TYPE_APPLICATION && focused.isActive &&
            focused.root?.packageName?.toString() == owner
    }
}

internal suspend fun PhoneControlAccessibilityService.activeEditor(): EditorInfo? {
    if (Build.VERSION.SDK_INT < 33 || !PhoneControlGateState.isMasterEnabled()) return null
    return withContext(Dispatchers.Main.immediate) {
        runCatching { inputMethod?.takeIf { it.currentInputStarted }?.currentInputEditorInfo }.getOrNull()
    }
}

internal fun AccessibilityNodeInfo.acceptsDirectText(): Boolean =
    isEditable || actionList.any { it.id == AccessibilityNodeInfo.ACTION_SET_TEXT }

/**
 * Sensitive-field verdict for a live IME [EditorInfo] when the accessibility tree exposes no
 * node at all (self-drawn editors such as the Xianyu description box). The same password/OTP
 * markers and input-type rules as the node path apply.
 */
internal fun editorInfoIsSensitive(inputType: Int, label: String): Boolean =
    !safeTextTarget(inputType, label) || sensitive.containsMatchIn(label)

/**
 * Hash-only whole-field readback for the shell KEYCODE_PASTE path, which never receives the
 * plaintext (the uid-2000 helper injects the key and the system editor reads the clip itself).
 *
 * Returns `true` when the full SurroundingText slice starts at offset 0 and hashes to
 * [expectedSha256]; `false` when a complete slice is available but the hash differs; `null`
 * when the live IME connection cannot provide a whole-field slice. Never returns field text.
 */
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.focusedTextHashVerdict(
    expectedSha256: String,
): Boolean? {
    val editor = activeEditor() ?: return null
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return null
    val around = runCatching { connection.getSurroundingText(4096, 4096, 0) }.getOrNull() ?: return null
    if (around.offset != 0) return null
    val actual = ClipboardProvenanceLedger.sha256Hex(around.text.toString().toByteArray(Charsets.UTF_8))
    return actual.equals(expectedSha256.trim().lowercase(), ignoreCase = true)
}

internal fun AccessibilityNodeInfo.isSensitiveField(): Boolean =
    isPassword || (Build.VERSION.SDK_INT >= 34 && isAccessibilityDataSensitive)

internal fun AccessibilityNodeInfo.targetLabel(): String =
    listOfNotNull(hintText, contentDescription, viewIdResourceName, text).joinToString(" ")

internal fun CollectedScreen.safeForSearch(): Boolean =
    imeVisible && !hasPasswordField && nodes.none {
        it.element.editable || it.element.secret || it.node.isSensitiveField() ||
            !safeTextTarget(it.node.inputType, it.node.targetLabel())
    } && visibleTexts.none(sensitive::containsMatchIn)

// Use the observed editor's identity, not connection wrapper identity (Android may allocate
// a wrapper per getter). Read at most one character on either side before submitting. Never
// emulate clear_first with selection/deletion: only an empty field supports either mode here.
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.commitSearch(
    target: TextObservation,
    text: String,
    authorize: (ActionRiskContext) -> Boolean,
    freshScreen: () -> CollectedScreen?,
): Boolean {
    val editor = activeEditor() ?: return false
    if (!target.sameEditor(editor) || editor.packageName != target.owner) return false
    fun currentLabel() = listOfNotNull(editor.hintText, editor.label, editor.fieldName).joinToString(" ")
    val label = currentLabel()
    if (editor.privateImeOptions != null || editor.actionLabel != null) return false
    if (!safeSearchEditor(editor.inputType, editor.imeOptions, label, text)) return false
    val screen = freshScreen()?.takeIf { it.safeForSearch() } ?: return false
    val risk = ActionRiskContext("input_text", label, editor.fieldName.orEmpty(), target.owner, screen.visibleTexts)
    if (!authorize(risk)) return false
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return false
    return commitOnce(
        text,
        matches = { expected ->
            if (!target.sameEditor(activeEditor()) || !authorize(risk)) return@commitOnce false
            val around = connection.getSurroundingText(expected.length + 1, 1, 0) ?: return@commitOnce false
            // The same connection may answer after focus moved. A delayed echo is not confirmation.
            around.offset == 0 && around.selectionStart == expected.length && around.selectionEnd == expected.length &&
                expected.contentEquals(around.text) && target.sameEditor(activeEditor()) &&
                windowsOnDisplay(Display.DEFAULT_DISPLAY).textWindow(target.owner) == target.windowId && authorize(risk)
        },
        dispatch = { value ->
            // The binder read can block while the user switches screens.
            if (freshScreen()?.safeForSearch() != true) return@commitOnce false
            withContext(Dispatchers.Main.immediate) {
                val ime = inputMethod ?: return@withContext false
                if (!authorize(risk) || !PhoneControlGateState.isMasterEnabled() ||
                    PhoneControlAccessibilityService.instance.value !== this@commitSearch ||
                    !ime.currentInputStarted || ime.currentInputEditorInfo !== editor ||
                    editor.packageName != target.owner || editor.privateImeOptions != null || editor.actionLabel != null ||
                    currentLabel() != label || !safeSearchEditor(editor.inputType, editor.imeOptions, label, value)
                ) return@withContext false
                currentCoroutineContext().ensureActive()
                connection.commitText(value, 1, null)
                true
            }
        },
    )
}

// commitText returns void. Verify on the same connection, never retry on a mismatch.
internal suspend fun commitOnce(
    text: String,
    matches: suspend (String) -> Boolean,
    dispatch: suspend (String) -> Boolean,
): Boolean = matches("") && dispatch(text) && matches(text)
