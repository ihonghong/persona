import Foundation
import Testing
@testable import Persona

/// Reminders imported as to-dos (#4009): how a reminder's due date is sent, and when a batch counts as unchanged.
struct RemindersImportTests {
    @Test func allDayReminderSendsTheDay() {
        let due = RemindersImport.due(DateComponents(year: 2026, month: 3, day: 7))
        #expect(due.date == "2026-03-07")
        #expect(due.at == nil)
    }

    @Test func timedReminderSendsTheMomentInUTC() {
        var c = DateComponents(year: 2026, month: 11, day: 11, hour: 9, minute: 30)
        c.timeZone = TimeZone(identifier: "Asia/Shanghai")
        let due = RemindersImport.due(c)
        #expect(due.at == "2026-11-11T01:30:00Z")
        #expect(due.date == nil)
    }

    @Test func noDueDateSendsNeither() {
        let due = RemindersImport.due(nil)
        #expect(due.at == nil && due.date == nil)
    }

    @Test func batchHashIgnoresOrderButNotContent() {
        let a = RemindersImport.Item(externalID: "a", title: "Milk")
        let b = RemindersImport.Item(externalID: "b", title: "Bank", dueDate: "2026-11-12")
        let one = RemindersImport.hash(RemindersImport.batches([a, b]))
        #expect(one == RemindersImport.hash(RemindersImport.batches([b, a])))
        var changed = b
        changed.title = "Call the bank"
        #expect(one != RemindersImport.hash(RemindersImport.batches([a, changed])))
    }

    /// More reminders than the hub takes at once all go, in requests of at most `batchMax` (#4023 review).
    @Test func everyReminderIsInABatch() {
        let items = (0..<2345).map { RemindersImport.Item(externalID: String(format: "%05d", $0), title: "x") }
        let batches = RemindersImport.batches(items)
        #expect(batches.map(\.items.count) == [1000, 1000, 345])
        #expect(Set(batches.flatMap(\.items).map(\.externalID)).count == 2345)
        #expect(RemindersImport.batches([]).isEmpty)
    }

    @MainActor @Test func sendUsesThePersonalTodosModuleRoute() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [TaskRouteCapabilities.personalTodosFeature]
        let path = "/api/v1/modules/personal-todos/import/reminders"
        hub.on("POST", path, json: #"{"created":1}"#)
        let batch = RemindersImport.Batch(items: [.init(externalID: "a", title: "Milk")])
        try await RemindersImport.send(batch, api: hub.client)
        #expect(hub.sent("POST", path).count == 1 && hub.sent("POST", "/api/v1/todos/import/reminders").isEmpty)
        let body = try JSONSerialization.jsonObject(with: try #require(hub.sent("POST", path).first?.body)) as? [String: Any]
        let items = try #require(body?["items"] as? [[String: Any]])
        #expect(items.first?["external_id"] as? String == "a" && items.first?["title"] as? String == "Milk")
    }

    /// Without the advertised personal-todos capability the legacy reminders route is used directly, never replayed.
    @MainActor @Test func sendWithoutTheModuleCapabilityUsesTheLegacyRoute() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos/import/reminders", json: #"{"created":1}"#)
        let batch = RemindersImport.Batch(items: [.init(externalID: "a", title: "Milk")])
        try await RemindersImport.send(batch, api: hub.client)
        #expect(hub.sent("POST", "/api/v1/todos/import/reminders").count == 1)
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/import/reminders").isEmpty)
    }
}
