package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantSearchHit
import persona.core.contracts.api.AssistantSearchResult
import persona.core.contracts.api.ConnectionState
import persona.spacepro.state.AgentQuickFilter
import persona.spacepro.state.DetachedWindowShortcutAction
import persona.spacepro.state.RemoteScreenShortcutAction
import persona.spacepro.state.SpatialKeyboardShortcuts
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialWorkspacePrefs
import persona.spacepro.state.SpatialWorkspaceSnapshot
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.buildAgentTree
import persona.spacepro.ui.QuickSwitchEntry
import persona.spacepro.ui.QuickSwitchTarget
import persona.spacepro.ui.SpatialAgentsGrouping
import persona.spacepro.ui.SpatialQuickSwitcherModel
import persona.spacepro.ui.SpatialTokens

class SpaceProWave9DeskShortcutsTreeSearchTest {

    // -------------------------------------------------------------------------
    // 1. Detached Agent & Remote Screen Hardware Keyboard Shortcuts
    // -------------------------------------------------------------------------

    @Test
    fun detachedWindowShortcutsRespectTerminalPassThroughAndLayerDismiss() {
        assertEquals(
            DetachedWindowShortcutAction.ToggleDictation,
            SpatialKeyboardShortcuts.resolveDetached(
                keyCode = SpatialKeyboardShortcuts.KEYCODE_D,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = true,
                terminalActive = true,
            ),
        )
        // Ctrl+Shift+D passes through to terminal when terminal tab is active
        assertNull(
            SpatialKeyboardShortcuts.resolveDetached(
                keyCode = SpatialKeyboardShortcuts.KEYCODE_D,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                shiftPressed = true,
                terminalActive = true,
            ),
        )
        // Ctrl+Shift+D works on Chat tab
        assertEquals(
            DetachedWindowShortcutAction.ToggleDictation,
            SpatialKeyboardShortcuts.resolveDetached(
                keyCode = SpatialKeyboardShortcuts.KEYCODE_D,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                shiftPressed = true,
                terminalActive = false,
            ),
        )
        assertNull(
            SpatialKeyboardShortcuts.resolveDetached(
                keyCode = SpatialKeyboardShortcuts.KEYCODE_ESCAPE,
                metaPressed = false,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
                canDismissLayer = false,
            ),
        )
        assertEquals(
            DetachedWindowShortcutAction.DismissTopLayer,
            SpatialKeyboardShortcuts.resolveDetached(
                keyCode = SpatialKeyboardShortcuts.KEYCODE_ESCAPE,
                metaPressed = false,
                ctrlPressed = false,
                altPressed = false,
                shiftPressed = false,
                canDismissLayer = true,
            ),
        )
    }

