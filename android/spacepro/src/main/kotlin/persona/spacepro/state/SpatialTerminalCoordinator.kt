package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.TerminalTransport
import persona.core.terminal.ScrollbackGrid

/**
 * Coordinates VT scrollback grids, multi-panel terminal viewport arbitration, ordered terminal keystroke delivery,
 * Demo terminal input simulation, and live terminal frame application.
 *
 * Lock ordering invariant: callers may hold [hubStorageLock] and then acquire [terminalGridsLock],
 * NEVER the reverse (`hubStorageLock -> terminalGridsLock`).
 */
internal class SpatialTerminalCoordinator(
    private val hubStorageLock: Any,
    private val terminalGridsLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeHubScopeLocked: () -> HubScope?,
    private val activeTerminalTransportLocked: () -> TerminalTransport?,
    private val isTerminalInUseLocked: (SpatialUiState, SessionKey) -> Boolean,
    private val isTerminalTrackedLocked: (SessionKey) -> Boolean,
    private val markTerminalTrackedLocked: (SessionKey) -> Unit,
    private val subscribeTerminalIfStillTracked: (Long, TerminalTransport, SessionKey) -> Boolean,
) {
    private val terminalGrids = mutableMapOf<SessionKey, ScrollbackGrid>()
    private val terminalViewports = mutableMapOf<SessionKey, TerminalSize>()
    private val terminalViewportArbiter = TerminalViewportArbiter()
    private val demoTerminalLines = mutableMapOf<SessionKey, String>()

    /** One terminal key request, queued so keystrokes reach the hub in the order they were typed. */
    private class TerminalKeySend(
        val transport: TerminalTransport,
        val hubScope: HubScope?,
        val sessionKey: SessionKey,
        val keys: List<String>,
        val text: String,
    )

    private val terminalKeyQueue = Channel<TerminalKeySend>(Channel.UNLIMITED)

    init {
        defaultScope.launch { drainTerminalKeys() }
    }

    /** Clears all VT grids, viewport state, and demo lines. Caller MUST hold [terminalGridsLock]. */
    fun clearGridsLocked() {
        terminalGrids.clear()
        terminalViewports.clear()
        terminalViewportArbiter.clear()
        demoTerminalLines.clear()
    }

    /** Current terminal viewport for [sessionKey]; caller MUST hold [terminalGridsLock]. */
    private fun terminalSizeForLocked(sessionKey: SessionKey): TerminalSize =
        terminalViewports[sessionKey] ?: TerminalGeometry.defaultSize

    private suspend fun drainTerminalKeys() {
        for (send in terminalKeyQueue) {
            val active = synchronized(hubStorageLock) {
                activeHubScopeLocked() === send.hubScope && activeTerminalTransportLocked() === send.transport
            }
            if (!active) continue
            val failed = runCatching { send.transport.keys(send.sessionKey, send.keys, send.text) }.exceptionOrNull() ?: continue
            if (failed is CancellationException) {
                currentCoroutineContext().ensureActive()
                continue
            }
            synchronized(hubStorageLock) {
                if (activeHubScopeLocked() === send.hubScope && activeTerminalTransportLocked() === send.transport) {
                    state.update { it.copy(bannerNotice = SpatialErrorFormatting.formatUserFacingError(failed, it.selectedLanguageTag)) }
                }
            }
        }
    }

    fun sendTerminalKeys(sessionKey: SessionKey, keys: List<String>, text: String = "") {
        synchronized(hubStorageLock) {
            activeTerminalTransportLocked()?.let { terminal ->
                val _ = terminalKeyQueue.trySend(TerminalKeySend(terminal, activeHubScopeLocked(), sessionKey, keys, text))
                return
            }
            if (state.value.workspaceMode != WorkspaceMode.Demo) return
            // Demo Mode: typed text joins the current prompt line and Enter submits it (herdr/orca key names).
            val snapshot = synchronized(terminalGridsLock) {
                val input = DemoTerminalInput.apply(demoTerminalLines[sessionKey].orEmpty(), keys, text)
                demoTerminalLines[sessionKey] = input.line
                if (input.bytes.isEmpty()) return
                val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
                val size = terminalSizeForLocked(sessionKey)
                grid.apply(full = false, cols = size.cols, rows = size.rows, bytes = input.bytes.toByteArray(), keep = true)
                buildTerminalSnapshotLocked(grid, isLive = false)
            }
            publishTerminalSnapshot(sessionKey, snapshot)
        }
    }

    fun setTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole, size: TerminalSize) =
        updateTerminalViewport(sessionKey) { terminalViewportArbiter.report(sessionKey, role, size) }

    fun releaseTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole) =
        updateTerminalViewport(sessionKey) { terminalViewportArbiter.release(sessionKey, role) }

    private inline fun updateTerminalViewport(
        sessionKey: SessionKey,
        change: () -> TerminalViewportArbiter.Outcome,
    ) {
        synchronized(hubStorageLock) {
            synchronized(terminalGridsLock) {
                val outcome = change()
                val size = outcome.effective ?: return
                if (!outcome.isDriver && !outcome.changed) return
                val previous = terminalViewports.put(sessionKey, size)
                val current = state.value.terminalSnapshots[sessionKey]
                val needsResize = TerminalGeometry.shouldResize(current, size)
                val liveTerminal = activeTerminalTransportLocked()
                if (liveTerminal != null) {
                    // input enqueues a WebSocket frame. Order it with ownership changes even when the last
                    // inbound frame still matches the new owner and an earlier resize is in flight.
                    if (isTerminalTrackedLocked(sessionKey) && (previous != size || needsResize)) {
                        liveTerminal.input(sessionKey, "", size)
                    }
                } else if (state.value.workspaceMode == WorkspaceMode.Demo && current != null && needsResize) {
                    val grid = createDemoTerminalGrid(sessionKey, size)
                    terminalGrids[sessionKey] = grid
                    val _ = demoTerminalLines.remove(sessionKey)
                    publishTerminalSnapshot(sessionKey, buildTerminalSnapshotLocked(grid, isLive = false))
                }
            }
        }
    }

    /** Enqueue the subscription with the size that owns the viewport at the time of the send. */
    fun subscribeAtCurrentSize(transport: TerminalTransport, sessionKey: SessionKey): Boolean =
        synchronized(terminalGridsLock) {
            transport.subscribe(sessionKey, epoch = null, after = 0, size = terminalSizeForLocked(sessionKey))
        }

    fun ensureTerminalPreview(sessionKey: SessionKey) {
        val hubGen: Long
        val liveTerminal: TerminalTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            liveTerminal = activeTerminalTransportLocked()
            hubScope = activeHubScopeLocked()
            activeScope = activeScopeLocked() ?: defaultScope
            if (liveTerminal != null) {
                val current = state.value
                synchronized(terminalGridsLock) {
                    val terminalExpected = isTerminalInUseLocked(current, sessionKey) ||
                        current.poppedAgentWindowKey == sessionKey
                    if (!terminalExpected) return
                    markTerminalTrackedLocked(sessionKey)
                }
            }
        }
        if (liveTerminal != null) {
            activeScope.launch {
                runCatching { liveTerminal.screen(sessionKey) }.onFailure { err ->
                    if (err is CancellationException) throw err
                }.onSuccess { screen ->
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeHubScopeLocked() !== hubScope) return@onSuccess
                        val snapshot = synchronized(terminalGridsLock) {
                            if (!isTerminalTrackedLocked(sessionKey)) return@onSuccess
                            val grid = terminalGrids.getOrPut(sessionKey) { ScrollbackGrid() }
                            val size = terminalSizeForLocked(sessionKey)
                            grid.apply(
                                full = true,
                                cols = size.cols,
                                rows = size.rows,
                                bytes = screen.text.toByteArray(),
                                keep = false,
                            )
                            buildTerminalSnapshotLocked(grid, isLive = true)
                        }
                        publishTerminalSnapshot(sessionKey, snapshot)
                    }
                }
                val subscribed = subscribeTerminalIfStillTracked(hubGen, liveTerminal, sessionKey)
                if (!subscribed) {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeHubScopeLocked() !== hubScope) return@launch
                        // Keep genuine captured text readable after a stream ends.
                        state.update { current ->
                            val snapshot = current.terminalSnapshots[sessionKey] ?: return@update current
                            current.copy(terminalSnapshots = current.terminalSnapshots + (sessionKey to snapshot.copy(isLive = false)))
                        }
                    }
                }
            }
            return
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || state.value.workspaceMode != WorkspaceMode.Demo) return
            synchronized(terminalGridsLock) {
                val grid = terminalGrids.getOrPut(sessionKey) { createDemoTerminalGrid(sessionKey) }
                publishTerminalSnapshot(sessionKey, buildTerminalSnapshotLocked(grid, isLive = false))
            }
        }
    }

    private fun createDemoTerminalGrid(
        sessionKey: SessionKey,
        size: TerminalSize = terminalSizeForLocked(sessionKey),
    ): ScrollbackGrid {
        val session = state.value.sessions.firstOrNull { it.key == sessionKey }
        val title = session?.displayTitle ?: sessionKey.sessionId
        val machine = state.value.machines.firstOrNull { it.id == sessionKey.machineId }?.displayName
            ?: sessionKey.machineId
        val sample = buildString {
            append("\u001b[1mpersona-node\u001b[0m · ").append(machine).append(" · ").append(title).append("\r\n")
            append("\u001b[90m------------------------------------------------------------\u001b[0m\r\n")
            append("\u001b[32m$\u001b[0m git status -sb\r\n")
            append("\u001b[36m## main...origin/main\u001b[0m\r\n")
            append("\u001b[32m$\u001b[0m ./gradlew :spacepro:testDebugUnitTest\r\n")
            append("\u001b[1;32mBUILD SUCCESSFUL\u001b[0m in 4s\r\n")
            append("\u001b[33magent>\u001b[0m Waiting for approval in Spatial Subwindow...\r\n")
            append("\u001b[32m$\u001b[0m ")
        }
        return ScrollbackGrid().apply {
            apply(
                full = true,
                cols = size.cols,
                rows = size.rows,
                bytes = sample.toByteArray(),
                keep = false,
            )
        }
    }

    fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) {
        val key = SessionKey(event.machineId, event.sessionId)
        if (event.streamEnded) {
            synchronized(hubStorageLock) {
                if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
                state.update { current ->
                    val prev = current.terminalSnapshots[key]
                    val updated = if (prev != null) {
                        current.terminalSnapshots + (key to prev.copy(isLive = false))
                    } else {
                        current.terminalSnapshots
                    }
                    current.copy(
                        terminalSnapshots = updated,
                        bannerNotice = event.error?.takeIf(String::isNotBlank) ?: current.bannerNotice,
                    )
                }
            }
            return
        }
        val bytes = event.frameBytes ?: return
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val snapshot = synchronized(terminalGridsLock) {
                val grid = terminalGrids.getOrPut(key) { ScrollbackGrid() }
                val cols = (if (event.cols > 0) event.cols else (grid.cols.takeIf { it > 0 } ?: terminalSizeForLocked(key).cols)).coerceIn(1, TerminalGeometry.MAX_DIM)
                val rows = (if (event.rows > 0) event.rows else (grid.rows.takeIf { it > 0 } ?: terminalSizeForLocked(key).rows)).coerceIn(1, TerminalGeometry.MAX_DIM)
                grid.apply(
                    full = event.full,
                    cols = cols,
                    rows = rows,
                    bytes = bytes,
                    keep = true,
                )
                buildTerminalSnapshotLocked(grid, isLive = true)
            }
            publishTerminalSnapshot(key, snapshot)
        }
    }

    private fun buildTerminalSnapshotLocked(grid: ScrollbackGrid, isLive: Boolean): TerminalSnapshot =
        SpatialTerminalFormatter.projectGrid(grid, isLive)

    private fun publishTerminalSnapshot(sessionKey: SessionKey, snapshot: TerminalSnapshot) {
        state.update { current ->
            current.copy(terminalSnapshots = current.terminalSnapshots + (sessionKey to snapshot))
        }
    }
}
