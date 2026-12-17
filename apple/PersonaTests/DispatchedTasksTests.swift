import Foundation
import Testing
@testable import Persona
import PersonaWire

struct DispatchedTasksTests {
    private func task(_ title: String, id: String? = nil, error: String? = nil) -> PlanTask {
        PlanTask(title: title, prompt: "Work", machine: "computer", cwd: "/home/user/project", todoID: id, error: error)
    }

    private func plan(_ tasks: [PlanTask], conversation: String = "main", state: TaskPlan.State = .started) -> TaskPlan {
        TaskPlan(id: "plan", conversation: conversation, tasks: tasks, state: state)
    }

    private func feed(_ kind: FeedItem.Kind, ref: String = "plan", body: JSONValue? = nil) -> FeedItem {
        FeedItem(id: "feed", conversation: "main", at: .now, kind: kind, ref: ref, body: body)
    }

    @Test func macDetailSelectionOpensTheRequestedSessionNotAnotherLead() {
        let first = SessionKey(group: "hub", machineID: "computer", sessionID: "first")
        let second = SessionKey(group: "hub", machineID: "computer", sessionID: "second")
        #expect(DispatchedTasks.selectedAgent(first, available: [first, second], lead: second) == first)
        #expect(DispatchedTasks.selectedAgent(second, available: [first, second], lead: first) == second)
    }

    @Test func macDetailSelectionRejectsAStaleOrOtherHubTarget() {
        let current = SessionKey(group: "hub", machineID: "computer", sessionID: "same-id")
        let otherHub = SessionKey(group: "other-hub", machineID: "computer", sessionID: "same-id")
        #expect(DispatchedTasks.selectedAgent(otherHub, available: [current], lead: current) == current)
        #expect(DispatchedTasks.selectedAgent(otherHub, available: [current], lead: otherHub) == nil)
    }

    @Test func macDetailSelectionWithoutAnAgentStaysOnTaskDetails() {
        let missing = SessionKey(machineID: "computer", sessionID: "missing")
        #expect(DispatchedTasks.selectedAgent(missing, available: [], lead: missing) == nil)
    }

