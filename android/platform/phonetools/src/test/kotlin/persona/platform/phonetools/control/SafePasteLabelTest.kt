package persona.platform.phonetools.control

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SafePasteLabelTest {
    @Test
    fun matchesSystemPasteMenuLabelsInShippedLanguages() {
        listOf(
            "Paste", "PASTE", "粘贴", "貼上", "贴上",
            "ペースト", "貼り付け", "Paste (Ctrl+V)",
        ).forEach { label ->
            assertTrue("expected match for $label", SafePaste.pasteMenuLabelMatches(label))
        }
    }

    @Test
    fun rejectsImeCandidatesAndUnrelatedLabels() {
        listOf(
            "", null, "复制", "Copy", "剪切", "Cut", "全选", "Select all",
            "粘贴板建议", // an IME clipboard suggestion is not the system menu item
            "剪贴板",
        ).forEach { label ->
            assertFalse("unexpected match for $label", SafePaste.pasteMenuLabelMatches(label))
        }
    }

    @Test
    fun validatesSha256Shape() {
        assertTrue(SafePaste.validHash("a".repeat(64)))
        assertTrue(SafePaste.validHash("  " + "A".repeat(64) + " "))
        listOf(null, "", "abc", "g".repeat(64), "a".repeat(63), "a".repeat(65)).forEach {
            assertFalse(SafePaste.validHash(it))
        }
    }
}
