package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TurnDuration
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.SocketHello
import java.time.Instant

@OptIn(ExperimentalCoroutinesApi::class)
class WithdrawnOutboxSettlementTest {
    private val key = SessionKey("computer", "chat")
    private val at = Instant.parse("2026-12-13T10:00:00Z")
    private val idleRow = Session(key.machineId, key.sessionId, status = "idle", state = "idle")

    @Test fun withdrawnItemSettlesSendingOutboxAndClosesReceiptWithoutFailedBubble() = runTest {
        val connection = FakeConnection().apply {
            lastHello = Hello(hubId = "hub", features = listOf("message_send_state"), messageSendState = 1)
            currentHello.value = SocketHello(1, lastHello!!)
        }
        val sessions = MutableStateFlow(listOf(idleRow))
        val http = CompletableDeferred<MessageTransportResult>()
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = http.await()
        }
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(HubScope("hub", "gen"), store, transport, backgroundScope) { at.toEpochMilli() }
        sender.connectSendReceipts(connection, sessions)

        sender.send(key, "Interrupt me before reply", "msg-withdrawn-1")
        runCurrent()
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-withdrawn-1", "processing", at.toString(), socketGeneration = 1),
        )
        runCurrent()
        assertEquals(OutboxState.Sending, store.state("msg-withdrawn-1"))
        assertTrue(sender.sendReceipts.value.any { it.clientMessageId == "msg-withdrawn-1" && it.processing })

        // Withdrawn transcript item arrives with matching client_msg_id (even uppercase UUID casing).
        sender.observeTranscript(
            key,
            listOf(
                Item(
                    id = "u1#0",
                    seq = 1,
                    role = "user",
                    kind = "text",
                    text = "Interrupt me before reply",
                    clientMsgId = "MSG-WITHDRAWN-1",
                    withdrawn = true,
                    ts = at.toString(),
                ),
            ),
        )
        runCurrent()

        // Outbox settled to Shown (not Sending, not Refused) and receipt closed immediately.
        assertEquals(OutboxState.Shown, store.state("msg-withdrawn-1"))
        assertTrue(sender.outbox.value.isEmpty())
        assertTrue(sender.sendReceipts.value.isEmpty())

        // Even if the in-flight HTTP call later returns a failure and a late socket receipt arrives,
        // no failed bubble or processing receipt may resurrect.
        http.complete(MessageTransportResult.HubError(code = "internal", delivered = "none", error = "boom"))
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-withdrawn-1", "failed", at.plusSeconds(1).toString(), socketGeneration = 1),
        )
        runCurrent()
        assertEquals(OutboxState.Shown, store.state("msg-withdrawn-1"))
        assertTrue(sender.outbox.value.isEmpty())
        assertTrue(sender.sendReceipts.value.isEmpty())
        sender.close()
    }

    @Test fun withdrawnItemSettlesQueuedOrRefusedEntryWithSameClientMsgId() = runTest {
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(false)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.NotSent
        }
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(HubScope("hub", "gen"), store, transport, backgroundScope) { at.toEpochMilli() }
        sender.send(key, "Queued send", "msg-queued-w")
        runCurrent()
        assertEquals(1, sender.outbox.value.size)

        sender.observeTranscript(
            key,
            listOf(
                Item(
                    id = "u2#0",
                    seq = 2,
                    role = "user",
                    kind = "text",
                    text = "Queued send",
                    clientMsgId = "msg-queued-w",
                    withdrawn = true,
                    ts = at.toString(),
                ),
            ),
        )
        runCurrent()
        assertEquals(OutboxState.Shown, store.state("msg-queued-w"))
        assertTrue(sender.outbox.value.isEmpty())
        sender.close()
    }

    @Test fun withdrawnQueuedIdOnSessionSettlesOutboxAndClosesReceipt() = runTest {
        val connection = FakeConnection().apply {
            lastHello = Hello(hubId = "hub", features = listOf("message_send_state"), messageSendState = 1)
            currentHello.value = SocketHello(1, lastHello!!)
        }
        val workingRow = Session(key.machineId, key.sessionId, status = "working", state = "working", queued = listOf("Delete me in Codex"))
        val sessions = MutableStateFlow(listOf(workingRow))
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
        }
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(HubScope("hub", "gen"), store, transport, backgroundScope) { at.toEpochMilli() }
        sender.connectSendReceipts(connection, sessions)

        sender.send(key, "Delete me in Codex", "msg-codex-queued-del")
        runCurrent()
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-codex-queued-del", "processing", at.toString(), socketGeneration = 1),
        )
        runCurrent()
        assertEquals(OutboxState.Sent, store.state("msg-codex-queued-del"))
        assertTrue(sender.outbox.value.any { it.clientMessageId == "msg-codex-queued-del" })
        assertTrue(sender.sendReceipts.value.any { it.clientMessageId == "msg-codex-queued-del" && it.processing })

        // User deletes the queued message inside Codex App; node reports it via withdrawn_queued_ids.
        sessions.value = listOf(
            workingRow.copy(queued = emptyList(), withdrawnQueuedIds = listOf("MSG-CODEX-QUEUED-DEL")),
        )
        runCurrent()

        assertEquals(OutboxState.Shown, store.state("msg-codex-queued-del"))
        assertTrue(sender.outbox.value.isEmpty())
        assertTrue(sender.sendReceipts.value.isEmpty())

        // A late socket frame must never reopen the receipt.
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-codex-queued-del", "processing", at.plusSeconds(1).toString(), socketGeneration = 1),
        )
        runCurrent()
        assertTrue(sender.sendReceipts.value.isEmpty())
        sender.close()
    }

    @Test fun repeatedSessionPushesWithSameWithdrawnIdsDoNotRereadOutboxStore() = runTest {
        val connection = FakeConnection().apply {
            lastHello = Hello(hubId = "hub", features = listOf("message_send_state"), messageSendState = 1)
            currentHello.value = SocketHello(1, lastHello!!)
        }
        val workingRow = Session(key.machineId, key.sessionId, status = "working", state = "working")
        val sessions = MutableStateFlow(listOf(workingRow))
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
        }
        val delegate = MemoryOutboxStore()
        var entriesCollections = 0
        val countingStore = object : OutboxStore by delegate {
            override val entries: Flow<List<OutboxEntry>> = delegate.entries.onStart { entriesCollections++ }
        }
        val sender = OutboxMessageSender(HubScope("hub", "gen"), countingStore, transport, backgroundScope) { at.toEpochMilli() }
        sender.connectSendReceipts(connection, sessions)

        sender.send(key, "First queued", "msg-dedup-1")
        sender.send(key, "Second queued", "msg-dedup-2")
        runCurrent()
        val baselineReads = entriesCollections

        // First push mentioning msg-dedup-1 reads the store and settles it.
        sessions.value = listOf(workingRow.copy(withdrawnQueuedIds = listOf("MSG-DEDUP-1")))
        runCurrent()
        assertEquals(OutboxState.Shown, delegate.state("msg-dedup-1"))
        assertEquals(OutboxState.Sent, delegate.state("msg-dedup-2"))
        val afterFirstSettle = entriesCollections
        assertTrue(afterFirstSettle > baselineReads)

        // Subsequent pushes carrying the same (or re-cased / unrelated-session) withdrawn IDs must short-circuit.
        sessions.value = listOf(workingRow.copy(status = "idle", state = "idle", withdrawnQueuedIds = listOf("msg-dedup-1")))
        runCurrent()
        sessions.value = listOf(
            workingRow.copy(status = "working", state = "working", withdrawnQueuedIds = listOf(" msg-dedup-1 ")),
            Session("computer", "other-chat", status = "idle", state = "idle"),
        )
        runCurrent()
        assertEquals(afterFirstSettle, entriesCollections)

        // A withdrawn ID from another device (absent locally) checks the store exactly once, then short-circuits.
        sessions.value = listOf(workingRow.copy(withdrawnQueuedIds = listOf("msg-dedup-1", "msg-other-device")))
        runCurrent()
        assertEquals(afterFirstSettle + 1, entriesCollections)
        sessions.value = listOf(workingRow.copy(status = "idle", state = "idle", withdrawnQueuedIds = listOf("msg-dedup-1", "msg-other-device")))
        runCurrent()
        assertEquals(afterFirstSettle + 1, entriesCollections)

        // A genuinely new local withdrawn ID settles msg-dedup-2, and shrinking the list afterwards does not re-read.
        sessions.value = listOf(workingRow.copy(withdrawnQueuedIds = listOf("msg-dedup-1", "msg-dedup-2")))
        runCurrent()
        assertEquals(OutboxState.Shown, delegate.state("msg-dedup-2"))
        val afterSecondSettle = entriesCollections
        assertTrue(afterSecondSettle > afterFirstSettle + 1)

        sessions.value = listOf(workingRow.copy(withdrawnQueuedIds = listOf("msg-dedup-2")))
        runCurrent()
        assertEquals(afterSecondSettle, entriesCollections)
        sender.close()
    }

    @Test fun withdrawnItemDoesNotStartRecordedTurn() {
        val withdrawnUser = Item("u1#0", 1, role = "user", kind = "text", text = "Withdrawn", withdrawn = true)
        assertFalse(withdrawnUser.startsRecordedTurn)
        val duration = Item(
            id = "d1",
            seq = 2,
            role = "system",
            kind = "turn_duration",
            turnDuration = TurnDuration(durationMs = 5_000L, source = "claude_turn_duration", parentUuid = "u1"),
        )
        assertTrue(recordedTurnDurations(listOf(withdrawnUser, duration)).isEmpty())
    }
}