    @Test func oneTaskKeepsItsExactTodoTarget() throws {
        let entries = try #require(DispatchedTasks.entries(for: feed(.task, ref: "new"), plans: [:],
                                                          titleOf: { $0 == "new" ? "Current title" : nil }, fallback: "Task"))
        #expect(entries == [.init(id: "todo:new", todoID: "new", title: "Current title", conversation: "main")])
    }

    @Test func severalTasksKeepPlanOrderAndLiveTitles() throws {
        let p = plan([task("First", id: "one"), task("Second", id: "two"), task("Failed", error: "Unavailable")])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { $0 == "two" ? "Renamed task" : nil }, fallback: "Task"))
        #expect(entries.map(\.title) == ["First", "Renamed task", "Failed"])
        #expect(entries.map(\.todoID) == ["one", "two", nil])
        #expect(entries.map(\.id) == ["plan:plan:0", "plan:plan:1", "plan:plan:2"])
    }

    @Test func quotaDetourFromTheHubReachesTheHandoffCard() throws {
        let raw = """
        {"title":"Check files","prompt":"Work","machine":"computer","cwd":"/example","todo_id":"one",
         "dispatch":{"quota_note":"Using Backup instead. Primary is expected to recover in about 2 hr."}}
        """
        let task = try JSONDecoder().decode(PlanTask.self, from: Data(raw.utf8))
        let p = plan([task])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { _ in nil }, fallback: "Task"))
        #expect(entries.first?.quotaNote == "Using Backup instead. Primary is expected to recover in about 2 hr.")
    }

    @Test func startedPlanShowsItsResolvedRoleAndAgentBeforeLinking() throws {
        let raw = """
        {"title":"Review the changes","prompt":"Work","machine":"computer","cwd":"/example","todo_id":"one",
         "tier":"requested","dispatch":{"tier":"older","launcher":"claude"},
         "resolved":{"preset":"review","preset_display_name":" Layout review ","agent":"codex","runtime":"claude","legacy_launcher":"work"}}
        """
        let task = try JSONDecoder().decode(PlanTask.self, from: Data(raw.utf8))
        let p = plan([task])
        let entry = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                        titleOf: { _ in nil }, fallback: "Task")?.first)
        #expect(entry.sessionID == nil)
        #expect(entry.agent == "codex")
        #expect(entry.launcher == "work")
        #expect(DispatchHandoffCard.bindingLine(entry: entry, session: nil, showsRoles: true)
                == String(localized: "\("@Layout review") · \("Codex")"))
        #expect(DispatchHandoffCard.bindingLine(entry: entry, session: nil, showsRoles: false) == "Codex")
        #expect(DispatchHandoffCard.resolveUnstartedMeta(entry: entry, todo: nil, superseded: nil,
                                                        startFailureCard: nil, fallbackFailure: nil, sync: .init(loaded: false)) == .starting)

        let encoded = try JSONDecoder().decode([String: JSONValue].self, from: JSONEncoder().encode(task))
        #expect(encoded["resolved"] == nil)
        #expect(encoded["dispatch"] == nil)
    }

    @Test func noMatchedRoleShowsOnlyTheResolvedAgent() throws {
        let raw = """
        {"title":"Write release notes","prompt":"Work","machine":"computer","cwd":"/example","tier":"requested",
         "dispatch":{"tier":"older","launcher":"codex"},
         "resolved":{"requested_preset":"requested","agent":"unknown","runtime":"claude","legacy_launcher":"claude"}}
        """
        let resolved = try JSONDecoder().decode(PlanTask.self, from: Data(raw.utf8))
        let legacy = try JSONDecoder().decode(PlanTask.self, from: Data("""
        {"title":"Review documentation","prompt":"Work","machine":"computer","cwd":"/example",
         "dispatch":{"tier":"older","launcher":"codex"}}
        """.utf8))
        let p = plan([resolved, legacy])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { _ in nil }, fallback: "Task"))
        #expect(DispatchHandoffCard.bindingLine(entry: entries[0], session: nil, showsRoles: true) == "Claude Code")
        #expect(DispatchHandoffCard.bindingLine(entry: entries[1], session: nil, showsRoles: true)
                == String(localized: "\("@older") · \("Codex")"))
    }

    @Test func directDispatchKeepsItsRoleWhenTheLinkedAgentArrives() throws {
        let fields: [String: JSONValue] = ["preset": .string("write"), "preset_display_name": .string(" "),
                                          "agent": .string("codex"), "runtime": .string("claude"), "launcher": .string("work")]
        let item = feed(.task, ref: "one", body: .object(fields))
        let pending = try #require(DispatchedTasks.entries(for: item, plans: [:], titleOf: { _ in nil }, fallback: "Task")?.first)
        #expect(pending.sessionID == nil)
        #expect(DispatchHandoffCard.bindingLine(entry: pending, session: nil, showsRoles: true)
                == String(localized: "\("@write") · \("Codex")"))

        var row = agent("linked", at: .now)
        row.agent = "opencode"
        let todo = TodoItem(id: "one", title: "Write documentation", agents: [row])
        let linked = try #require(DispatchedTasks.cards(of: pending, todo: todo).first)
        #expect(linked.sessionID == "linked")
        #expect(DispatchHandoffCard.bindingLine(entry: linked, session: nil, showsRoles: true)
                == String(localized: "\("@write") · \("opencode")"))

        let session = try JSON.decoder.decode(Session.self, from: Data("""
        {"machine_id":"computer","session_id":"linked","title":"Write documentation","cwd":"/example",
         "status":"working","updated_at":"2026-11-13T09:00:00Z","agent":"claude"}
        """.utf8))
        #expect(DispatchHandoffCard.bindingLine(entry: linked, session: session, showsRoles: true)
                == String(localized: "\("@write") · \("Claude Code")"))
    }

    @Test func planTasksHaveNoDuplicateFeedLink() {
        let p = plan([task("Planned", id: "one")])
        #expect(DispatchedTasks.entries(for: feed(.task, ref: "one"), plans: [p.id: p], titleOf: { _ in nil }, fallback: "Task") == [])
    }

    @Test func anotherConversationDoesNotHideAStandaloneLink() throws {
        let p = plan([task("Elsewhere", id: "one")], conversation: "other")
        let entries = try #require(DispatchedTasks.entries(for: feed(.task, ref: "one"), plans: [p.id: p],
                                                          titleOf: { _ in "Standalone" }, fallback: "Task"))
        #expect(entries.map(\.todoID) == ["one"])
        #expect(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p], titleOf: { _ in nil }, fallback: "Task") == nil)
    }

    @Test func aMissingTodoRetainsItsTargetUntilItLoads() throws {
        let entries = try #require(DispatchedTasks.entries(for: feed(.task, ref: "loading"), plans: [:], titleOf: { _ in nil }, fallback: "Task"))
        #expect(entries.first?.todoID == "loading")
        #expect(entries.first?.title == "Task")
    }

    @Test func aPlanInTheFeedBodyWorksBeforeItsEventArrives() throws {
        let p = plan([task("Body title", id: "one")])
        let value = try JSON.decoder.decode(JSONValue.self, from: JSONEncoder().encode(p))
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan, body: .object(["plan": value])), plans: [:],
                                                          titleOf: { _ in nil }, fallback: "Task"))
        #expect(entries.map(\.todoID) == ["one"])
    }

    @MainActor @Test func aDispatchDoesNotAbsorbItsRoutedHandoff() {
        let task = feed(.task, ref: "one")
        var routed = feed(.routed, ref: "one", body: .object(["from": .string("persona"), "text": .string("Work instructions")]))
        routed.id = "handoff"
        routed.at = task.at.addingTimeInterval(1)
        let lines = ChatLines.mergeFeed([], [task, routed])
        #expect(lines.count == 2)
        #expect(DispatchedTasks.entries(for: routed, plans: [:], titleOf: { _ in nil }, fallback: "Task") == nil)
    }

    private func agent(_ session: String, at: Date, error: String? = nil) -> TodoItem.Agent {
        TodoItem.Agent(machineID: "computer", sessionID: session, title: "Layout \(session)", cwd: nil, agent: nil,
                       startError: error, releasedAt: nil, linkedAt: at, source: nil, via: nil)
    }

    @Test func aSpawnedChildRepresentedByItsRoleCardIsNotAlsoAHandoffRow() {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let linked = agent("linked", at: at)
        var spawned = linked
        spawned.sessionID = "spawned"
        spawned.source = "spawned"
        let todo = TodoItem(id: "t", title: "Task", agents: [linked, spawned])
        let entry = DispatchedTasks.Entry(id: "todo:t", todoID: "t", title: "Task", wake: "created", conversation: "main")
        #expect(DispatchedTasks.cards(of: entry, todo: todo).map(\.sessionID) == ["linked", "spawned"])
        #expect(DispatchedTasks.cards(of: entry, todo: todo, excludeSpawned: true).map(\.sessionID) == ["linked"])
        let onlySpawned = TodoItem(id: "t", title: "Task", agents: [spawned])
        #expect(DispatchedTasks.cards(of: entry, todo: onlySpawned, excludeSpawned: true).map(\.id) == [entry.id],
                "the task card still stands for the task when its only Agent is drawn by a role card")
    }

    @Test func oneAgentIsOneCardThatOpensThatAgent() {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let todo = TodoItem(id: "t", title: "Task", agents: [agent("agent", at: at)])
        let cards = DispatchedTasks.cards(of: .init(id: "todo:t", todoID: "t", title: "Task", wake: "created", conversation: "main"), todo: todo)
        #expect(cards.count == 1)
        #expect(cards[0].id == "computer/agent")
        #expect(cards[0].machineID == "computer")
        #expect(cards[0].sessionID == "agent")
        #expect(cards[0].agentTitle == "Layout agent")
        #expect(cards[0].wake == "created")
        #expect(cards[0].todoID == "t")
    }

    @Test func agentsLinkedTogetherAreEachACardAndALaterOneIsNot() {
        let first = Date(timeIntervalSince1970: 1_700_000_000)
        let todo = TodoItem(id: "t", title: "Task", agents: [
            agent("a", at: first),
            agent("b", at: first.addingTimeInterval(60)),
            agent("later", at: first.addingTimeInterval(180)),
        ])
        let cards = DispatchedTasks.cards(of: .init(id: "todo:t", todoID: "t", title: "Task"), todo: todo)
        #expect(cards.map(\.sessionID) == ["a", "b"])
    }

    @Test func anAgentThatDidNotStartLeavesTheTaskCard() {
        let todo = TodoItem(id: "t", title: "Task", agents: [agent("a", at: .now, error: "offline")])
        let entry = DispatchedTasks.Entry(id: "todo:t", todoID: "t", title: "Task", error: "offline")
        #expect(DispatchedTasks.cards(of: entry, todo: todo) == [entry])
        #expect(DispatchedTasks.cards(of: entry, todo: nil) == [entry])
    }

    @Test func theTitleIsTheSessionsThenTheAgentsThenTheTasks() {
        #expect(DispatchedTasks.cardTitle(sessionTitle: "Claude Code", agentTitle: "Layout", taskTitle: "Task") == "Claude Code")
        #expect(DispatchedTasks.cardTitle(sessionTitle: "  ", agentTitle: " Layout ", taskTitle: "Task") == "Layout")
        #expect(DispatchedTasks.cardTitle(sessionTitle: nil, agentTitle: " ", taskTitle: "Task") == "Task")
    }

    @Test func aPlanTasksStayNewWhenTheirTaskItemSaysOtherwise() throws {
        let p = plan([task("Planned", id: "one")])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { _ in "Planned" }, fallback: "Task"))
        #expect(entries.allSatisfy { $0.wake == nil })
        let active = feed(.task, ref: "one", body: .object(["wake": .string("active")]))
        #expect(DispatchedTasks.entries(for: active, plans: [p.id: p], titleOf: { _ in nil }, fallback: "Task") == [])
        let alone = try #require(DispatchedTasks.entries(for: feed(.task, ref: "other", body: .object(["wake": .string("resumed")])),
                                                         plans: [:], titleOf: { _ in "Other" }, fallback: "Task"))
        #expect(alone.first?.wake == "resumed")
    }

    @Test func aPlanIdentifiesContinuationWithoutLinkingToThePreviousTodo() throws {
        let continued = try JSON.decoder.decode(PlanTask.self, from: Data(#"{"title":"Carry on","prompt":"Work","machine":"computer","cwd":"/project","continues":"previous-task","error":"exit status 1"}"#.utf8))
        let p = plan([continued, task("New", id: "new-task"), task("Empty", id: "")])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { _ in nil }, fallback: "Task"))
        #expect(entries.map(\.wake) == ["continuation", nil, nil])
        #expect(entries.map(\.detailTodoID) == [nil, "new-task", nil])
    }

    @Test func decisionsAndDismissedPlansKeepTheirNormalCards() {
        for state in [TaskPlan.State.open, .dismissed, .unknown] {
            let p = plan([task("Proposed")], state: state)
            #expect(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p], titleOf: { _ in nil }, fallback: "Task") == nil)
        }
        #expect(DispatchedTasks.entries(for: feed(.message), plans: [:], titleOf: { _ in nil }, fallback: "Task") == nil)
    }

    @Test func planTaskDecodesSkippedAndCoveredByWithoutReEncoding() throws {
        let raw = """
        {"title":"Fix login timeout","prompt":"Work","machine":"computer","cwd":"/example",
         "skipped":true,"error":"ignored stale error",
         "covered_by":{"todo_id":"todo_active","todo_title":"Fix login timeout","todo_url":"/todos/todo_active","auto":true}}
        """
        let decoded = try JSONDecoder().decode(PlanTask.self, from: Data(raw.utf8))
        #expect(decoded.skipped == true)
        #expect(decoded.isCoveredOrSkipped)
        #expect(decoded.coveredBy?.todoId == TodoID("todo_active"))
        #expect(decoded.coveredBy?.todoTitle == "Fix login timeout")
        #expect(decoded.coveredBy?.todoUrl == "/todos/todo_active")
        #expect(decoded.coveredBy?.auto == true)

        let reencoded = try JSONSerialization.jsonObject(with: JSONEncoder().encode(decoded)) as? [String: Any]
        #expect(reencoded?["skipped"] == nil)
        #expect(reencoded?["covered_by"] == nil)
    }

    @Test func coveredAndSkippedPlanTasksBuildCalmEntriesAndSuppressFailure() throws {
        let coveredTask = PlanTask(
            title: "Fix login",
            prompt: "Work",
            machine: "computer",
            cwd: "/example",
            error: "pre-admission overlap",
            skipped: true,
            coveredBy: PlanTaskCoveredBy(todoId: TodoID("todo_live"), todoTitle: "Fix login timeout", todoUrl: "/todos/todo_live", auto: true)
        )
        let urlOnlyCovered = PlanTask(
            title: "Clean logs",
            prompt: "Work",
            machine: "computer",
            cwd: "/example",
            coveredBy: PlanTaskCoveredBy(todoId: TodoID(""), todoTitle: nil, todoUrl: "/todos/todo_logs", auto: false)
        )
        let skippedOnly = PlanTask(
            title: "Already handled",
            prompt: "Work",
            machine: "computer",
            cwd: "/example",
            error: "stale failure",
            skipped: true
        )
        let p = plan([coveredTask, urlOnlyCovered, skippedOnly])
        let entries = try #require(DispatchedTasks.entries(for: feed(.plan), plans: [p.id: p],
                                                          titleOf: { $0 == "todo_logs" ? "Rotate audit logs" : nil },
                                                          fallback: "Task"))
        #expect(entries.count == 3)
        #expect(entries[0].covered && entries[0].skipped)
        #expect(entries[0].detailTodoID == "todo_live")
        #expect(entries[0].coveredTodoTitle == "Fix login timeout")
        #expect(entries[0].error == nil)

        #expect(entries[1].covered && !entries[1].skipped)
        #expect(entries[1].detailTodoID == "todo_logs")
        #expect(entries[1].coveredTodoTitle == "Rotate audit logs")

        #expect(entries[2].covered && entries[2].skipped)
        #expect(entries[2].detailTodoID == nil)
        #expect(entries[2].error == nil)

        // Covered entries never expand into failed/old agent cards.
        let todo = TodoItem(id: "t", title: "Fix login", agents: [agent("s1", at: .now)])
        #expect(DispatchedTasks.cards(of: entries[0], todo: todo) == [entries[0]])
    }
}