    @Test
    fun remoteScreenShortcutsCoverZoomReloadAndTypingBarEscape() {
        listOf(
            SpatialKeyboardShortcuts.KEYCODE_PLUS,
            SpatialKeyboardShortcuts.KEYCODE_EQUALS,
            SpatialKeyboardShortcuts.KEYCODE_NUMPAD_ADD,
        ).forEach { code ->
            assertEquals(
                RemoteScreenShortcutAction.ZoomIn,
                SpatialKeyboardShortcuts.resolveRemoteScreen(code, metaPressed = true, ctrlPressed = false, altPressed = false),
            )
        }
        listOf(
            SpatialKeyboardShortcuts.KEYCODE_MINUS,
            SpatialKeyboardShortcuts.KEYCODE_NUMPAD_SUBTRACT,
        ).forEach { code ->
            assertEquals(
                RemoteScreenShortcutAction.ZoomOut,
                SpatialKeyboardShortcuts.resolveRemoteScreen(code, metaPressed = false, ctrlPressed = true, altPressed = false),
            )
        }
        assertEquals(
            RemoteScreenShortcutAction.ZoomReset,
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_0,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
            ),
        )
        assertEquals(
            RemoteScreenShortcutAction.Reload,
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_R,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                typingBarOpen = false,
            ),
        )
        // While typing bar is open, Ctrl+R does NOT hijack remote reload; Meta+R still works
        assertNull(
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_R,
                metaPressed = false,
                ctrlPressed = true,
                altPressed = false,
                typingBarOpen = true,
            ),
        )
        assertEquals(
            RemoteScreenShortcutAction.Reload,
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_R,
                metaPressed = true,
                ctrlPressed = false,
                altPressed = false,
                typingBarOpen = true,
            ),
        )
        assertNull(
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_ESCAPE,
                metaPressed = false,
                ctrlPressed = false,
                altPressed = false,
                typingBarOpen = false,
            ),
        )
        assertEquals(
            RemoteScreenShortcutAction.DismissTopLayer,
            SpatialKeyboardShortcuts.resolveRemoteScreen(
                SpatialKeyboardShortcuts.KEYCODE_ESCAPE,
                metaPressed = false,
                ctrlPressed = false,
                altPressed = false,
                typingBarOpen = true,
            ),
        )
    }

    // -------------------------------------------------------------------------
    // 2. Per-Hub SpatialWorkspacePrefs (Multi-Detached & Desk Preferences)
    // -------------------------------------------------------------------------

    @Test
    fun workspacePrefsIsolateStorageKeysPerHubAndSanitizeSpecialChars() {
        val legacy = SpatialWorkspacePrefs.storageKeyForHub(null)
        val blank = SpatialWorkspacePrefs.storageKeyForHub("   ")
        val hubA = SpatialWorkspacePrefs.storageKeyForHub("hub-studio-01")
        val hubB = SpatialWorkspacePrefs.storageKeyForHub("hub/prod:east@2")

        assertEquals(legacy, blank)
        assertNotEquals(legacy, hubA)
        assertNotEquals(hubA, hubB)
        assertTrue(hubB.matches(Regex("[A-Za-z0-9._-]+")))
    }

    @Test
    fun workspacePrefsRoundTripMultiDetachedBoundAndDeskPreferences() {
        val keys = (1..6).map { SessionKey("mac-1", "agent-$it") }
        val snap = SpatialWorkspaceSnapshot(
            detachedAgentKey = keys.first(),
            remoteScreenMachineId = "mac-1",
            overviewOpen = true,
            detachedAgentKeys = keys,
            sidebarCollapsed = true,
            activeAssistantSessionKey = SessionKey("hub", "main-asst"),
            selectedMachineId = "mac-1",
            agentFilter = AgentQuickFilter.NeedsYou,
        )

        // Bound to MAX_DETACHED_AGENTS (4) with deduplication
        assertEquals(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS, snap.normalizedDetachedKeys.size)
        assertEquals(keys.take(4), snap.normalizedDetachedKeys)

        val encoded = SpatialWorkspacePrefs.encode(snap)
        val decoded = SpatialWorkspacePrefs.decode(encoded)
        assertNotNull(decoded)
        assertEquals(keys.take(4), decoded!!.normalizedDetachedKeys)
        assertEquals("mac-1", decoded.remoteScreenMachineId)
        assertTrue(decoded.overviewOpen)
        assertEquals(true, decoded.sidebarCollapsed)
        assertEquals(SessionKey("hub", "main-asst"), decoded.activeAssistantSessionKey)
        assertEquals("mac-1", decoded.selectedMachineId)
        assertEquals(AgentQuickFilter.NeedsYou, decoded.agentFilter)
    }

    @Test
    fun workspacePrefsResolveAvailableFiltersForeignHubTargetsAndRequiresCompanionTarget() {
        val m1 = Machine(id = "mac-1", name = "Studio", online = true)
        val liveAgent = Session(machineId = "mac-1", sessionId = "ag-1", title = "Build", status = "working")
        val liveAssistant = Session(machineId = "hub", sessionId = "asst-1", title = "Main", assistant = true, status = "idle")
        val liveState = SpatialUiState(
            workspaceMode = WorkspaceMode.Live("https://hub.local", "hub-1", ConnectionState.Online),
            machines = listOf(m1),
            sessions = listOf(liveAgent, liveAssistant),
        )

        // Preference-only snapshot without companion window targets should not surface "Restore workspace"
        val prefsOnly = SpatialWorkspaceSnapshot(sidebarCollapsed = true, agentFilter = AgentQuickFilter.Working)
        assertTrue(prefsOnly.hasAnyPreference)
        assertFalse(prefsOnly.hasCompanionTarget)
        assertNull(SpatialWorkspacePrefs.resolveAvailable(prefsOnly, liveState))

        // Mixed live + foreign-hub targets keep only live targets
        val mixed = SpatialWorkspaceSnapshot(
            detachedAgentKeys = listOf(SessionKey("foreign-mac", "stale"), liveAgent.key),
            remoteScreenMachineId = "foreign-mac",
            overviewOpen = false,
            activeAssistantSessionKey = liveAssistant.key,
            selectedMachineId = "foreign-mac",
            agentFilter = AgentQuickFilter.NeedsYou,
            sidebarCollapsed = true,
        )
        val resolved = SpatialWorkspacePrefs.resolveAvailable(mixed, liveState)
        assertNotNull(resolved)
        assertEquals(listOf(liveAgent.key), resolved!!.normalizedDetachedKeys)
        assertNull(resolved.remoteScreenMachineId)
        assertEquals(liveAssistant.key, resolved.activeAssistantSessionKey)
        assertNull(resolved.selectedMachineId)
        assertEquals(AgentQuickFilter.NeedsYou, resolved.agentFilter)
        assertEquals(true, resolved.sidebarCollapsed)
    }

    // -------------------------------------------------------------------------
    // 3. AgentsPane Computer -> Repo -> Worktree Grouping Policy
    // -------------------------------------------------------------------------

    @Test
    fun agentsGroupingStaysFlatForSingleRepoAndGroupsForMultiRepoWorkspaces() {
        val m1 = Machine(id = "m1", name = "Mac Studio", online = true)
        val m2 = Machine(id = "m2", name = "MacBook Pro", online = true)

        // Single repo with two sessions in the same cwd -> stays flat
        val singleRepoSessions = listOf(
            Session(machineId = "m1", sessionId = "s1", title = "A", cwd = "/code/persona", status = "working"),
            Session(machineId = "m1", sessionId = "s2", title = "B", cwd = "/code/persona", status = "idle"),
        )
        val singleTree = buildAgentTree(listOf(m1), singleRepoSessions)
        assertFalse(SpatialAgentsGrouping.shouldGroupByTree(singleTree))

        // Multi-repo / multi-worktree -> groups cleanly and bubbles NeedsYou first
        val multiSessions = listOf(
            Session(
                machineId = "m1",
                sessionId = "s1",
                title = "Fix diff",
                cwd = "/code/persona-wt-1",
                repoRoot = "/code/persona",
                worktree = "/code/persona-wt-1",
                branch = "feat/wave9",
                status = "blocked",
            ),
            Session(
                machineId = "m1",
                sessionId = "s2",
                title = "Docs update",
                cwd = "/code/docs",
                status = "working",
            ),
            Session(
                machineId = "m2",
                sessionId = "s3",
                title = "Release",
                cwd = "/code/docs",
                status = "idle",
            ),
        )
        val multiTree = buildAgentTree(listOf(m1, m2), multiSessions)
        assertTrue(SpatialAgentsGrouping.shouldGroupByTree(multiTree))
        val sections = SpatialAgentsGrouping.buildSections(multiTree)
        assertEquals(3, sections.size)
        // NeedsYou section comes first and formats repo + worktree(branch) without duplication
        assertEquals("persona · persona-wt-1 (feat/wave9)", sections.first().displayTitle)
        assertEquals(1, sections.first().needsYouCount)
        assertEquals("Mac Studio", sections.first().machineName)
        // When repoLabel == worktreeLabel, displayTitle omits duplication
        assertEquals("docs", sections[1].displayTitle)
        assertEquals(1, sections[1].workingCount)
    }

    // -------------------------------------------------------------------------
    // 4. Quick Switcher Remote Assistant Chat Search Merge
    // -------------------------------------------------------------------------

    @Test
    fun quickSwitcherMergesRemoteChatHitsWithoutDuplicatingLocalAssistantRows() {
        val localMain = Session(machineId = "hub", sessionId = "main", title = "Main", assistant = true, lastText = "Old preview")
        val localEntries = listOf(
            QuickSwitchEntry(
                id = "assistant:${localMain.key.path}",
                title = "Main chat",
                subtitle = "Old preview",
                target = QuickSwitchTarget.AssistantChat(localMain, isMain = true),
                priority = 3,
            ),
        )
        val remoteHits = listOf(
            // Duplicate of localMain with a fresher snippet -> enriches existing row in place
            AssistantSearchResult(
                sessionId = "main",
                machineId = "hub",
                title = "Main",
                main = true,
                hits = listOf(AssistantSearchHit(snippet = "Matched Wave 9 keyboard shortcut spec")),
            ),
            // Archived chat not present locally -> appended as RemoteChatHit
            AssistantSearchResult(
                sessionId = "archived-42",
                machineId = "hub",
                title = "PICO Hardware Notes",
                main = false,
                archived = true,
                updatedAt = "2026-12-01T10:00:00Z",
                hits = listOf(AssistantSearchHit(snippet = "B3110 stereo hand-tracking calibration")),
            ),
            // Duplicate remote hit for archived-42 -> ignored
            AssistantSearchResult(
                sessionId = "archived-42",
                machineId = "hub",
                title = "PICO Hardware Notes",
            ),
            // Malformed hit with blank sessionId -> ignored
            AssistantSearchResult(sessionId = "", machineId = "hub", title = "Invalid"),
        )

        val merged = SpatialQuickSwitcherModel.mergeRemoteChatHits(localEntries, remoteHits, mainChatTitle = "Main chat")
        assertEquals(2, merged.size)
        assertEquals("assistant:${localMain.key.path}", merged[0].id)
        assertEquals("Matched Wave 9 keyboard shortcut spec", merged[0].subtitle)
        assertTrue(merged[1].target is QuickSwitchTarget.RemoteChatHit)
        val remoteTarget = merged[1].target as QuickSwitchTarget.RemoteChatHit
        assertEquals(SessionKey("hub", "archived-42"), remoteTarget.sessionKey)
        assertEquals("PICO Hardware Notes", merged[1].title)
        assertEquals("B3110 stereo hand-tracking calibration", merged[1].subtitle)
    }

    // -------------------------------------------------------------------------
    // 5. Wave 5 Review Token Hardening Invariants
    // -------------------------------------------------------------------------

    @Test
    fun markdownHeadingTokensMaintainClearTypographicHierarchy() {
        assertTrue(SpatialTokens.Heading2FontSize.value > SpatialTokens.Heading5FontSize.value)
        assertTrue(SpatialTokens.NestedListIndent.value > 0f)
    }
}
