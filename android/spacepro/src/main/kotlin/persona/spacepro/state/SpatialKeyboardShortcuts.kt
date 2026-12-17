package persona.spacepro.state

/**
 * Pure Kotlin hardware-keyboard shortcut resolver for PICO Space Pro (`android.view.KeyEvent.KEYCODE_*` values
 * mirrored so JVM tests run without Android runtime).
 *
 * Non-hijacking invariants:
 * 1. Plain keys without Cmd/Ctrl never trigger global navigation shortcuts (except `Escape` to dismiss layers).
 * 2. Standard editing chords (`Cmd/Ctrl + C / V / X / A / Z`) are NEVER intercepted.
 * 3. When a live VT terminal is active (`terminalActive == true`), `Ctrl + <key>` is passed through to the
 *    terminal (preserving tmux `Ctrl+B`, bash `Ctrl+K`/`Ctrl+N`/`Ctrl+D`), while `Meta/Cmd + <key>` still works.
 */
enum class SpatialShortcutAction {
    ToggleQuickSwitcher,
    OpenAssistant,
    OpenAgents,
    OpenSettings,
    ToggleSidebar,
    NewAssistantChat,
    ToggleDictation,
    DismissTopLayer,
}

enum class DetachedWindowShortcutAction {
    ToggleDictation,
    DismissTopLayer,
}

enum class RemoteScreenShortcutAction {
    ZoomIn,
    ZoomOut,
    ZoomReset,
    Reload,
    DismissTopLayer,
}

object SpatialKeyboardShortcuts {
    const val KEYCODE_0 = 7
    const val KEYCODE_1 = 8
    const val KEYCODE_2 = 9
    const val KEYCODE_B = 30
    const val KEYCODE_D = 32
    const val KEYCODE_K = 39
    const val KEYCODE_N = 42
    const val KEYCODE_R = 46
    const val KEYCODE_COMMA = 55
    const val KEYCODE_MINUS = 69
    const val KEYCODE_EQUALS = 70
    const val KEYCODE_PLUS = 81
    const val KEYCODE_ESCAPE = 111
    const val KEYCODE_NUMPAD_SUBTRACT = 156
    const val KEYCODE_NUMPAD_ADD = 157

    fun resolve(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        shiftPressed: Boolean,
        terminalActive: Boolean = false,
        canDismissLayer: Boolean = false,
    ): SpatialShortcutAction? {
        if (keyCode == KEYCODE_ESCAPE && !metaPressed && !ctrlPressed && !altPressed) {
            return if (canDismissLayer) SpatialShortcutAction.DismissTopLayer else null
        }
        if (altPressed) return null

        val primaryModifier = if (terminalActive) metaPressed else (metaPressed || ctrlPressed)
        if (!primaryModifier) return null

        if (shiftPressed) {
            return when (keyCode) {
                KEYCODE_D -> SpatialShortcutAction.ToggleDictation
                else -> null
            }
        }

        return when (keyCode) {
            KEYCODE_K -> SpatialShortcutAction.ToggleQuickSwitcher
            KEYCODE_1 -> SpatialShortcutAction.OpenAssistant
            KEYCODE_2 -> SpatialShortcutAction.OpenAgents
            KEYCODE_COMMA -> SpatialShortcutAction.OpenSettings
            KEYCODE_B -> SpatialShortcutAction.ToggleSidebar
            KEYCODE_N -> SpatialShortcutAction.NewAssistantChat
            else -> null
        }
    }

    /** Hardware shortcuts for `DetachedAgentWindow` without hijacking terminal or editing chords. */
    fun resolveDetached(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        shiftPressed: Boolean,
        terminalActive: Boolean = false,
        canDismissLayer: Boolean = false,
    ): DetachedWindowShortcutAction? {
        if (keyCode == KEYCODE_ESCAPE && !metaPressed && !ctrlPressed && !altPressed) {
            return if (canDismissLayer) DetachedWindowShortcutAction.DismissTopLayer else null
        }
        if (altPressed) return null
        val primaryModifier = if (terminalActive) metaPressed else (metaPressed || ctrlPressed)
        if (!primaryModifier) return null
        if (shiftPressed && keyCode == KEYCODE_D) {
            return DetachedWindowShortcutAction.ToggleDictation
        }
        return null
    }

    /** Hardware shortcuts for `RemoteScreenWindow` (`Cmd/Ctrl + +/-/0/R` and `Esc`). */
    fun resolveRemoteScreen(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        typingBarOpen: Boolean = false,
    ): RemoteScreenShortcutAction? {
        if (keyCode == KEYCODE_ESCAPE && !metaPressed && !ctrlPressed && !altPressed) {
            return if (typingBarOpen) RemoteScreenShortcutAction.DismissTopLayer else null
        }
        if (altPressed) return null
        val primaryModifier = if (typingBarOpen) metaPressed else (metaPressed || ctrlPressed)
        if (!primaryModifier) return null
        return when (keyCode) {
            KEYCODE_PLUS, KEYCODE_EQUALS, KEYCODE_NUMPAD_ADD -> RemoteScreenShortcutAction.ZoomIn
            KEYCODE_MINUS, KEYCODE_NUMPAD_SUBTRACT -> RemoteScreenShortcutAction.ZoomOut
            KEYCODE_0 -> RemoteScreenShortcutAction.ZoomReset
            KEYCODE_R -> RemoteScreenShortcutAction.Reload
            else -> null
        }
    }
}
