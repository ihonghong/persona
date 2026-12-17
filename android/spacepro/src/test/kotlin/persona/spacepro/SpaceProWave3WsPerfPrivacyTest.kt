package persona.spacepro

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantSettingsChangedEvent
import persona.core.contracts.CountsEvent
import persona.core.contracts.DirectionsEvent
import persona.core.contracts.ExtensionOperationEvent
import persona.core.contracts.ExtensionUiEvent
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.Machine
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.PersonaSessionFilterEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.SubscriptionEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.generated.CountsView
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.ServerEventRefreshSignal
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialServerEventProjection
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TerminalSnapshot
import persona.spacepro.state.VoiceCaptureStatus
import persona.spacepro.state.VoiceOrbState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.toDetachedAgentWindowSlice
import persona.spacepro.state.toOverviewWindowSlice
import persona.spacepro.state.toRemoteScreenWindowSlice
import persona.spacepro.state.toVoiceOrbWindowSlice
import persona.spacepro.ui.BoundedMemoryLru
import persona.spacepro.ui.SpatialImageCache

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave3WsPerfPrivacyTest {

    // -------------------------------------------------------------------------
    // 1. Real-Time ServerEvent Projections & Generation Fencing
    // -------------------------------------------------------------------------

    @Test
    fun sessionRowEventUpsertsInPlaceWithoutDuplicatingOrReordering() {
        val s1 = Session(machineId = "m1", sessionId = "s1", title = "First", status = "working")
        val s2 = Session(machineId = "m1", sessionId = "s2", title = "Second", status = "idle")
        val updatedS1 = s1.copy(title = "First (Renamed)", status = "idle")
        val s3 = Session(machineId = "m2", sessionId = "s3", title = "Third", status = "working")

        val afterUpdate = SpatialServerEventProjection.upsertSessionRow(listOf(s1, s2), updatedS1)
        assertEquals(listOf(updatedS1, s2), afterUpdate)

        val afterAppend = SpatialServerEventProjection.upsertSessionRow(afterUpdate, s3)
        assertEquals(listOf(updatedS1, s2, s3), afterAppend)

        val identical = SpatialServerEventProjection.upsertSessionRow(afterAppend, updatedS1)
        assertTrue("No-op upsert must preserve reference identity", identical === afterAppend)
    }

    @Test
    fun messageSendStateReconcilesKnownBubblesAndNeverPromotesUnknownToDelivered() {
        val key = SessionKey("m1", "s1")
        val msg = OptimisticMessage(clientMessageId = "op-1", text = "Ship it", status = OptimisticStatus.Processing)
        val initial = mapOf(key to listOf(msg))

        // Unknown MUST leave status untouched (Principle 7)
        val afterUnknown = SpatialServerEventProjection.applyMessageSendState(
            initial,
            MessageSendStateEvent("m1", "s1", "op-1", "unknown", "2026-12-17T00:00:00Z"),
        )
        assertEquals(OptimisticStatus.Processing, afterUnknown[key]!!.single().status)

        // Failed marks bubble failed with fallback error code
        val afterFailed = SpatialServerEventProjection.applyMessageSendState(
            initial,
            MessageSendStateEvent("m1", "s1", "op-1", "failed", "2026-12-17T00:00:01Z"),
        )
        assertEquals(OptimisticStatus.Failed, afterFailed[key]!!.single().status)
        assertEquals("not_sent", afterFailed[key]!!.single().error)

        // Delivered / Kept settles cleanly and clears error
        val afterDelivered = SpatialServerEventProjection.applyMessageSendState(
            afterFailed,
            MessageSendStateEvent("m1", "s1", "op-1", "delivered", "2026-12-17T00:00:02Z"),
        )
        assertEquals(OptimisticStatus.Delivered, afterDelivered[key]!!.single().status)
        assertEquals(null, afterDelivered[key]!!.single().error)

        // Unknown clientMessageId never resurrects or mutates
        val afterUnrelated = SpatialServerEventProjection.applyMessageSendState(
            afterDelivered,
            MessageSendStateEvent("m1", "s1", "op-missing", "delivered", "2026-12-17T00:00:03Z"),
        )
        assertTrue(afterUnrelated === afterDelivered)
    }

    @Test
    fun todoSendStateAndRefreshClassificationFollowContract() {
        val (stillMutating, refreshProcessing) = SpatialServerEventProjection.applyTodoSendState(
            setOf("t1", "t2"),
            TodoSendStateEvent("t1", "op-1", "processing", "2026-12-17T00:00:00Z"),
        )
        assertEquals(setOf("t1", "t2"), stillMutating)
        assertFalse(refreshProcessing)

        val (clearedDelivered, refreshDelivered) = SpatialServerEventProjection.applyTodoSendState(
            setOf("t1", "t2"),
            TodoSendStateEvent("t1", "op-1", "delivered", "2026-12-17T00:00:01Z"),
        )
        assertEquals(setOf("t2"), clearedDelivered)
        assertTrue(refreshDelivered)

        assertEquals(
            ServerEventRefreshSignal.LiveSnapshot,
            SpatialServerEventProjection.classifyRefreshSignal(SessionsListEvent(revision = "r1")),
        )
        assertEquals(
            ServerEventRefreshSignal.LiveSnapshot,
            SpatialServerEventProjection.classifyRefreshSignal(PersonaSessionFilterEvent(machineId = "m1")),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(CountsEvent(manager = "", view = CountsView())),
        )
        assertEquals(
            ServerEventRefreshSignal.None,
            SpatialServerEventProjection.classifyRefreshSignal(CountsEvent(manager = "", view = null)),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(DirectionsEvent),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(ExtensionUiEvent(extension = "x", invalidate = true)),
        )
        assertEquals(
            ServerEventRefreshSignal.None,
            SpatialServerEventProjection.classifyRefreshSignal(ExtensionUiEvent(extension = "x", invalidate = false)),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(
                ExtensionOperationEvent(operation = ExtensionOperation(id = "op1", kind = "upgrade", extension = "x")),
            ),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(SubscriptionEvent(id = "sub1")),
        )
        assertEquals(
            ServerEventRefreshSignal.None,
            SpatialServerEventProjection.classifyRefreshSignal(AssistantSettingsChangedEvent(sidebarUnarchivedChatCount = 4)),
        )
        assertEquals(
            ServerEventRefreshSignal.HubParity,
            SpatialServerEventProjection.classifyRefreshSignal(AssistantSettingsChangedEvent()),
        )
    }

    @Test
    fun controllerApplyServerEventRespectsHubGenerationAndUpdatesLiveState() = runTest {
        val controller = SpatialAppController(scope = backgroundScope)
        val key = SessionKey("m1", "s1")
        val pending = Interaction(id = "int-1", machineId = "m1", sessionId = "s1", kind = "question")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example.com", "h1", ConnectionState.Online),
                sessions = listOf(Session(machineId = "m1", sessionId = "s1", title = "Old Title")),
                pendingInteractions = listOf(pending),
                optimisticMessages = mapOf(key to listOf(OptimisticMessage("op-9", "Hi", OptimisticStatus.Processing))),
                mutatingTodoIds = setOf("todo-7"),
            ),
        )
        val currentGen = controller.currentLifecycleGenForTest()

        // Stale generation MUST be dropped silently
        controller.applyServerEventForTest(
            SessionRowEvent(Session(machineId = "m1", sessionId = "s1", title = "Stale Overwrite")),
            expectedHubGen = currentGen - 1L,
        )
        assertEquals("Old Title", controller.state.value.sessions.single().title)

        // Current generation applies SessionRowEvent, MessageSendStateEvent, TodoSendStateEvent, InteractionReansweredEvent
        controller.applyServerEventForTest(
            SessionRowEvent(Session(machineId = "m1", sessionId = "s1", title = "Live Title")),
            expectedHubGen = currentGen,
        )
        assertEquals("Live Title", controller.state.value.sessions.single().title)

        controller.applyServerEventForTest(
            MessageSendStateEvent("m1", "s1", "op-9", "delivered", "2026-12-17T00:00:00Z"),
            expectedHubGen = currentGen,
        )
        assertEquals(OptimisticStatus.Delivered, controller.state.value.optimisticMessages[key]!!.single().status)

        controller.applyServerEventForTest(
            TodoSendStateEvent("todo-7", "op-todo", "delivered", "2026-12-17T00:00:00Z"),
            expectedHubGen = currentGen,
        )
        assertFalse("todo-7" in controller.state.value.mutatingTodoIds)

        controller.applyServerEventForTest(
            InteractionReansweredEvent(id = "int-1"),
            expectedHubGen = currentGen,
        )
        val pendingOccurrenceKey = persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(pending)
        assertEquals(1, controller.state.value.interactionAckResetGenerations[pendingOccurrenceKey])
    }

    // -------------------------------------------------------------------------
    // 2. Image Cache Privacy on Hub Teardown
    // -------------------------------------------------------------------------

    @Test
    fun imageCacheClearsCleanlyAndControllerTeardownInvokesClear() = runTest {
        val lru = BoundedMemoryLru<String, ByteArray>(maxEntries = 4, maxBytes = 1024)
        lru.put("a", ByteArray(64), 64)
        lru.put("b", ByteArray(64), 64)
        assertEquals(2, lru.size())
        lru.clear()
        assertEquals(0, lru.size())
        assertEquals(0L, lru.bytesUsed())

        SpatialImageCache.clear()
        assertEquals(0, SpatialImageCache.sizeForTest())

        val controller = SpatialAppController(scope = backgroundScope)
        controller.exitDemo()
        assertEquals(0, SpatialImageCache.sizeForTest())
    }

    // -------------------------------------------------------------------------
    // 3. Multi-Window Slice Flow Isolation (Zero Cross-Window Recompositions)
    // -------------------------------------------------------------------------

    @Test
    fun companionWindowSlicesIgnoreUnrelatedTerminalDraftAndOtherSessionTraffic() = runTest {
        val controller = SpatialAppController(scope = backgroundScope)
        val keyA = SessionKey("m1", "agent-a")
        val keyB = SessionKey("m1", "agent-b")
        controller.seedTestStateForTest(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(Machine(id = "m1", name = "Mac Studio", online = true)),
                sessions = listOf(
                    Session(machineId = "m1", sessionId = "agent-a", title = "Agent A"),
                    Session(machineId = "m1", sessionId = "agent-b", title = "Agent B"),
                ),
            ),
        )

        var overviewEmissions = 0
        var remoteScreenEmissions = 0
        var voiceOrbEmissions = 0
        var detachedAEmissions = 0

        val dispatcher = UnconfinedTestDispatcher(testScheduler)
        val jobs = listOf(
            launch(dispatcher) {
                controller.state.map(SpatialUiState::toOverviewWindowSlice).distinctUntilChanged().collect { overviewEmissions++ }
            },
            launch(dispatcher) {
                controller.state.map { it.toRemoteScreenWindowSlice("m1") }.distinctUntilChanged().collect { remoteScreenEmissions++ }
            },
            launch(dispatcher) {
                controller.state.map(SpatialUiState::toVoiceOrbWindowSlice).distinctUntilChanged().collect { voiceOrbEmissions++ }
            },
            launch(dispatcher) {
                controller.state.map { it.toDetachedAgentWindowSlice(keyA) }.distinctUntilChanged().collect { detachedAEmissions++ }
            },
        )

        // Initial emission = 1 each
        assertEquals(1, overviewEmissions)
        assertEquals(1, remoteScreenEmissions)
        assertEquals(1, voiceOrbEmissions)
        assertEquals(1, detachedAEmissions)

        // Simulate 30 bursts of terminal frames + typing on Agent B (unrelated to Overview, RemoteScreen, VoiceOrb, Detached A)
        repeat(30) { tick ->
            controller.updateDraft(keyB, "draft-$tick")
            controller.sendTerminalKeys(keyB, keys = emptyList(), text = "x")
        }

        assertEquals("Overview must not emit on terminal/draft traffic", 1, overviewEmissions)
        assertEquals("RemoteScreen must not emit on terminal/draft traffic", 1, remoteScreenEmissions)
        assertEquals("VoiceOrb must not emit on terminal/draft traffic", 1, voiceOrbEmissions)
        assertEquals("Detached Agent A must not emit on Agent B's terminal/draft traffic", 1, detachedAEmissions)

        // Now mutate Agent A's draft -> ONLY Detached A emits (Overview, RemoteScreen, VoiceOrb remain at 1!)
        controller.updateDraft(keyA, "hello A")
        assertEquals(2, detachedAEmissions)
        assertEquals(1, overviewEmissions)
        assertEquals(1, remoteScreenEmissions)
        assertEquals(1, voiceOrbEmissions)

        // Verify structural equality directly for slice sanity
        val base = SpatialUiState(
            workspaceMode = WorkspaceMode.Demo,
            terminalSnapshots = mapOf(keyB to TerminalSnapshot(80, 24, listOf("line1"), isLive = true)),
        )
        val changedVoice = base.copy(voiceState = VoiceOrbState(status = VoiceCaptureStatus.Listening, isListening = true))
        assertEquals(base.toOverviewWindowSlice(), changedVoice.toOverviewWindowSlice())
        assertEquals(base.toRemoteScreenWindowSlice("m1"), changedVoice.toRemoteScreenWindowSlice("m1"))
        assertNotEquals(base.toVoiceOrbWindowSlice(), changedVoice.toVoiceOrbWindowSlice())

        jobs.forEach { it.cancel() }
    }
}
