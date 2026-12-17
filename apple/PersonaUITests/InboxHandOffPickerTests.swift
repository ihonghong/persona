#if os(iOS)
import XCTest

/// Run with Fixtures/inbox_destinations_hub.py and a clean simulator. Only that fixture
/// accepts this queue request and reports the session attached to its synthetic receipt.
final class InboxHandOffPickerTests: XCTestCase {
    private struct Log: Decodable {
        let sessions: [[String: String]]
        let polls: Int
    }

    @MainActor func testSearchOffersAndFollowTheOriginalReceipt() async throws {
        continueAfterFailure = false
        let env = ProcessInfo.processInfo.environment
        guard let url = env["PERSONA_INBOX_DESTINATIONS"], let hub = URL(string: url),
              hub.scheme == "http", hub.host == "127.0.0.1", hub.port != nil else {
            throw XCTSkip("Requires the dedicated inbox destinations fixture")
        }
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + url.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "mail", "-inbox.kind", "", "-inbox.source", "",
                               "-openInboxItem", "lark:oc_demo1:100"]
        app.launchPinned()
        acceptIconAlert()

        let picker = InboxPickerProbe(app: app, run: "interaction")
        func capture(_ name: String) {
            let image = XCTAttachment(screenshot: app.screenshot())
            image.name = name
            image.lifetime = .keepAlways
            add(image)
        }
        func log() async throws -> Log {
            let (data, _) = try await URLSession.shared.data(from: hub.appending(path: "mock/inbox-destinations"))
            return try JSONDecoder().decode(Log.self, from: data)
        }

        let field = app.textFields["handoff-field"]
        let target = app.buttons["handoff-target"]
        XCTAssertTrue(field.waitForExistence(timeout: 20))
        field.tap()
        field.typeText("Keep this")
        openInboxDrawer(app)
        XCTAssertTrue(picker.preview("Topic 7").waitForExistence(timeout: 10))
        XCTAssertLessThan(picker.preview("Topic 7").frame.minY, picker.preview("Topic 6").frame.minY)
        capture("pinned-chats")
        picker.openMore(.chats)
        let filter = app.searchFields.firstMatch
        XCTAssertTrue(filter.waitForExistence(timeout: 5))
        picker.stage("blocked")
        filter.tap()
        filter.typeText("Blocked")
        for (name, reason) in [("archived", "已归档"), ("stopped", "已停止"), ("read_only", "只读")] {
            let disabled = picker.result("Blocked " + name)
            XCTAssertTrue(disabled.waitForExistence(timeout: 5))
            XCTAssertFalse(disabled.isEnabled)
            XCTAssertTrue(disabled.label.contains(reason))
        }
        capture("unavailable")
        app.buttons["handoff-back"].tap()
        let agents = app.buttons["Agent"].firstMatch
        XCTAssertTrue(agents.waitForExistence(timeout: 5))
        agents.tap()
        XCTAssertTrue(picker.preview("Worker 15").waitForExistence(timeout: 10))
        XCTAssertLessThan(picker.preview("Worker 15").frame.minY, picker.preview("Worker 14").frame.minY)
        picker.openMore(.agents)
        let workers = app.searchFields.firstMatch
        XCTAssertTrue(workers.waitForExistence(timeout: 5))
        picker.stage("worker")
        workers.tap()
        workers.typeText("Worker 13")
        XCTAssertTrue(picker.result("Worker 04").waitForNonExistence(timeout: 5))
        let older = picker.result("Worker 13")
        XCTAssertTrue(older.waitForExistence(timeout: 5))
        XCTAssertEqual(picker.order(.agents, more: true), ["13"])
        older.tap()
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        XCTAssertEqual(target.value as? String, "Worker 13")
        XCTAssertEqual(field.value as? String, "Keep this")

