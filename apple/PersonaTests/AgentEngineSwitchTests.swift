import Foundation
import Testing
@testable import Persona
import PersonaWire
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

#if canImport(PersonaAgentSwitch)
/// Unit tests for #23393 (Refs #5302) PR 2: running Agent engine switch UI coordination, outbox handoff intent
/// persistence, `engine_history` multi-leg stitching, handoff dividers, and parked-leg redirection.
@MainActor
struct AgentEngineSwitchTests {
    private func decodeSession(_ json: String) throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    private func makeItem(_ seq: Int, id: String? = nil, role: String = "user", text: String = "hello",
                          ts: Date? = Date(timeIntervalSince1970: 1_700_000_000)) -> Item {
        Item(
            id: id ?? "item-\(seq)",
            seq: seq,
            ts: ts,
            role: role,
            kind: .text,
            text: text,
            toolUseID: nil,
            toolName: nil,
            toolInput: nil,
            isError: nil,
            image: nil
        )
    }

    @MainActor
    private final class RequestRecorder {
        var requests: [(path: String, body: [String: JSONValue])] = []
        func record(path: String, body: [String: JSONValue]) {
            requests.append((path, body))
        }
    }

    private func fakeClient(handler: @escaping @Sendable (LocalRequest) async throws -> Data) -> APIClient {
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "test"), transport: handler)
        api.taskWriteRoutes = true
        let write = TaskRouteFeatures([TaskRouteCapabilities.writeRoutesFeature])
        TaskRouteCapabilities.apply(managers: ["assistant": write, "assistant-example": write],
                                    defaultManager: "assistant", to: &api)
        return api
    }

    // MARK: - Session wire decoding & summary preservation

    @Test func sessionDecodesPendingSwitchAndEngineHistoryAndPreservesAcrossSummaries() throws {
        let full = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-codex",
          "title": "Build UI",
          "cwd": "/repo",
          "status": "idle",
          "agent": "codex",
          "launcher": "codex",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "modes": false, "model": false},
          "pending_switch": {"launcher": "claude", "agent": "claude", "model": "opus", "effort": "high", "at": "2026-11-12T10:00:00Z"},
          "engine_history": [{"session_id": "s-claude", "agent": "claude", "until": "2026-11-12T09:00:00Z"}]
        }
        """)
        #expect(full.isCompleteRow)
        #expect(full.pendingSwitch?.launcher == "claude")
        #expect(full.pendingSwitch?.agent == .claude)
        #expect(full.engineHistory?.count == 1)
        #expect(full.engineHistory?.first?.sessionId == SessionID("s-claude"))

        let summary = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-codex",
          "title": "Build UI",
          "cwd": "/repo",
          "status": "working",
          "agent": "codex",
          "waiting": true
        }
        """)
        #expect(!summary.isCompleteRow)
        let merged = summary.preservingDetails(from: full)
        #expect(merged.pendingSwitch == full.pendingSwitch)
        #expect(merged.engineHistory == full.engineHistory)
    }

    @Test func oldHubWithoutEngineSwitchFeatureDisablesSwitchAccess() throws {
        let row = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s1",
          "title": "Chat",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true}
        }
        """)
        #expect(!AgentSwitchAdapter.isEligible(row, hubFeatures: []))
        #expect(AgentSwitchAdapter.isEligible(row, hubFeatures: [SwitchAccess.feature]))
    }

    // MARK: - Outbox backward compatibility & SwitchMessageBody

    @Test func legacyOutboxEntryDecodesWithoutSwitchIntentAndSwitchBodyAddsApplySwitch() throws {
        let legacyJSON = """
        {
          "id": "11111111-1111-1111-1111-111111111111",
          "text": "Continue",
          "images": [],
          "state": {"waiting": {}}
        }
        """
        let decoded = try JSON.decoder.decode(PendingMessage.self, from: Data(legacyJSON.utf8))
        #expect(decoded.switchIntent == nil)
        #expect(decoded.waitsForSwitch == nil)
        #expect(decoded.switchDispatched == nil)
        #expect(AgentSwitchAdapter.decodeIntent(decoded.switchIntent) == nil)

        let body = APIClient.SendBody(text: "Hello", clientMsgID: "msg-1")
        let encoded = try JSON.encoder.encode(SwitchMessageBody(body, applySwitch: true))
        let object = try JSON.decoder.decode([String: JSONValue].self, from: encoded)
        #expect(object["text"] == .string("Hello"))
        #expect(object["client_msg_id"] == .string("msg-1"))
        #expect(object["apply_switch"] == .bool(true))
    }

    // MARK: - Serial coordinator pick, cancel, stale-detail discard, and successor follow

    @Test func coordinatorPickCancelAndSuccessorFollow() async throws {
        let initial = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true}
        }
        """)
        let key = initial.key
        let store = AgentSwitchStore()
        let features: Set<String> = [SwitchAccess.feature]
        let needsRefresh = store.reopen(key, session: initial, hubFeatures: features)
        #expect(!needsRefresh)
        #expect(store.viewState(for: key)?.phase == .idle)

        let recorder = RequestRecorder()
        let api = fakeClient { req in
            let body = req.body.flatMap { try? JSON.decoder.decode([String: JSONValue].self, from: $0) } ?? [:]
            await recorder.record(path: req.path, body: body)
            return Data(#"{"ok":true,"changed":true}"#.utf8)
        }

        let codexLauncher = SwitchLauncher(name: "codex", engine: .codex, defaultModelRowID: "default")
        let scheduledRow = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true},
          "pending_switch": {"launcher": "codex", "agent": "codex", "model": "gpt-5", "at": "2026-11-12T10:00:00Z"}
        }
        """)

        let outcome = await store.pick(
            key: key,
            session: initial,
            hubFeatures: features,
            launcher: codexLauncher,
            model: "gpt-5",
            effort: nil,
            api: api
        ) { target, epoch in
            store.observeDetailRow(scheduledRow, for: target, expectedEpoch: epoch, hubFeatures: features) { _, _ in }
        }
        #expect(outcome == .acknowledged(changed: true))
        #expect(recorder.requests.map(\.path) == ["/api/v1/sessions/m1/s-claude/modes"])
        #expect(recorder.requests.first?.body["launcher"] == .string("codex"))
        #expect(recorder.requests.first?.body["from"] == .string("claude"))
        #expect(recorder.requests.first?.body["model"] == .string("gpt-5"))

        if case .scheduled(let scheduled)? = store.viewState(for: key)?.phase {
            #expect(scheduled.target.engine == .codex)
            #expect(scheduled.recordedAt == "2026-11-12T10:00:00Z")
        } else {
            Issue.record("Expected scheduled phase after pick reconciliation")
        }

        // A stale detail read with an older epoch must be discarded.
        let staleEpoch = store.currentEpoch(for: key) - 1
        store.observeDetailRow(initial, for: key, expectedEpoch: staleEpoch, hubFeatures: features) { _, _ in }
        if case .scheduled? = store.viewState(for: key)?.phase {
            // Still scheduled
        } else {
            Issue.record("Stale detail read should not overwrite scheduled state")
        }

        // Observing a direct successor emits follow and moves to .applied.
        let successor = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-codex",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "codex",
          "launcher": "codex",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true},
          "engine_history": [{"session_id": "s-claude", "agent": "claude", "until": "2026-11-12T10:01:00Z"}]
        }
        """)
        var followedTo: SessionKey?
        store.observeCompleteRows([successor], group: key.group, hubFeatures: features) { _, next in
            followedTo = next
        }
        #expect(followedTo == successor.key)
        if case .applied(let target, let session)? = store.viewState(for: successor.key)?.phase {
            #expect(target.engine == .codex)
            #expect(session.sessionID == SessionID("s-codex"))
        } else {
            Issue.record("Expected applied phase on successor session")
        }
    }

    @Test func coordinatorCancelSendsCurrentLauncherAndEntersCancelledPhase() async throws {
        let scheduled = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true},
          "pending_switch": {"launcher": "codex", "agent": "codex", "at": "2026-11-12T10:00:00Z"}
        }
        """)
        let cleared = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true}
        }
        """)
        let store = AgentSwitchStore()
        let features: Set<String> = [SwitchAccess.feature]
        store.reopen(scheduled.key, session: scheduled, hubFeatures: features)

        let recorder = RequestRecorder()
        let api = fakeClient { req in
            let decoded = req.body.flatMap { try? JSON.decoder.decode([String: JSONValue].self, from: $0) } ?? [:]
            await recorder.record(path: req.path, body: decoded)
            return Data(#"{"ok":true,"changed":true}"#.utf8)
        }
        let ok = await store.cancel(key: scheduled.key, session: scheduled, hubFeatures: features, api: api) { target, epoch in
            store.observeDetailRow(cleared, for: target, expectedEpoch: epoch, hubFeatures: features) { _, _ in }
        }
        #expect(ok)
        #expect(recorder.requests.first?.body["launcher"] == .string("claude"))
        #expect(recorder.requests.first?.body["from"] == .string("claude"))
        if case .cancelled(let target)? = store.viewState(for: scheduled.key)?.phase {
            #expect(target.engine == .codex)
        } else {
            Issue.record("Expected cancelled phase after cancellation")
        }
    }

    // MARK: - Handoff divider parsing & generic context chip replacement

    @Test func recognizedHandoffReplacesGenericContextChipAndSkipsDuplicateModelDivider() {
        let handoffRaw = """
        <persona-context kind="engine-switch" title="Handoff" from="claude" to="codex" model="gpt-5.5" resumed="0">
        ## Summary
        Continue fixing the layout.
        </persona-context>

        Please finish the tests.
        """
        let userRow = UserRowText(handoffRaw)
        #expect(userRow.refs.isEmpty)
        #expect(userRow.shown == "Please finish the tests.")
        let handoff = EngineHandoffExtract.handoff(in: handoffRaw)
        #expect(handoff?.from == .claude)
        #expect(handoff?.to == .codex)
        #expect(handoff?.model == "gpt-5.5")
        #expect(handoff?.resumed == false)

        // Invalid/pasted engine-switch block (same engine) stays an ordinary context ref.
        let pastedRaw = """
        <persona-context kind="engine-switch" title="Handoff" from="claude" to="claude">
        Copied text
        </persona-context>

        Question
        """
        let pastedRow = UserRowText(pastedRaw)
        #expect(pastedRow.refs.count == 1)
        #expect(EngineHandoffExtract.handoff(in: pastedRaw) == nil)

        // Divider insertion places .engineSwitch right above the handoff user message and suppresses duplicate modelChange.
        var a1 = makeItem(2, role: "assistant", text: "from claude")
        a1.model = "claude-opus-5-5"
        var a2 = makeItem(4, role: "assistant", text: "from codex")
        a2.model = "gpt-5.5"
        let items = [makeItem(1, role: "user", text: "start"), a1, makeItem(3, role: "user", text: handoffRaw), a2]
        let blocks = ChatStore.rebuild(items, settled: nil).blocks
        let built = ChatLines(openWork: []).build(blocks, live: nil)
        let marked = ModelChanges.mark(built)
        let withDividers = EngineHandoffExtract.insertDividers(marked, sourceSessionID: "s-codex")

        #expect(withDividers.contains { if case .engineSwitch = $0.content { true } else { false } })
        #expect(!withDividers.contains { if case .modelChange = $0.content { true } else { false } })
    }

    @Test func compactHandoffProjectsSameEngineAndAdditionalRuntimeDividers() throws {
        let raw = """
        <persona-context kind="engine-switch" title="Handoff" from="runtime-a" to="runtime-a" handoff_id="h1" todo_id="t1" from_tier="draft" to_tier="review">
        Continue from the notes.
        </persona-context>

        Finish the task.
        """
        let handoff = try #require(EngineHandoffExtract.handoff(in: raw))
        #expect(handoff.from.rawValue == "runtime-a")
        #expect(handoff.to == handoff.from)
        #expect(handoff.compact?.handoffID == "h1")
        #expect(handoff.compact?.todoID == "t1")
        #expect(handoff.compact?.fromTier == "draft")
        #expect(handoff.compact?.toTier == "review")
        #expect(UserRowText(raw).refs.isEmpty)

        let item = makeItem(1, text: raw)
        let blocks = ChatStore.rebuild([item], settled: nil).blocks
        let lines = ChatLines(openWork: []).build(blocks, live: nil)
        let withDividers = EngineHandoffExtract.insertDividers(lines, sourceSessionID: "session")
        #expect(withDividers.contains { if case .engineSwitch = $0.content { true } else { false } })

        let incomplete = raw.replacingOccurrences(of: " todo_id=\"t1\"", with: "")
        #expect(EngineHandoffExtract.handoff(in: incomplete) == nil)
        #expect(UserRowText(incomplete).refs.count == 1)
    }

    @Test func compactHandoffPreviewsBeforeConfirmingWithTheSameOperation() async throws {
        let requests = RequestRecorder()
        let client = fakeClient { request in
            let body = try JSON.decoder.decode([String: JSONValue].self, from: try #require(request.body))
            await requests.record(path: request.path, body: body)
            #expect(request.method == "POST")
            #expect(request.headers[APIClient.managerHeader] == "assistant-example")
            return Data(#"{"handoff":{"id":"handoff","summary":"Original task","delivery_status":"accepted"}}"#.utf8)
        }.manager("assistant-example")
        let id = UUID()
        let target: TodoHandoffRequest.Target = .role("review", rerun: true)

        let preview = try await client.submitTodoHandoff("todo-example", .init(operationID: id, target: target, preview: true))
        let result = try await client.submitTodoHandoff("todo-example", .init(operationID: id, target: target, preview: false))
        #expect(preview?.summary == "Original task")
        #expect(result?.deliveryStatus == .accepted)
        #expect(requests.requests.count == 2)
        #expect(requests.requests.allSatisfy { $0.path == "/api/v1/tasks/todo-example/handoffs" })
        let previewBody = try #require(requests.requests.first?.body)
        let finalBody = try #require(requests.requests.last?.body)
        #expect(previewBody["preview"] == .bool(true))
        #expect(finalBody["preview"] == nil)
        #expect(finalBody["operation_id"] == previewBody["operation_id"])
        #expect(finalBody["rerun"] == .bool(true))
        #expect(finalBody["tier"] == .string("review"))
    }

    @Test func compactHandoffSourceRequiresTheExpectedTranscriptAndKeepsItsBounds() async throws {
        let rangeData = Data("""
        {"machine_id":"computer","session_id":"source","from_seq":9,"to_seq":42,"history":"original","omitted":true}
        """.utf8)
        let range = try JSON.decoder.decode(HandoffSourceRange.self, from: rangeData)
        let client = fakeClient { request in
            #expect(request.path == "/api/v1/sessions/computer/source/items")
            #expect(request.query == ["from_seq": "9", "through_seq": "28", "history": "original", "lazy_images": "1"])
            return Data("""
            {"history":"original","items":[
                {"id":"before","seq":8,"kind":"text","role":"user","text":"Before"},
                {"id":"in-range","seq":9,"kind":"text","role":"user","text":"Keep"},
                {"id":"after","seq":29,"kind":"text","role":"user","text":"After"}
            ]}
            """.utf8)
        }
        let page = try await client.todoHandoffSource(range, from: range.fromSeq)
        #expect(page.items.map(\.id) == ["in-range"])
        #expect(page.next == 29)

        let changed = fakeClient { _ in Data(#"{"history":"another-transcript","items":[]}"#.utf8) }
        await #expect(throws: APIError.self) {
            try await changed.todoHandoffSource(range, from: range.fromSeq)
        }
    }

    @Test func compactHandoffReadsTheDeliveryReceiptInARefusedLaunch() async throws {
        let id = UUID()
        let client = fakeClient { _ in
            let body = Data("""
            {"error":"The engine did not start.","handoff":{
                "id":"handoff","operation_id":"\(id.uuidString)","summary":"Context",
                "delivery_status":"rejected","delivery_error":"The engine did not start."
            }}
            """.utf8)
            throw APIError(status: 409, message: "The engine did not start.", rawBody: body)
        }
        let target = TodoHandoffRequest.Target.engine("alternate-engine", machine: "computer")
        let reply = try await client.submitTodoHandoff("todo-example", .init(operationID: id, target: target, preview: false))
        #expect(reply?.deliveryStatus == .rejected)
        #expect(reply?.deliveryError == "The engine did not start.")
        await #expect(throws: APIError.self) {
            try await client.submitTodoHandoff("todo-example", .init(operationID: id, target: target, preview: true))
        }
    }

    // MARK: - Multi-leg stitching, unavailable/failed states, and parked-leg routing

    @Test func engineHistoryControllerStitchesLegsHandlesUnavailableAndRedirectsParkedLinks() async throws {
        let active = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-codex",
          "title": "Multi-leg",
          "cwd": "/repo",
          "status": "idle",
          "agent": "codex",
          "launcher": "codex",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true},
          "engine_history": [{"session_id": "s-claude", "agent": "claude", "until": "2026-11-12T09:00:00Z"}]
        }
        """)

        // Parked leg redirects to active session on the same computer.
        let parkedKey = SessionKey(machineID: "m1", sessionID: "s-claude")
        #expect(AgentSwitchAdapter.activeSession(for: parkedKey, listed: [active]) == active.key)
        #expect(AgentSwitchAdapter.activeSession(for: active.key, listed: [active]) == nil)

        // Stitch earlier leg with unavailable response (404 not_found).
        let controller = EngineHistoryController()
        controller.syncScope(key: active.key, history: active.engineHistory)
        let currentItems = [makeItem(1, id: "shared-1", role: "user", text: "codex prompt", ts: JSON.parseDate("2026-11-12T09:05:00Z"))]
        let liveBlocks = ChatStore.rebuild(currentItems, settled: nil).blocks
        let liveLines = ChatLines(openWork: []).build(liveBlocks, live: nil)

        let firstStitch = controller.stitchedLines(
            session: active,
            currentItems: currentItems,
            currentState: .ready(hasMore: false),
            liveLines: liveLines,
            builder: ChatLines(openWork: []),
            liveID: nil,
            streaming: false,
            splitAnswers: false
        )
        #expect(firstStitch.nextWindow?.session.sessionID == SessionID("s-claude"))

        let missingAPI = fakeClient { _ in
            throw APIError(status: 404, message: "not found", fields: ["code": "not_found"])
        }
        if let nextWindow = firstStitch.nextWindow {
            _ = await controller.loadNext(window: nextWindow, machineRef: active.machineRef, api: missingAPI)
        }
        let afterMissing = controller.stitchedLines(
            session: active,
            currentItems: currentItems,
            currentState: .ready(hasMore: false),
            liveLines: liveLines,
            builder: ChatLines(openWork: []),
            liveID: nil,
            streaming: false,
            splitAnswers: false
        )
        #expect(afterMissing.nextWindow == nil)
        #expect(afterMissing.lines.contains {
            if case .engineHistoryNotice(_, .unavailable(let engine)) = $0.content { return engine == .claude }
            return false
        })
    }

    @Test func engineHistoryControllerHandlesFailureRetryAndUniqueRowIdentitiesAcrossSections() async throws {
        let active = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-codex",
          "title": "Multi-leg",
          "cwd": "/repo",
          "status": "idle",
          "agent": "codex",
          "launcher": "codex",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true},
          "engine_history": [{"session_id": "s-claude", "agent": "claude", "until": "2026-11-12T09:00:00Z"}]
        }
        """)
        let controller = EngineHistoryController()
        controller.syncScope(key: active.key, history: active.engineHistory)
        let currentItems = [makeItem(1, id: "shared-1", role: "user", text: "codex prompt", ts: JSON.parseDate("2026-11-12T09:05:00Z"))]
        let liveBlocks = ChatStore.rebuild(currentItems, settled: nil).blocks
        let liveLines = ChatLines(openWork: []).build(liveBlocks, live: nil)

        let first = controller.stitchedLines(
            session: active,
            currentItems: currentItems,
            currentState: .ready(hasMore: false),
            liveLines: liveLines,
            builder: ChatLines(openWork: []),
            liveID: nil,
            streaming: false,
            splitAnswers: false
        )
        let failingAPI = fakeClient { _ in
            throw APIError(status: 502, message: "gateway timeout")
        }
        if let nextWindow = first.nextWindow {
            _ = await controller.loadNext(window: nextWindow, machineRef: active.machineRef, api: failingAPI)
        }
        #expect(controller.isFailed("s-claude"))
        let failedStitch = controller.stitchedLines(
            session: active,
            currentItems: currentItems,
            currentState: .ready(hasMore: false),
            liveLines: liveLines,
            builder: ChatLines(openWork: []),
            liveID: nil,
            streaming: false,
            splitAnswers: false
        )
        #expect(failedStitch.lines.contains {
            if case .engineHistoryNotice(_, .failed(let sid, _, _)) = $0.content { return sid == "s-claude" }
            return false
        })

        // Retry succeeds with an item sharing the same item ID ("shared-1") as the current leg.
        let successAPI = fakeClient { _ in
            Data("""
            {
              "items": [
                {"id": "shared-1", "seq": 1, "ts": "2026-11-12T08:50:00Z", "role": "user", "kind": "text", "text": "claude prompt"}
              ],
              "has_more": false
            }
            """.utf8)
        }
        await controller.retry(sessionID: "s-claude", machineRef: active.machineRef, api: successAPI)
        #expect(!controller.isFailed("s-claude"))
        let recovered = controller.stitchedLines(
            session: active,
            currentItems: currentItems,
            currentState: .ready(hasMore: false),
            liveLines: liveLines,
            builder: ChatLines(openWork: []),
            liveID: nil,
            streaming: false,
            splitAnswers: false
        )
        #expect(recovered.nextWindow == nil)
        let ids = recovered.lines.map(\.id)
        #expect(ids.count == 2)
        #expect(Set(ids).count == 2)
        #expect(ids[0].hasPrefix("eh-0-s-claude/"))
        #expect(ids[1] == "shared-1")
    }

    // MARK: - Recovery after refused retry rotation and uncertain offline drops

    @Test func rotatedSwitchIntentRebindsClientMessageIDAndReleasesSlotOnCompletion() throws {
        let scheduled = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true},
          "pending_switch": {"launcher": "codex", "agent": "codex", "at": "2026-11-12T10:00:00Z"}
        }
        """)
        let store = AgentSwitchStore()
        let features: Set<String> = [SwitchAccess.feature]
        store.reopen(scheduled.key, session: scheduled, hubFeatures: features)

        let firstID = UUID()
        guard case .handoff(let initialIntent) = store.planSend(
            scheduled.key, origin: .ownerComposer, id: firstID, session: scheduled, hubFeatures: features
        ) else {
            Issue.record("Expected initial handoff plan")
            return
        }
        _ = store.beginSend(scheduled.key, intent: initialIntent, session: scheduled, hubFeatures: features)
        // Non-restoring refusal (e.g. input_draft) clears `sending` while the outbox keeps the refused entry.
        _ = store.finishSend(scheduled.key, id: firstID, result: .refused(SwitchFailure(code: "input_draft"), restoreDraft: false))
        #expect(!store.isBusy(for: scheduled.key))

        // Retry rotates the outbox UUID and re-encodes the persisted intent to the new ID.
        let rotatedID = UUID()
        let reboundIntent = initialIntent.rebinding(clientMessageID: ClientMsgID(rotatedID.uuidString))
        #expect(reboundIntent.clientMessageID == ClientMsgID(rotatedID.uuidString))
        #expect(reboundIntent.scheduled == initialIntent.scheduled)

        let begin = store.beginSend(scheduled.key, intent: reboundIntent, session: scheduled, hubFeatures: features)
        #expect(begin == .postHandoff(reboundIntent))
        #expect(store.viewState(for: scheduled.key)?.sending == ClientMsgID(rotatedID.uuidString))

        _ = store.finishSend(scheduled.key, id: rotatedID, result: .accepted(queued: false, waitsOnComputer: false))
        #expect(!store.isBusy(for: scheduled.key))
        #expect(store.viewState(for: scheduled.key)?.sending == nil)
    }

    @Test func uncertainOfflineHandoffLetsOwnerMessageBypassFlushGateAndResume() throws {
        let scheduled = try decodeSession("""
        {
          "machine_id": "m1",
          "session_id": "s-claude",
          "title": "Feature",
          "cwd": "/repo",
          "status": "idle",
          "agent": "claude",
          "launcher": "claude",
          "pane_id": "herdr:1",
          "capabilities": {"read": true, "send": true, "model": true},
          "pending_switch": {"launcher": "codex", "agent": "codex", "at": "2026-11-12T10:00:00Z"}
        }
        """)
        let store = AgentSwitchStore()
        let features: Set<String> = [SwitchAccess.feature]
        store.reopen(scheduled.key, session: scheduled, hubFeatures: features)

        let handoffID = UUID()
        let laterMessageID = UUID()
        guard case .handoff(let intent) = store.planSend(
            scheduled.key, origin: .ownerComposer, id: handoffID, session: scheduled, hubFeatures: features
        ) else {
            Issue.record("Expected handoff plan")
            return
        }
        _ = store.beginSend(scheduled.key, intent: intent, session: scheduled, hubFeatures: features)
        _ = store.finishSend(scheduled.key, id: handoffID, result: .uncertain)

        // Slot stays held for unrelated messages, but the owning waiting handoff message can re-enter flushOutbox.
        #expect(store.isBusy(for: scheduled.key))
        #expect(store.blocksOutboxFlush(for: scheduled.key, firstWaitingID: laterMessageID))
        #expect(store.blocksOutboxFlush(for: scheduled.key, firstWaitingID: nil))
        #expect(!store.blocksOutboxFlush(for: scheduled.key, firstWaitingID: handoffID))
        #expect(store.isResumingSameSend(scheduled.key, intent: intent, session: scheduled, hubFeatures: features))

        // Receipt `done` clears the held slot via noteSendEchoed; explicit user retry clears it via clearUncertainSending.
        store.clearUncertainSending(scheduled.key, id: handoffID)
        #expect(!store.isBusy(for: scheduled.key))
        #expect(!store.blocksOutboxFlush(for: scheduled.key, firstWaitingID: laterMessageID))
    }
}
#endif