@MainActor
struct DispatchHandoffActivityTimeTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    @Test(arguments: [5.0, 0, -10, -44.999])
    func recentActivityReadsJustNow(offset: TimeInterval) {
        #expect(DispatchHandoffCardBody.activityTime(now.addingTimeInterval(offset), now: now) == String(localized: "Just now"))
    }

    @Test(arguments: [45.0, 180, 7200])
    func olderActivityKeepsTheShortRelativeTime(age: TimeInterval) {
        let at = now.addingTimeInterval(-age)
        let relative = RelativeDateTimeFormatter()
        relative.unitsStyle = .short
        #expect(DispatchHandoffCardBody.activityTime(at, now: now) == relative.localizedString(for: at, relativeTo: now))
    }
}

/// The hand-off card is the task's only card in the chat (#8237): a start that failed or a turn the model service cut off
/// shows on it, in place, with why.
@MainActor
struct DispatchHandoffFailureTests {
    private func session(_ fields: String) throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"mac","session_id":"s","title":"s","cwd":"/p","updated_at":"2026-11-13T09:00:00Z",\#(fields)}"#.utf8))
    }

    @Test func aTurnCutOffShowsOnTheCardWithWhy() throws {
        let cutFields = #""state":"idle","status":"idle","turn_error":"The model service did not answer""#
        let cut = try session(cutFields)
        #expect(DispatchHandoffCard.interruption(cut, closed: false) == "The model service did not answer")
        #expect(DispatchHandoffCard.interruption(cut, closed: true) == nil)
        let deferred = try session(cutFields + #","work":{"phase":"blocked","on":"user","deferred":true}"#)
        let actionable = try session(cutFields + #","work":{"phase":"blocked","on":"user","deferred":false}"#)
        #expect(DispatchHandoffCard.interruption(deferred, closed: false) == nil)
        #expect(DispatchHandoffCard.interruption(actionable, closed: false) == "The model service did not answer")
        // a usage limit has its own words on the card; an Agent at work again, or with no error, was not cut off
        #expect(DispatchHandoffCard.interruption(try session(#""state":"idle","status":"idle","turn_error":"limit","turn_error_kind":"usage_limit""#), closed: false) == nil)
        #expect(DispatchHandoffCard.interruption(try session(#""state":"working","status":"working","turn_error":"boom""#), closed: false) == nil)
        #expect(DispatchHandoffCard.interruption(try session(#""state":"idle","status":"idle""#), closed: false) == nil)
    }

    /// A failed start's reason in plain words on the card and the row; the raw error is the task's details' (#8237).
    @Test func aFailedStartSaysWhyInPlainWords() {
        typealias W = StartFailureWords
        #expect(W.cause("rpc: connection closed") == .connectionLost)
        #expect(W.cause("和「MacBook」的连接断了，等了一阵也没重连上：rpc: connection closed") == .connectionLost)
        #expect(W.cause("unexpected EOF") == .connectionLost)
        #expect(W.cause("context deadline exceeded") == .timedOut)
        #expect(W.cause("dial tcp: connect: connection refused") == .offline)
        #expect(W.cause("ssh: handshake failed: permission denied (publickey)") == .notAllowed)
        #expect(W.cause("rpc: unknown method agent.start") == .needsUpdate)
        #expect(W.cause("version mismatch: node protocol 12 vs hub 10") == .needsUpdate)
        #expect(W.cause("protocol incompatible") == .needsUpdate)
        // A runtime/channel or launcher/model pair mismatch is not an outdated Persona.
        #expect(W.cause("launch refused (channel_unavailable: incompatible)") == nil)
        #expect(W.cause("launcher_incompatible") == nil)
        #expect(W.cause("exit status 1") == nil)
        // a sentence the hub wrote for people stays; a raw error nothing names says to open the task
        #expect(W.plain("这台电脑上没装 Claude Code，装好后再试") == "这台电脑上没装 Claude Code，装好后再试")
        let english = "Claude Code isn't installed on this computer. Install it, then retry."
        #expect(W.plain(english) == english)
        let dirty = #"The previous workspace has uncommitted changes. Commit or stash them, then retry. Changed files include "timeout.swift"."#
        #expect(W.plain(dirty) == dirty)
        #expect(W.plain("exit status 1") == nil)
        #expect(W.plain("  ") == nil)
        #expect(W.rowLine("exit status 1") == W.details)
        #expect(W.rowLine("rpc: connection closed") == W.words(.connectionLost))
        #expect(W.cardLine("rpc: connection closed", canOpen: false) == String(localized: "Didn't start: \(W.words(.connectionLost)) [Tasks Store 38bbb7]"))
        #expect(W.cardLine("exit status 1", canOpen: true) == W.details)
        #expect(W.cardLine("exit status 1", canOpen: false) == String(localized: "Didn't start."))
    }

    @Test func aContinuationFailureKeepsTheReasonWithoutInternalIDs() {
        typealias W = StartFailureWords
        let stop = "continues: cannot stop agent timeout-computer/session on to-do prior-task:"
        let confirm = "continues: cannot confirm agent example-computer/session stopped:"
        let reasons = [
            "Close the previous session, then try again.",
            "请先关闭之前的会话，然后重试。", // i18n-ignore: synthetic hub text
            "前の会話を閉じてからやり直してください。", // i18n-ignore: synthetic hub text
        ]
        for reason in reasons { #expect(W.plain("\(stop) \(reason)") == reason) }
        #expect(W.plain("\(confirm) rpc: connection closed") == W.words(.connectionLost))
        #expect(W.plain("\(confirm) its computer is unavailable") == W.words(.offline))
        #expect(W.plain("\(stop) exit status 1") == nil)
        #expect(W.plain("continues: unrecognized wrapper with 内部 ID") == nil) // i18n-ignore: synthetic hub text
    }

    @Test func theInterruptedLineSaysWhyWhenItCan() {
        let word = String(localized: "Interrupted [Chat Layout]")
        #expect(DispatchHandoffCardBody.interruptedLine("") == word)
        #expect(DispatchHandoffCardBody.interruptedLine("Overloaded") == word + " · Overloaded")
    }

    @Test func theUsageLimitBranchNeedsAStoppedAgentAndAnOpenTaskThatDoesNotNeedYou() throws {
        let limited = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"mac","session_id":"s","title":"s","cwd":"/p","state":"idle","status":"idle","updated_at":"2026-11-13T09:00:00Z","turn_error":"You've hit your usage limit.","turn_error_kind":"usage_limit"}"#.utf8))
        #expect(DispatchHandoffCard.limited(state: .working, closed: false, lead: limited))
        #expect(!DispatchHandoffCard.limited(state: .needsYou, closed: false, lead: limited))
        #expect(!DispatchHandoffCard.limited(state: .working, closed: true, lead: limited))
    }

    @Test func handoffMetaRendersCoveredAndSupersededCalmlyWhileKeepingRealFailuresRed() {
        let coveredWithTitle = DispatchedTasks.Entry(
            id: "plan:p:0", todoID: nil, title: "Fix login", covered: true, skipped: true,
            coveredTodoID: "todo_live", coveredTodoTitle: "Fix login timeout"
        )
        let coveredNoTitle = DispatchedTasks.Entry(
            id: "plan:p:1", todoID: nil, title: "Fix login", covered: true, skipped: false,
            coveredTodoID: "todo_live"
        )
        let skippedOnly = DispatchedTasks.Entry(
            id: "plan:p:2", todoID: nil, title: "Already handled", covered: true, skipped: true
        )
        let failedEntry = DispatchedTasks.Entry(id: "todo:f1", todoID: "f1", title: "Deploy panel", error: "offline")
        let supersededInfo = TodoSupersededInfo(todoID: "todo_new", todoTitle: "Deploy panel v2",
                                                text: String(localized: "Covered by “\("Deploy panel v2")” [To-dos Line]"))

        #expect(DispatchHandoffCard.resolveUnstartedMeta(
            entry: coveredWithTitle, todo: nil, superseded: nil,
            startFailureCard: "Didn't start", fallbackFailure: "offline", sync: .init(loaded: true)
        ) == .covered(String(localized: "Covered by “\("Fix login timeout")” [To-dos Line]")))

        #expect(DispatchHandoffCard.resolveUnstartedMeta(
            entry: coveredNoTitle, todo: nil, superseded: nil,
            startFailureCard: nil, fallbackFailure: nil, sync: .init(loaded: true)
        ) == .covered(String(localized: "Covered by another task [To-dos Line]")))

        #expect(DispatchHandoffCard.resolveUnstartedMeta(
            entry: skippedOnly, todo: nil, superseded: nil,
            startFailureCard: nil, fallbackFailure: nil, sync: .init(loaded: true)
        ) == .covered(String(localized: "Skipped")))

        // Superseded failed start settles calmly instead of showing a red start failure or starting spinner.
        #expect(DispatchHandoffCard.resolveUnstartedMeta(
            entry: failedEntry, todo: TodoItem(id: "f1", title: "Deploy panel", startError: "offline"),
            superseded: supersededInfo, startFailureCard: "Didn't start: offline",
            fallbackFailure: "offline", sync: .init(loaded: true)
        ) == .covered(supersededInfo.text))

        // Genuine uncovered start failure still surfaces in red.
        #expect(DispatchHandoffCard.resolveUnstartedMeta(
            entry: failedEntry, todo: TodoItem(id: "f1", title: "Deploy panel", startError: "offline"),
            superseded: nil, startFailureCard: "Didn't start: offline",
            fallbackFailure: "offline", sync: .init(loaded: true)
        ) == .failed("Didn't start: offline"))
    }
}
