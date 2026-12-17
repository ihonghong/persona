package persona.platform.phonetools.control

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.view.accessibility.AccessibilityNodeInfo

/**
 * Pure, JVM-testable pieces of the verified paste path. The hash/ledger gate is
 * the device-side enforcement of the extension's `clipboard_sha256` proof.
 */
internal object SafePaste {
    private val HASH_RE = Regex("^[a-f0-9]{64}$")

    /** System Paste menu labels across the languages the app ships in. */
    private val pasteMenuLabels = listOf(
        "paste", "粘贴", "貼上", "贴上", "ペースト", "貼り付け",
    )

    fun validHash(value: String?): Boolean =
        value != null && HASH_RE.matches(value.trim().lowercase())

    /** Reads the current plain-text clip; null when empty/non-text/unavailable. */
    fun currentClipText(context: Context): String? {
        val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return null
        val clip: ClipData = clipboard.primaryClip ?: return null
        if (clip.itemCount == 0) return null
        val item = clip.getItemAt(0) ?: return null
        return runCatching { item.coerceToText(context)?.toString() }.getOrNull()?.takeIf { it.isNotEmpty() }
    }

    /**
     * Hash of the current clip, or null when the platform denies a background
     * read (Android 10+), the clip is empty/non-text, or the manager is absent.
     * Callers combine this with the write ledger and a post-paste readback.
     */
    fun currentClipSha256(context: Context): String? =
        currentClipText(context)?.let { ClipboardProvenanceLedger.sha256Hex(it.toByteArray(Charsets.UTF_8)) }

    /**
     * Verifies the live clip against both the caller proof and the Persona write ledger.
     * Returns a stable machine-readable failure code, or null on success. Never includes clip text.
     */
    fun verifyClip(
        context: Context,
        expectedSha256: String?,
        expectedNonce: String?,
        ledger: ClipboardProvenanceLedger = ClipboardProvenanceLedger.shared,
    ): String? {
        if (!validHash(expectedSha256)) return "invalid_params"
        val text = currentClipText(context) ?: return "clipboard_empty"
        val actual = ClipboardProvenanceLedger.sha256Hex(text.toByteArray(Charsets.UTF_8))
        if (!actual.equals(expectedSha256!!.trim().lowercase(), ignoreCase = true)) {
            return "clipboard_hash_mismatch"
        }
        if (!ledger.verify(expectedSha256, expectedNonce)) {
            return "clipboard_not_written_by_persona"
        }
        return null
    }

    private val pasteWordRe = Regex("(^|[^a-z])paste([^a-z]|$)")

    /**
     * Pure label match for the system Paste menu across shipped languages.
     * CJK labels are matched exactly (or with a short shortcut suffix) so an
     * IME clipboard candidate such as "粘贴板建议" is never mistaken for the
     * system menu item; English allows "Paste (Ctrl+V)" style suffixes.
     */
    fun pasteMenuLabelMatches(rawLabel: String?): Boolean {
        val label = rawLabel?.trim()?.lowercase().orEmpty()
        if (label.isEmpty()) return false
        if (pasteMenuLabels.any { label == it }) return true
        if (pasteWordRe.containsMatchIn(label) && label.length <= 40) return true
        val cjk = listOf("粘贴", "貼上", "贴上", "ペースト", "貼り付け")
        return cjk.any { label.startsWith(it) && label.length <= it.length + 8 && !label.contains("板") }
    }

    /** True when an accessibility node is the system "Paste" menu action. */
    fun isPasteMenuNode(node: AccessibilityNodeInfo): Boolean {
        val label = listOfNotNull(
            node.text?.toString(),
            node.contentDescription?.toString(),
            node.hintText?.toString(),
        ).joinToString(" ")
        return pasteMenuLabelMatches(label)
    }

    /** Finds a Paste menu node among a freshly collected accessibility tree. */
    fun findPasteMenuNode(nodes: List<AccessibilityNodeInfo>): AccessibilityNodeInfo? =
        nodes.firstOrNull { isPasteMenuNode(it) }

    /**
     * The node the paste should target: the named node itself when it exposes
     * ACTION_PASTE or is editable, otherwise an editable descendant. A custom
     * View may reject ACTION_SET_TEXT yet still support ACTION_PASTE, so a node
     * with the paste action is accepted even when `isEditable` is false.
     */
    fun supportsPaste(node: AccessibilityNodeInfo): Boolean =
        node.actionList.any { it.id == AccessibilityNodeInfo.ACTION_PASTE }

    fun pasteTargetNode(
        root: AccessibilityNodeInfo?,
        findEditableDescendant: (AccessibilityNodeInfo) -> AccessibilityNodeInfo?,
    ): AccessibilityNodeInfo? {
        if (root == null) return null
        if (supportsPaste(root) || root.isEditable) return root
        return findEditableDescendant(root)?.takeIf {
            supportsPaste(it) || it.isEditable
        }
    }
}
