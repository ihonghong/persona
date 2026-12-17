import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Apple's calls moved from `/api/v1/todos…` to `/api/v1/tasks…` and module routes (#34278): writes choose their
/// prefix before sending from the Hub's advertised capability and are never replayed after a failure; reads may fall
/// back to the legacy route only when the canonical route or Task Kernel contract is missing.
@MainActor
struct TaskRouteMigrationTests {
    private let round = "2026-11-12T01:02:03Z"
    private let write = TaskRouteCapabilities.writeRoutesFeature
    private let personal = TaskRouteCapabilities.personalTodosFeature

    private func capableHub(_ features: Set<String>) -> FakeHub {
        let hub = FakeHub()
        hub.taskRouteFeatures = features
        return hub
    }

    @Test func readFallbackOnlyForAMissingRouteOrContract() {
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 405, message: "method not allowed")))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 404, message: "Not Found", fields: ["code": "not_found"])))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 404, message: "no route")))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 501, message: "not implemented")))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 409, message: "unavailable",
                                                         fields: ["code": "tasks_contracts_unavailable"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "task_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "todo_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "ask_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 409, message: "changed", fields: ["code": "ask_stale"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 500, message: "boom")))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 403, message: "forbidden")))
        #expect(!TaskRouteFallback.isUnavailable(URLError(.notConnectedToInternet)))
    }

    @Test func taskWritesUseTheCanonicalRoutesWithTheCapability() async throws {
        let hub = capableHub([write])
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/tasks/t1/decision-dismiss", json: #"{"review_at":"\#(round)","dismissal_id":"d1"}"#)
        hub.on("POST", "/api/v1/tasks/t1/decision-undo-dismiss", json: #"{"review_at":"\#(round)"}"#)
        hub.on("POST", "/api/v1/tasks/t1/retry", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/tasks/t1/start/answer", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/tasks/t1/asks/ask%2F1/answer", json: #"{"ask":"ask/1","outcome":"answered"}"#)
        hub.on("GET", "/api/v1/tasks/t1/handoffs", json: #"{"handoffs":[]}"#)
        hub.on("POST", "/api/v1/tasks/t1/handoffs", json: #"{"handoff":null}"#)
        hub.on("POST", "/api/v1/tasks/t1/decisions", json: #"{"decision":{"id":"d2","question":"Q","choice":"C"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1/decisions/d2", json: #"{"decision":{"id":"d2","question":"Q","choice":"C"}}"#)
        hub.on("DELETE", "/api/v1/tasks/t1", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/tasks/t1/agents/m/s", json: #"{"ok":true}"#)
        hub.on("DELETE", "/api/v1/tasks/t1/agents/m/s", json: #"{"ok":true}"#)

        let api = hub.client
        _ = try await api.acceptTodo("t1", askedAt: round)
        _ = try await api.dismissDecision("t1", reviewAt: round)
        try await api.undoDecisionDismissal("t1", reviewAt: round, receipt: "d1")
        _ = try await api.retryTodo("t1")
        _ = try await api.answerTaskStart("t1", choice: "y")
        _ = try await api.answerAsk(todo: "t1", ask: "ask/1", TodoAskAnswer(option: "Yes"), opID: UUID())
        #expect(try await api.todoHandoffRecords("t1").isEmpty)
        _ = try await api.submitTodoHandoff("t1", TodoHandoffRequest(operationID: UUID(),
                                                                    target: .engine("claude", machine: "m"), preview: true))
        _ = try await api.addTodoDecision(todoID: "t1", question: "Q", choice: "C")
        _ = try await api.setTodoDecisionSupersedes(todoID: "t1", id: "d2", supersedesID: "d1")
        try await api.deleteTodo(id: "t1")
        try await api.linkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")
        try await api.unlinkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")

        for (method, path) in [
            ("POST", "/api/v1/tasks/t1/accept"),
            ("POST", "/api/v1/tasks/t1/decision-dismiss"),
            ("POST", "/api/v1/tasks/t1/decision-undo-dismiss"),
            ("POST", "/api/v1/tasks/t1/retry"),
            ("POST", "/api/v1/tasks/t1/start/answer"),
            ("POST", "/api/v1/tasks/t1/asks/ask%2F1/answer"),
            ("GET", "/api/v1/tasks/t1/handoffs"),
            ("POST", "/api/v1/tasks/t1/handoffs"),
            ("POST", "/api/v1/tasks/t1/decisions"),
            ("PATCH", "/api/v1/tasks/t1/decisions/d2"),
            ("DELETE", "/api/v1/tasks/t1"),
            ("PUT", "/api/v1/tasks/t1/agents/m/s"),
            ("DELETE", "/api/v1/tasks/t1/agents/m/s"),
        ] {
            #expect(hub.sent(method, path).count == 1, "\(method) \(path)")
        }
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty,
                "the legacy paths stay untouched when the canonical route answers")
    }

    /// Without the advertised write capability, writes use the legacy route directly and never send to `/tasks`.
    @Test func writesWithoutTheCapabilityUseLegacyDirectly() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/retry", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/todos/t1/asks/ask%2F1/answer", json: #"{"ask":"ask/1","outcome":"answered"}"#)
        hub.on("GET", "/api/v1/todos/t1/handoffs", json: #"{"handoffs":[]}"#)
        hub.on("POST", "/api/v1/todos/t1/handoff", json: #"{"handoff":null}"#)
        hub.on("DELETE", "/api/v1/todos/t1", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/todos/t1/agents/m/s", json: #"{"ok":true}"#)

        let api = hub.client
        _ = try await api.acceptTodo("t1", askedAt: round)
        _ = try await api.retryTodo("t1")
        _ = try await api.answerAsk(todo: "t1", ask: "ask/1", TodoAskAnswer(option: "Yes"), opID: UUID())
        #expect(try await api.todoHandoffRecords("t1").isEmpty)
        _ = try await api.submitTodoHandoff("t1", TodoHandoffRequest(operationID: UUID(),
                                                                    target: .engine("claude", machine: "m"), preview: true))
        try await api.deleteTodo(id: "t1")
        try await api.linkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")

        for (method, path) in [
            ("POST", "/api/v1/todos/t1/accept"),
            ("POST", "/api/v1/todos/t1/retry"),
            ("POST", "/api/v1/todos/t1/asks/ask%2F1/answer"),
            ("GET", "/api/v1/todos/t1/handoffs"),
            ("POST", "/api/v1/todos/t1/handoff"),
            ("DELETE", "/api/v1/todos/t1"),
            ("PUT", "/api/v1/todos/t1/agents/m/s"),
        ] {
            #expect(hub.sent(method, path).count == 1, "\(method) \(path)")
        }
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/tasks") }.isEmpty,
                "no canonical write is attempted without the advertised capability")
    }

    /// A handler's 404/405/501 on a write is a business refusal, never a reason to replay the write under `/todos`.
    @Test func handler404OnAWriteNeverReplaysItOnTheLegacyRoute() async {
        let errors = [
            APIError(status: 404, message: "todo not found", fields: ["code": "todo_not_found"]),
            APIError(status: 404, message: "todo not found", fields: ["code": "not_found"]),
            APIError(status: 404, message: "no route"),
            APIError(status: 405, message: "method not allowed"),
            APIError(status: 501, message: "not implemented"),
            APIError(status: 409, message: "contracts unavailable", fields: ["code": "tasks_contracts_unavailable"]),
        ]
        for error in errors {
            let hub = capableHub([write])
            hub.on("POST", "/api/v1/tasks/t1/accept") { _ in throw error }
            hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
            await #expect(throws: APIError.self) { _ = try await hub.client.acceptTodo("t1", askedAt: round) }
            #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
            #expect(hub.sent("POST", "/api/v1/todos/t1/accept").isEmpty,
                    "a failed write must never be replayed on the legacy route (\(error.status))")
        }

        // The same rule for an ask answer carrying an idempotency key.
        let hub = capableHub([write])
        hub.on("POST", "/api/v1/tasks/t1/asks/missing/answer") { _ in
            throw APIError(status: 404, message: "ask not found", fields: ["code": "ask_not_found"])
        }
        hub.on("POST", "/api/v1/todos/t1/asks/missing/answer", json: #"{"ask":"missing","outcome":"answered"}"#)
        await #expect(throws: APIError.self) {
            _ = try await hub.client.answerAsk(todo: "t1", ask: "missing", TodoAskAnswer(option: "Yes"), opID: UUID())
        }
        #expect(hub.sent("POST", "/api/v1/tasks/t1/asks/missing/answer").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/asks/missing/answer").isEmpty)
    }

    /// The decisions section reads the Core Task route when advertised, with a read-only fallback when the route is
    /// missing; without the capability it uses the legacy route directly.
    @Test func decisionsReadUsesCapabilityAndReadFallback() async throws {
        let list = #"{"decisions":[{"id":"d1","todo_id":"t1","question":"Q","choice":"C"}]}"#
        let hub = capableHub([write])
        hub.on("GET", "/api/v1/tasks/t1/decisions", json: list)
        hub.on("POST", "/api/v1/tasks/t1/decisions", json: #"{"decision":{"id":"d2","question":"Q2","choice":"C2"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1/decisions/d2", json: #"{"decision":{"id":"d2","question":"Q2","choice":"C2"}}"#)
        let api = hub.client
        #expect(try await api.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        _ = try await api.addTodoDecision(todoID: "t1", question: "Q2", choice: "C2")
        _ = try await api.setTodoDecisionSupersedes(todoID: "t1", id: "d2", supersedesID: "d1")
        #expect(hub.sent("GET", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1/decisions/d2").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty)

        // Capability advertised, but the route is missing on this Hub: a GET falls back safely.
        let missing = capableHub([write])
        missing.on("GET", "/api/v1/todos/t1/decisions", json: list)
        #expect(try await missing.client.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        #expect(missing.sent("GET", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(missing.sent("GET", "/api/v1/todos/t1/decisions").count == 1)

        // Without the capability the legacy route is used directly.
        let old = FakeHub()
        old.on("GET", "/api/v1/todos/t1/decisions", json: list)
        #expect(try await old.client.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        #expect(old.sent("GET", "/api/v1/tasks/t1/decisions").isEmpty)
        #expect(old.sent("GET", "/api/v1/todos/t1/decisions").count == 1)
    }

    /// Wave 0-only write twins have no released-Hub capability yet, so they stay on their legacy route.
    @Test func wave0OnlyWritesStayLegacy() async throws {
        let hub = capableHub([write])
        hub.on("POST", "/api/v1/todos/accept-verifications", json: #"{"results":[],"accepted":1,"handled":0,"skipped":0,"failed":0}"#)
        hub.on("PUT", "/api/v1/todos/t1/spaces/m/p", json: #"{"ok":true}"#)
        hub.on("DELETE", "/api/v1/todos/t1/spaces/m/p", json: #"{"ok":true}"#)
        let api = hub.client
        _ = try await api.acceptVerifications(conversation: "main", items: [.init(todoID: "t1", askedAt: nil)])
        try await api.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        try await api.unlinkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/tasks") }.isEmpty)
    }

    /// Module writes choose the module route only when its capability is advertised.
    @Test func moduleWritesChooseByCapability() async throws {
        let hub = capableHub([personal])
        hub.on("POST", "/api/v1/modules/personal-todos/items", json: #"{"item":{"id":"todo_1","title":"Milk","notes":""}}"#)
        hub.on("POST", "/api/v1/modules/personal-todos/import/reminders", json: #"{"created":1}"#)
        let todo = try await hub.client.createPersonalTodo(title: "Milk", notes: nil)
        #expect(todo.id == "todo_1" && todo.notes == nil)
        let batch = RemindersImport.Batch(items: [.init(externalID: "a", title: "Milk")])
        try await RemindersImport.send(batch, api: hub.client)
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/import/reminders").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty)

        let old = FakeHub()
        old.on("POST", "/api/v1/todos", json: #"{"todo":{"id":"todo_2","title":"Milk","agents":[]}}"#)
        old.on("POST", "/api/v1/todos/import/reminders", json: #"{"created":1}"#)
        _ = try await old.client.createPersonalTodo(title: "Milk", notes: nil)
        try await RemindersImport.send(batch, api: old.client)
        #expect(old.sent("POST", "/api/v1/todos").count == 1)
        #expect(old.sent("POST", "/api/v1/todos/import/reminders").count == 1)
        #expect(old.requests.filter { $0.path.hasPrefix("/api/v1/modules/personal-todos") }.isEmpty)
    }

    /// Module capability memory: accepted only from a non-empty hello and remembered per hub group.
    @Test func capabilitiesAreRememberedPerGroup() {
        let name = "TaskRouteMigrationTests." + UUID().uuidString
        let d = try! #require(UserDefaults(suiteName: name))
        defer { d.removePersistentDomain(forName: name) }
        TaskRouteCapabilities.remember(hello: ["tasks_write_routes_v1", "module.personal-todos", "other"],
                                       group: "work", in: d)
        #expect(TaskRouteCapabilities.remembered("work", in: d) == ["tasks_write_routes_v1", "module.personal-todos"])
        #expect(TaskRouteCapabilities.remembered("other", in: d).isEmpty)
        // A hello without features says nothing and keeps the remembered answer.
        TaskRouteCapabilities.remember(hello: [], group: "work", in: d)
        #expect(TaskRouteCapabilities.remembered("work", in: d) == ["tasks_write_routes_v1", "module.personal-todos"])
    }

    /// Decision rows name the task's manager on the task route, where the legacy route found it by the to-do id.
    @Test func decisionAnswerNamesTheTasksManager() async throws {
        let hub = capableHub([write])
        hub.taskRouteManagers = ["assistant": TaskRouteFeatures(), "work": TaskRouteFeatures([write])]
        hub.taskRouteDefaultManager = "assistant"
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        let answers = DecisionAnswers(api: { _ in hub.client }, failed: { _ in }, taken: {})
        let ask = TodoAsk(outcome: "decide", askedAt: round, options: [.init(label: "A"), .init(label: "B")])
        await answers.choose(0, of: ask, todo: "t1", group: "", manager: "work")
        let sent = try #require(hub.sent("POST", "/api/v1/tasks/t1/accept").first)
        #expect(sent.headers[APIClient.managerHeader] == "work")
    }

    private func roster(_ managers: [(id: String, write: Bool?, modules: [String]?)]) throws -> ManagerRoster {
        let rows: [[String: Any]] = managers.map { m in
            var row: [String: Any] = ["id": m.id, "name": m.id, "online": true]
            if let write = m.write { row["tasks_write_routes_v1"] = write }
            if let modules = m.modules { row["module_features"] = ["modules"] + modules }
            return row
        }
        let object: [String: Any] = ["managers": rows, "default": managers.first?.id ?? "assistant"]
        let data = try JSONSerialization.data(withJSONObject: object)
        return ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: data))
    }

    /// A request targeting a Manager is gated by that Manager's roster capability, not the hub hello aggregate, in
    /// both mismatch directions; an explicit Manager without a roster entry stays legacy (#34278).
    @Test func targetManagerCapabilityOverridesHelloAggregate() async throws {
        // Hello advertises writes and modules, but only the default Manager does.
        let hub = capableHub([write, personal])
        let r = try roster([
            (id: "home", write: true, modules: ["module.personal-todos"]),
            (id: "work", write: false, modules: []),
        ])
        let mapped = r.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = mapped.managers
        hub.taskRouteDefaultManager = mapped.defaultManager
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)

        _ = try await hub.client.acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("home").acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("ghost").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2,
                "work and an unknown manager never send writes to /tasks")
        #expect(hub.client.taskWriteRoutes && hub.client.manager("home").taskWriteRoutes)
        #expect(!hub.client.manager("work").taskWriteRoutes && !hub.client.manager("ghost").taskWriteRoutes)
        #expect(hub.client.personalTodosModule && hub.client.manager("home").personalTodosModule)
        #expect(!hub.client.manager("work").personalTodosModule)

        // Hello advertises nothing, but the non-default Manager advertises writes and modules: its requests use them.
        let oldHello = FakeHub()
        let r2 = try roster([
            (id: "home", write: false, modules: []),
            (id: "work", write: true, modules: ["module.personal-todos"]),
        ])
        let mapped2 = r2.taskRouteFeatures(hello: TaskRouteFeatures(oldHello.taskRouteFeatures))
        oldHello.taskRouteManagers = mapped2.managers
        oldHello.taskRouteDefaultManager = mapped2.defaultManager
        oldHello.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        oldHello.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        _ = try await oldHello.client.acceptTodo("t1", askedAt: round)
        _ = try await oldHello.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(oldHello.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(oldHello.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(oldHello.client.manager("work").personalTodosModule)
        #expect(!oldHello.client.personalTodosModule)
    }

    /// A Manager reconnecting with a changed capability (the roster refreshes) changes the route of its next request:
    /// adding writes moves them to `/tasks`, losing them moves them back to the legacy route.
    @Test func managerReconnectCapabilityChangeUpdatesRouting() async throws {
        let hub = capableHub([write])
        let offline = try roster([(id: "home", write: true, modules: nil), (id: "work", write: false, modules: nil)])
        let mapped = offline.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = mapped.managers
        hub.taskRouteDefaultManager = mapped.defaultManager
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").isEmpty)

        // It reconnects with Core Task write routes, while the old hello aggregate still says nothing for it.
        let online = try roster([(id: "home", write: true, modules: nil), (id: "work", write: true, modules: nil)])
        let refreshed = online.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = refreshed.managers
        hub.taskRouteDefaultManager = refreshed.defaultManager
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)

        // It reconnects without them again: its next write stays legacy instead of hitting a 409 on /tasks.
        let dropped = try roster([(id: "home", write: true, modules: nil), (id: "work", write: false, modules: nil)])
        let remapped = dropped.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = remapped.managers
        hub.taskRouteDefaultManager = remapped.defaultManager
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2)
    }

    /// Switching the target with `manager(_:)` uses that target's capability and preserves the hello default when
    /// switching back.
    @Test func switchingTargetManagerUsesItsOwnCapability() async throws {
        let hub = capableHub([write, personal])
        hub.taskRouteManagers = [
            "home": TaskRouteFeatures([write, personal]),
            "work": TaskRouteFeatures([personal]),
        ]
        hub.taskRouteDefaultManager = "home"
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        let base = hub.client
        #expect(base.taskWriteRoutes)
        let work = base.manager("work")
        #expect(!work.taskWriteRoutes)
        _ = try await work.acceptTodo("t1", askedAt: round)
        let back = work.manager(nil)
        #expect(back.taskWriteRoutes)
        _ = try await back.acceptTodo("t1", askedAt: round)
        let home = work.manager("home")
        #expect(home.taskWriteRoutes)
        _ = try await home.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
    }
}