        openInboxDrawer(app)
        XCTAssertTrue(app.buttons["handoff-new-agent"].waitForExistence(timeout: 5))
        let chats = app.buttons["对话"].firstMatch
        XCTAssertTrue(chats.waitForExistence(timeout: 5))
        chats.tap()
        XCTAssertTrue(picker.preview("Topic 7").waitForExistence(timeout: 10))
        picker.openMore(.chats)
        let history = app.searchFields.firstMatch
        XCTAssertTrue(history.waitForExistence(timeout: 5))
        picker.stage("history")
        history.tap()
        history.typeText("lapis")
        let hit = picker.result("Topic 7")
        XCTAssertTrue(hit.waitForExistence(timeout: 10))
        XCTAssertTrue(hit.label.contains("lapis"))
        XCTAssertFalse(picker.result("Topic 8").exists)
        XCTAssertEqual(picker.order(.chats, more: true), ["7"])
        capture("history-hit")
        hit.tap()
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        XCTAssertEqual(target.value as? String, "Topic 7")
        XCTAssertEqual(field.value as? String, "Keep this")
        let before = try await log()
        XCTAssertTrue(before.sessions.isEmpty)
        picker.stage("receipt")
        app.buttons["handoff-send"].tap()
        XCTAssertTrue(app.buttons["toast-secondary"].waitForExistence(timeout: 3))
        XCTAssertTrue(app.staticTexts["已交给Topic 7"].waitForExistence(timeout: 15))
        let after = try await log()
        XCTAssertEqual(after.sessions, [["machine_id": "server", "session_id": "ch-7"]])
        XCTAssertEqual(after.polls, 1)
        picker.stage("done")
    }
}

/// Only the dedicated synthetic fixture uses these numbered titles. A covered drawer may
/// remain in the accessibility tree while More is presented.
@MainActor struct InboxPickerProbe {
    enum Group: String {
        case chats, agents

        var prefix: String { self == .chats ? "Topic " : "Worker " }
        var first: [String] { self == .chats ? ["7", "6", "1", "2", "3"] : ["15", "14", "01", "02", "03"] }
        var remaining: [String] { self == .chats ? ["4", "5"] : (4...13).map { String(format: "%02d", $0) } }
    }

    let app: XCUIApplication
    let run: String
    let start = ProcessInfo.processInfo.systemUptime

    func stage(_ step: String) {
        let ms = Int((ProcessInfo.processInfo.systemUptime - start) * 1000)
        print("Inbox picker \(run) \(step) ms=\(ms)")
    }

    func preview(_ title: String) -> XCUIElement {
        app.buttons.matching(identifier: "handoff-destination").matching(NSPredicate(format: "label CONTAINS %@", title)).firstMatch
    }

    func result(_ title: String) -> XCUIElement {
        app.buttons.matching(identifier: "handoff-result").matching(NSPredicate(format: "label CONTAINS %@", title)).firstMatch
    }

    /// A single snapshot avoids asking the simulator to resolve every label again by index.
    func order(_ group: Group, more: Bool) -> [String] {
        guard let root = try? app.snapshot() else {
            XCTFail("Missing picker snapshot")
            return []
        }
        var drawer = [String](), results = [String]()
        func visit(_ node: XCUIElementSnapshot) {
            if node.elementType == .button {
                if node.identifier == "handoff-destination" { drawer.append(node.label) }
                if node.identifier == "handoff-result" { results.append(node.label) }
            }
            node.children.forEach(visit)
        }
        visit(root)
        print("Inbox rows \(group.rawValue) drawer=\(drawer.count) results=\(results.count)")
        let labels = more ? results : drawer
        let ids = labels.map { label in
            guard let range = label.range(of: group.prefix) else { return "?" }
            return String(label[range.upperBound...].prefix(while: \.isNumber))
        }
        if more {
            print("Inbox results \(group.rawValue) \(ids)")
        }
        return ids
    }

    func openMore(_ group: Group) {
        stage(group.rawValue)
        let more = app.buttons["handoff-more"].firstMatch
        XCTAssertTrue(more.waitForExistence(timeout: 5))
        XCTAssertTrue(more.wait(for: \.isEnabled, toEqual: true, timeout: 10))
        XCTAssertTrue(more.isHittable)
        stage("tap-more")
        more.tap()
        stage("back-control")
        let back = app.buttons["handoff-back"].firstMatch
        XCTAssertTrue(back.waitForExistence(timeout: 5))
        XCTAssertTrue(back.isHittable)
        stage("first-result")
        let expected = group.remaining
        let first = result(group.prefix + expected[0])
        XCTAssertTrue(first.waitForExistence(timeout: 5))
        XCTAssertTrue(first.isHittable)
        stage("read-results")
        let top = order(group, more: true)
        XCTAssertTrue(Set(top).isDisjoint(with: group.first))
        if group == .agents && top.count < expected.count {
            XCTAssertFalse(top.isEmpty)
            XCTAssertEqual(top, Array(expected.prefix(top.count)))
            // A lazy list may only have materialized the first screen of Agents.
            stage("scroll-results")
            first.swipeUp()
            let bottom = order(group, more: true)
            XCTAssertEqual(bottom, Array(expected.suffix(bottom.count)))
            XCTAssertGreaterThanOrEqual(top.count + bottom.count, expected.count)
        } else {
            XCTAssertEqual(top, expected)
        }
        stage("results-checked")
    }
}
#endif
