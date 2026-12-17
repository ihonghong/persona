package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SubwindowMode
import persona.spacepro.state.SubwindowTab
import persona.spacepro.state.WorkspaceMode

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave8CoordinatorInvariantsTest {

    @Test
    fun searchOpenedArchivedAssistantSessionSurvivesSnapshotsAndSessionsEventsUntilAuthoritativeRow() = runTest {
        val controller = SpatialAppController(TestScope(StandardTestDispatcher(testScheduler)))
        val main = Session(machineId = "hub", sessionId = "main", title = "Main", assistant = true, status = "idle")
        val archivedKey = SessionKey("hub", "archived-99")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.local", "hub-1", ConnectionState.Online),
                sessions = listOf(main),
                mainAssistantSessionId = "main",
                selectedAssistantSessionKey = main.key,
            ),
        )

        // Open an archived/unlisted session returned by Quick Switcher chat search
        controller.openAssistantSearchResult(
            sessionKey = archivedKey,
            title = "Archived Design Doc",
            updatedAt = "2026-12-01T10:00:00Z",
        )
        assertEquals(archivedKey, controller.state.value.activeAssistantSession?.key)
        assertEquals("Archived Design Doc", controller.state.value.activeAssistantSession?.title)

        // SessionsEvent for a DIFFERENT machine MUST NOT evict the preserved stub before the next full snapshot
        val otherAgent = Session(machineId = "mac-other", sessionId = "ag-1", title = "Build", status = "working")
        controller.applyServerEventForTest(SessionsEvent(machineId = "mac-other", sessions = listOf(otherAgent)))
        assertEquals(archivedKey, controller.state.value.activeAssistantSession?.key)

        // Subsequent SessionsEvent for machine "hub" omits the archived row -> stub MUST survive
        controller.applyServerEventForTest(SessionsEvent(machineId = "hub", sessions = listOf(main)))
        assertEquals(archivedKey, controller.state.value.activeAssistantSession?.key)
        assertTrue(controller.state.value.sessions.any { it.key == archivedKey })

        // Full snapshot reconciliation also omits the archived row -> stub MUST still survive
        controller.reconcileLiveSnapshotForTest(sessions = listOf(main, otherAgent), mainAssistantId = "main")
        assertEquals(archivedKey, controller.state.value.activeAssistantSession?.key)

        // Once the Hub delivers an authoritative row for the same key, the real row replaces the stub
        val authoritative = Session(
            machineId = "hub",
            sessionId = "archived-99",
            title = "Authoritative Archived Title",
            assistant = true,
            status = "working",
        )
        controller.applyServerEventForTest(SessionRowEvent(session = authoritative))
        assertEquals("Authoritative Archived Title", controller.state.value.activeAssistantSession?.title)
        assertEquals(1, controller.state.value.sessions.count { it.key == archivedKey })
    }

    @Test
    fun messageSendCoordinatorReusesOpIdAcrossNoReceiptAndClearsOnAcceptedOrTeardown() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val key = SessionKey("mac-1", "s-1")
        val recordedRequests = mutableListOf<MessageRequest>()
        var nextResult: MessageTransportResult = MessageTransportResult.NoReceipt

        val fakeTransport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest): MessageTransportResult {
                recordedRequests += request
                return nextResult
            }
        }
        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-1", "gen-1"),
            transport = fakeTransport,
            composer = null,
            sessions = listOf(Session(machineId = "mac-1", sessionId = "s-1", title = "Agent", status = "idle")),
        )

        // First send hits NoReceipt -> draft restored, retryOpId retained
        assertEquals(SpatialAppController.SubmitResult.Sent, controller.submitMessage(key, "run tests"))
        scope.advanceUntilIdle()
        assertEquals(1, recordedRequests.size)
        assertEquals("run tests", controller.state.value.drafts[key])
        assertEquals(1, controller.retryOpIdCountForTest())
        assertEquals(OptimisticStatus.Failed, controller.state.value.optimisticMessages[key]?.last()?.status)

        // Retry identical draft -> MUST reuse exact same opId/clientMessageId
        nextResult = MessageTransportResult.Accepted
        assertEquals(SpatialAppController.SubmitResult.Sent, controller.submitMessage(key, "run tests"))
        scope.advanceUntilIdle()
        assertEquals(2, recordedRequests.size)
        assertEquals(recordedRequests[0].opId, recordedRequests[1].opId)
        assertEquals(recordedRequests[0].clientMessageId, recordedRequests[1].clientMessageId)
        assertEquals(0, controller.retryOpIdCountForTest())
        assertEquals(OptimisticStatus.Delivered, controller.state.value.optimisticMessages[key]?.last()?.status)

        // Quick prompt must NOT clobber an active composer retryOpId
        nextResult = MessageTransportResult.NotSent
        assertEquals(SpatialAppController.SubmitResult.Sent, controller.submitMessage(key, "careful draft"))
        scope.advanceUntilIdle()
        val savedOpId = recordedRequests.last().opId
        assertEquals(1, controller.retryOpIdCountForTest())

        nextResult = MessageTransportResult.Accepted
        controller.sendQuickPrompt(key, "status?")
        scope.advanceUntilIdle()
        assertNotNull(savedOpId)
        assertEquals(1, controller.retryOpIdCountForTest())
    }

    @Test
    fun staleLifecycleGenerationServerEventsAreRejectedCleanly() = runTest {
        val controller = SpatialAppController(TestScope(StandardTestDispatcher(testScheduler)))
        val initialGen = controller.currentLifecycleGenForTest()
        val liveMachine = Machine(id = "m-live", name = "Mac Studio", online = true)
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.local", "hub-1", ConnectionState.Online),
                machines = listOf(liveMachine),
            ),
        )

        // Stale generation event MUST be ignored
        val staleMachine = Machine(id = "m-stale", name = "Stale Box", online = false)
        controller.applyServerEventForTest(
            event = MachinesEvent(machines = listOf(staleMachine)),
            expectedHubGen = initialGen + 99L,
        )
        assertEquals(listOf(liveMachine), controller.state.value.machines)

        // Current generation event applies cleanly
        val updatedMachine = Machine(id = "m-new", name = "MacBook Pro", online = true)
        controller.applyServerEventForTest(
            event = MachinesEvent(machines = listOf(updatedMachine)),
            expectedHubGen = initialGen,
        )
        assertEquals(listOf(updatedMachine), controller.state.value.machines)
    }

    @Test
    fun detachedWindowReferenceCountingPreservesSubscriptionsUntilFinalWindowCloses() = runTest {
        val controller = SpatialAppController(TestScope(StandardTestDispatcher(testScheduler)))
        val key = SessionKey("mac-1", "agent-1")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                subwindowMode = SubwindowMode.None,
            ),
            activeTerminals = setOf(key),
        )

        controller.attachDetachedAgentWindow(key)
        controller.attachDetachedAgentWindow(key)
        assertTrue(key in controller.subscribedSessionsSnapshot())
        assertTrue(key in controller.activeTerminalSessionsSnapshot())

        // Closing first of two windows MUST keep both session and terminal subscriptions active
        controller.detachAgentWindow(key)
        assertTrue(key in controller.subscribedSessionsSnapshot())
        assertTrue(key in controller.activeTerminalSessionsSnapshot())

        // Closing final window drops both cleanly
        controller.detachAgentWindow(key)
        assertFalse(key in controller.subscribedSessionsSnapshot())
        assertFalse(key in controller.activeTerminalSessionsSnapshot())

        // Opening inspector terminal tab and switching to Chat drops terminal while keeping session subscribed
        controller.openAgentInSubwindow(key, SubwindowTab.Terminal)
        controller.seedTestStateForTest(
            controller.state.value,
            subscribed = setOf(key),
            activeTerminals = setOf(key),
        )
        controller.switchSubwindowTab(SubwindowTab.Chat)
        assertTrue(key in controller.subscribedSessionsSnapshot())
        assertFalse(key in controller.activeTerminalSessionsSnapshot())
    }
}
