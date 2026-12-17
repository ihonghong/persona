#if os(iOS)
import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct InboxDestinationTests {
    private static let item = #""id":"mail:x","source":"mail","kind":"mail","account":"a","account_name":"Team","title":"Review","preview":"","version":"v1","count":1"#
    private static let page = "{" + item + #"""
    ,"handoff":{"targets":[],"more":14,"conversations":[
      {"machine_id":"a","session_id":"chat","title":"Sleep","active_at":"2026-11-14T10:00:00Z"},
      {"machine_id":"b","session_id":"chat","title":"Same id","active_at":"2026-11-15T10:00:00Z"}]},
      "handoff_unavailable":[{"machine_id":"b","session_id":"chat","title":"Same id","reason":"stopped"},
      {"machine_id":"a","session_id":"old","title":"Archive","reason":"archived"},
      {"machine_id":"a","session_id":"view","title":"Locked","reason":"read_only"}]}
    """#
    private static let path = "/api/v1/inbox/mail:x"
    private static let queue = path + "/handoff/queue"
    private let key = SessionKey(machineID: "a", sessionID: "chat")

    private func machine() throws -> Machine {
        try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"a","name":"Laptop","kind":"mac","online":true}"#.utf8))
    }

    private func model(_ hub: FakeHub) throws -> AppModel {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let app = AppModel(stateFolder: folder)
        app.forgetRestoredForTests()
        app.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        app.connectOnly(.demo)
        app.replaceMachines("", [try machine()])
        return app
    }

    private func detail() throws -> InboxHandOffPage {
        try JSON.decoder.decode(InboxHandOffPage.self, from: Data(Self.page.utf8))
    }

    @Test func conversationOrderSearchAndBlockedDuplicates() throws {
        let page = try detail()
        let rows = page.chats(group: "", pins: ["view", "old"])
        #expect(rows.map(\.id.path) == ["a/view", "a/old", "a/chat", "b/chat"])
        #expect(rows.map(\.reason) == ["read_only", "archived", nil, "stopped"])
        #expect(InboxDestination.listed(rows, more: false).map(\.id.path) == ["a/view", "a/old", "a/chat"])
        #expect(InboxDestination.listed(rows, more: true, query: "same").first?.reason == "stopped")
        let answer = try JSON.decoder.decode(AssistantSearchAnswer.self, from: Data(#"""
        {"partial":false,"results":[
        {"machine_id":"a","session_id":"chat","title":"Sleep","hits":[{"item_id":"1","seq":1,"role":"user","snippet":"needle","ranges":[[0,6]]}]},
        {"machine_id":"c","session_id":"chat","title":"Not offered","hits":[]}]}
        """#.utf8))
        let matches = InboxDestination.listed(rows, more: true, query: "needle", chats: answer)
        #expect(matches.map(\.id) == [key])
        #expect(matches.first?.hit?.snippet == "needle")
        #expect(InboxHandOffModel.Target(stored: "conversation:a/chat") == .conversation(key))
    }

    @Test func orthogonalPinsFollowSidebarReordersAcrossTheFiveRowBoundary() async throws {
        let hub = FakeHub(), app = try model(hub)
        var state = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(#"""
        {"machine_id":"a","launcher":"claude","cwd":"/","conversations":[],
         "main":"main","background_supervisor":"background","leaders":["lead","p2"],
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true}
        """#.utf8))
        let order = ["p4", "p2", "p6", "p1", "p5", "p3"]
        let saved = ["main", "background", ""] + order + ["p4"]
        state.pinnedConversations = saved.map { .init(conversationId: $0, machineId: "a") }
        app.assistantSettingsSaved(state)
        let route = InboxHandOffRoute(item: try detail().item, model: app)
        let pins = try await route.chatPins()
        #expect(pins == order)
        #expect(pins == app.pinnedConversationIDs)
        let ids = ["lead", "recent"] + order + ["p2"]
        let rows = ids.enumerated().map { index, id in
            InboxDestination(id: SessionKey(machineID: "a", sessionID: id), title: id,
                             active: Date(timeIntervalSince1970: Double(100 - index)))
        }
        let sorted = InboxDestination.ordered(rows, pins: pins, pinID: { $0.sessionID })
        #expect(InboxDestination.listed(sorted, more: false).map(\.title) == Array(order.prefix(5)))
        #expect(InboxDestination.listed(sorted, more: true).map(\.title) == ["p3", "lead", "recent"])
        #expect(sorted.first { $0.title == "lead" }?.pinned == false)
        let reordered = ["p3", "p5", "p1", "p6", "p2", "p4"]
        state.pinnedConversations = reordered.map { .init(conversationId: $0, machineId: "a") }
        app.assistantSettingsSaved(state)
        let moved = try await route.chatPins()
        #expect(moved == reordered)
        let after = InboxDestination.ordered(rows, pins: moved, pinID: { $0.sessionID })
        #expect(InboxDestination.listed(after, more: true).map(\.title) == ["p4", "lead", "recent"])
        let agents = InboxDestination.ordered(rows, pins: ["a/recent"], pinID: AppModel.pinKey(session:))
        #expect(agents.filter(\.pinned).map(\.title) == ["recent"])
    }

    @Test func otherAssistantUsesItsOwnPinsAndLegacyDirections() async throws {
        let hub = FakeHub(), app = try model(hub)
        app.managerRosters[""] = ManagerRoster(managers: [
            HubManager(id: "home", name: "Home", online: true), HubManager(id: "work", name: "Work", online: true)
        ], defaultID: "home")
        let legacy = #"{"machine_id":"a","launcher":"claude","cwd":"/","conversations":[],"leaders":["home-lead"]}"#
        app.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(legacy.utf8)))
        var item = try detail().item
        let home = InboxHandOffRoute(item: item, model: app)
        let homePins = try await home.chatPins()
        #expect(homePins == ["home-lead"])
        item.manager = "work"
        let work = InboxHandOffRoute(item: item, model: app)
        let path = "/api/v1/assistant"
        let state = #"""
        {"manager":"work","machine_id":"a","launcher":"claude","cwd":"/","conversations":[],
         "main":"main","background_supervisor":"bg","leaders":["main","lead","lead",""],
         "conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[{"conversation_id":"two"},{"conversation_id":"main"},{"conversation_id":"one"},
                                 {"conversation_id":"bg"},{"conversation_id":"two"}]}
        """#
        hub.on("GET", path, json: state)
        let pins = try await work.chatPins()
        #expect(pins == ["two", "one"])
        hub.on("GET", path, json: state.replacingOccurrences(of: #","conversation_pins_orthogonal":true"#, with: ""))
        let mixed = try await work.chatPins()
        #expect(mixed == ["lead", "two", "one"])
        let reads = hub.sent("GET", path)
        #expect(reads.count == 2)
        #expect(reads.allSatisfy { $0.headers["X-Persona-Manager"] == "work" })
    }

    @Test func olderManagerCanOfferAgentsWithoutConversationOrAvailabilityFields() throws {
        let body = "{" + Self.item + #","handoff":{"targets":[{"machine_id":"a","session_id":"chat"}],"more":0}}"#
        let page = try JSON.decoder.decode(InboxHandOffPage.self, from: Data(body.utf8))
        #expect(page.chats(group: "", pins: ["chat"]).isEmpty)
        #expect(page.unavailable.isEmpty)
        #expect(page.offers.permits(key))
        #expect(!page.offers.permits(SessionKey(machineID: "b", sessionID: "chat")))
    }

    @Test func allPagesPinsAndMoreIncludeTheThirteenthAgent() async throws {
        let hub = FakeHub()
        var api = hub.client
        api.sessionList = true
        hub.on("GET", "/api/v1/sessions") { req in
            let first = req.query["cursor"] == nil
            let list = (first ? 1...12 : 13...15).map { n in
                #"{"machine_id":"a","session_id":"s\#(n)","title":"Row \#(n)","cwd":"/","status":"idle","state":"idle"}"#
            }.joined(separator: ",")
            return Data(#"{"sessions":[\#(list)],"has_more":\#(first),"next_cursor":"two"}"#.utf8)
        }
        let rows = try await api.handOffAgents()
        #expect(hub.requests.map { $0.query["cursor"] } == [nil, "two"])
        let device = try machine(), page = try detail()
        let choices = rows.enumerated().compactMap { i, s -> InboxDestination? in
            var s = s
            s.updatedAt = Date(timeIntervalSince1970: Double(i))
            return InboxDestination.agent(s, machine: device, owner: "", defaultID: nil, offers: page.offers)
        }
        let sorted = InboxDestination.ordered(choices, pins: ["a/s2", "a/s1"], pinID: AppModel.pinKey(session:))
        let first = InboxDestination.listed(sorted, more: false)
        let rest = InboxDestination.listed(sorted, more: true)
        #expect(first.map(\.id.sessionID) == ["s2", "s1", "s15", "s14", "s13"])
        #expect(rest.count == 10 && rest.first?.id.sessionID == "s12")
        #expect(InboxDestination.listed(sorted, more: true, query: "Row 13").first?.id.sessionID == "s13")
        #expect(InboxDestination.listed(sorted, more: true, query: "needle", agents: [first[0].id]).count == 1)
    }

    @Test func readPermissionAndExplicitStopAreIndependentOfRest() throws {
        var machine = try machine()
        let page = try detail()
        func candidate(_ capabilities: String, _ extra: String = "") throws -> InboxDestination? {
            let data = Data(#"{"machine_id":"a","session_id":"s","title":"Test","cwd":"/","status":"idle","state":"idle","capabilities":{\#(capabilities)}\#(extra)}"#.utf8)
            let s = try JSON.decoder.decode(Session.self, from: data)
            return InboxDestination.agent(s, machine: machine, owner: "home", defaultID: "home", offers: page.offers)
        }
        let ok = #""read":true,"send":true"#
        #expect(try candidate(#""read":false,"send":true"#) == nil)
        #expect(try candidate(ok, #","manager":"work""#) == nil)
        #expect(try candidate(ok, #","hidden_by_directory":true"#) == nil)
        #expect(try candidate(ok, #","archived":true"#)?.reason == "archived")
        #expect(try candidate(#""read":true,"send":false"#)?.reason == "read_only")
        #expect(try candidate(ok, #","turn_error_kind":"stopped""#)?.reason == "stopped")
        #expect(try candidate(ok, #","read_only_reason":"agent_stopped""#)?.reason == "stopped")
        for cause in ["user", "exit", "compact_failed", "resume_failed"] {
            #expect(try candidate(ok + #","stop_cause":"\#(cause)""#)?.reason == "stopped")
        }
        for cause in ["idle", "restart"] {
            let live = try #require(try candidate(ok + #","stop_cause":"\#(cause)""#, #","turn_error_kind":"interrupted""#))
            #expect(live.reason == nil)
        }
        machine.manager = "work"
        #expect(try candidate(ok) == nil)
    }

    @Test func queuedConversationRechecksBeforePostingAndNeverRedirects() async throws {
        let hub = FakeHub(), page = try detail()
        var item = page.item
        item.manager = "work"
        let app = try model(hub)
        let m = InboxHandOffModel.live(item, model: app)
        m.choose(.conversation(key), title: "Sleep", bar: false)
        #expect(hub.sent("POST", Self.queue).isEmpty && m.queued == nil)
        m.queue(ask: "Keep me", after: .seconds(60))
        m.choose(.main, bar: false)
        #expect(m.target == .conversation(key))
        hub.on("GET", Self.path, json: Self.page.replacingOccurrences(of: #""a","session_id":"chat""#, with: #""c","session_id":"chat""#))
        #expect(!(await m.sendQueued()))
        hub.on("GET", Self.path, json: String(Self.page.dropLast()) + #","manager":"home"}"#)
        #expect(!(await m.send(ask: "Keep me")))
        hub.on("GET", Self.path) { _ in throw URLError(.notConnectedToInternet) }
        #expect(!(await m.send(ask: "Keep me")))
        #expect(m.lastAsk == "Keep me" && m.sent == nil)
        #expect(hub.requests.filter { $0.method == "POST" }.isEmpty)
        let reads = hub.sent("GET", Self.path)
        #expect(reads.count == 3)
        #expect(reads.allSatisfy { $0.query["handoff_resume"] == "1" && $0.query["handoff_conversations"] == "all" &&
            $0.headers["X-Persona-Manager"] == "work" })
        m.choose(.newChat, bar: false)
        #expect(m.lastAsk == nil && m.error == nil && m.target == .newChat)
    }

    @Test func restoringOutsideThePreviewNeverSendsAndAReadFailureBlocksSubmission() async throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let hub = FakeHub(), page = try detail()
        let app = try model(hub)
        app.hub?.received(HubHello(features: ["sessions_list", "sessions_lookup"]))
        var item = page.item
        item.mutes = [.init(tag: "sender", value: "inbox", name: "Inbox")]
        let source = try #require(InboxHandOffMemory.key(item))
        let memory = InboxHandOffMemory(group: "", defaults: defaults)
        memory.remember(source, target: .agent(key))
        hub.on("GET", Self.path, json: Self.page)
        hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{"machine_id":"a","session_id":"chat","title":"Older","cwd":"/","status":"idle","state":"idle"}]}"#)
        let m = InboxHandOffModel.live(item, model: app)
        await m.restore(bar: true, defaults: defaults)
        #expect(m.selectionReady && m.lastTime && m.target == .agent(key))
        #expect(m.selectionTitle == "Older" && m.queued == nil)
        hub.on("GET", "/api/v1/sessions") { _ in throw URLError(.timedOut) }
        let failed = InboxHandOffModel.live(item, model: app)
        await failed.restore(bar: false, defaults: defaults)
        #expect(!failed.selectionReady && failed.error != nil)
        failed.queue(ask: "Do not redirect")
        #expect(failed.queued == nil)
        #expect(!(await failed.send(ask: "Do not redirect")))
        failed.choose(.main, bar: false)
        #expect(failed.canSubmit && failed.error == nil)
        #expect(hub.requests.allSatisfy { $0.method == "GET" })
    }

    @Test func corruptMemoryDoesNotAuthorizeMainChat() async throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(Data("bad".utf8), forKey: InboxHandOffMemory.base)
        let hub = FakeHub(), page = try detail()
        let m = InboxHandOffModel.live(page.item, model: try model(hub))
        await m.restore(bar: true, defaults: defaults)
        #expect(!m.canSubmit && m.error != nil)
        #expect(!(await m.send(ask: "Do not redirect")))
        #expect(hub.sent("POST", Self.path + "/handoff").isEmpty)
    }

    @Test func malformedLegacyBarPreferenceRequiresAnExplicitChoice() async throws {
        let suite = UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        defaults.set(Data([0xff]), forKey: InboxHandOffModel.lastTargetKey)
        let hub = FakeHub()
        let m = InboxHandOffModel.live(try detail().item, model: try model(hub))
        await m.restore(bar: true, defaults: defaults)
        #expect(!m.canSubmit && m.error != nil)
        #expect(!(await m.send(ask: "No fallback")))
        #expect(hub.requests.isEmpty)
        m.choose(.newChat, bar: false)
        #expect(m.canSubmit && m.target == .newChat)
    }

    @Test func aLateRosterMayConfirmAnExplicitOwnerButNeverReassignAnItem() async throws {
        let hub = FakeHub(), app = try model(hub)
        app.managerRosters[""] = nil
        var item = try detail().item
        let unstamped = InboxHandOffRoute(item: item, model: app)
        item.manager = "home"
        let stamped = InboxHandOffRoute(item: item, model: app)
        let home = HubManager(id: "home", name: "Home", online: true)
        let other = HubManager(id: "other", name: "Other", online: true)
        app.managerRosters[""] = ManagerRoster(managers: [home, other], defaultID: "home")
        hub.on("GET", Self.path, json: Self.page)
        _ = try await stamped.page()
        #expect(hub.sent("GET", Self.path).count == 1)
        #expect(throws: APIError.self) { try unstamped.client() }
        let opened = InboxHandOffRoute(item: item, model: app)
        app.managerRosters[""] = ManagerRoster(managers: [other], defaultID: "other")
        #expect(throws: APIError.self) { try stamped.client() }
        #expect(throws: APIError.self) { try opened.client() }
        #expect(hub.requests.allSatisfy { $0.method == "GET" })
    }

    @Test func exactAgentRefusesAnIdOnTheWrongMachineOrAStoppedSession() async throws {
        let hub = FakeHub(), page = try detail()
        let app = try model(hub)
        app.hub?.received(HubHello(features: ["sessions_list", "sessions_lookup"]))
        hub.on("GET", Self.path, json: Self.page)
        let m = InboxHandOffModel.live(page.item, model: app)
        m.choose(.agent(key), bar: false)
        for row in [
            #""machine_id":"b""#,
            #""machine_id":"a","manager":"work""#,
            #""machine_id":"a","capabilities":{"read":true,"send":true,"stop_cause":"user"}"#
        ] {
            hub.on("GET", "/api/v1/sessions", json: #"{"sessions":[{\#(row),"session_id":"chat","title":"Test","cwd":"/","status":"idle","state":"idle"}]}"#)
            #expect(!(await m.send(ask: "Check")))
        }
        let lookups = hub.sent("GET", "/api/v1/sessions")
        #expect(lookups.count == 3)
        #expect(lookups.allSatisfy { $0.query["machine_id"] == "a" && $0.query["session_id"] == "chat" })
        #expect(hub.requests.allSatisfy { $0.method == "GET" })
    }

    @Test func onlyTheExactReceiptCompletesAndRetryKeepsItsID() async throws {
        let hub = FakeHub(), page = try detail()
        let app = try model(hub)
        let m = InboxHandOffModel.live(page.item, model: app)
        m.choose(.conversation(key), bar: false)
        m.setMarkDone(true)
        hub.on("GET", Self.path, json: Self.page)
        var ids: [String] = []
        hub.on("POST", Self.queue) { req in
            let data = try #require(req.body)
            let fields = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
            let id = try #require(fields["client_id"] as? String)
            ids.append(id)
            #expect(fields["version"] as? String == "v1")
            #expect(fields["mark_done"] as? Bool == true)
            #expect(fields["session"] as? [String: String] == ["machine_id": "a", "session_id": "chat"])
            let machine = ids.count == 1 ? "b" : "a"
            return Data(#"{"operation_id":"\#(id)","state":"done","session":{"machine_id":"\#(machine)","session_id":"chat"}}"#.utf8)
        }
        #expect(!(await m.send(ask: "Review")))
        #expect(m.sent == nil)
        #expect(await m.send(ask: "Review"))
        #expect(ids.count == 2 && Set(ids).count == 1)
        #expect(m.sent?.key == key)
        #expect(hub.sent("POST", Self.path + "/handoff").isEmpty)
    }
}
#endif
