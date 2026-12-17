import XCTest

/// The Hand to AI sheet of an item page (#2121): after an item from one sender goes to a New Chat, the next item from that
/// sender opens the sheet with New Chat chosen and marked Last time. Against scripts/mock/mock_hub.py with
/// MOCK_INBOX_EVENTS=legacy MOCK_EVENT_MUTES=1 (items without event fields open the page with the action bar and this sheet;
/// the two system notifications share a sender), `TEST_RUNNER_PERSONA_MOCK_HUB`; `TEST_RUNNER_PERSONA_SHOTS` saves the
/// screenshot, `TEST_RUNNER_PERSONA_SHOTS_APPEARANCE` only names it.
final class InboxHandOffSheetTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor func testTheSheetStartsWhereTheSenderWentLastTime() throws {
        let hub = try mockHub()
        let app = XCUIApplication()
        let sheet = open(app, hub, item: "mail:a1:ci:77", run: "send")
        let target = app.buttons["handoff-target"]
        sheet.waitFor(target, stage: "target")
        openInboxDrawer(app, timeout: 20)
        let newChat = inboxChoice(app, "handoff-new", "新对话")
        XCTAssertFalse(lastTime(app).exists, "Last time before anything went from this sender")
        newChat.tap()
        XCTAssertTrue(app.buttons["handoff-more"].waitForNonExistence(timeout: 5), inboxControls(app))
        XCTAssertEqual(target.value as? String, "新对话", inboxControls(app))
        sheet.send.tap()
        XCTAssertTrue(app.buttons["发送"].waitForNonExistence(timeout: 15), inboxControls(app))
        app.terminate()

        withInboxLooks { app, look in
            checkRestored(app, hub: hub, look: look)
        }
    }

    @MainActor private func checkRestored(_ app: XCUIApplication, hub: String, look: String?) {
        let sheet = open(app, hub, item: "mail:a1:notice:110", run: "restore-" + (look ?? "default"))
        let again = app.buttons["handoff-target"]
        sheet.waitFor(again, stage: "target")
        let restored = XCTNSPredicateExpectation(predicate: NSPredicate(format: "value CONTAINS %@", "上次"), object: again)
        XCTAssertEqual(XCTWaiter.wait(for: [restored], timeout: 5), .completed, inboxControls(app))
        openInboxDrawer(app)
        let selected = inboxChoice(app, "handoff-new", "新对话")
        shot(app, "sheet-last-time")
        captureInboxLook(app, look: look, name: "sheet-picker")
        XCTAssertTrue(selected.isSelected, inboxControls(app))
    }

    @MainActor func testChoosingInTheSheetLeavesTheInstructionsUnsent() throws {
        let hub = try mockHub()
        withInboxLooks { app, look in
            checkDraft(app, hub: hub, look: look)
        }
    }

    @MainActor private func checkDraft(_ app: XCUIApplication, hub: String, look: String?) {
        let sheet = open(app, hub, item: "mail:a1:ci:77", run: "draft-" + (look ?? "default"))
        // A vertical SwiftUI TextField can expose either editing role. A label or the bar's field cannot take its place.
        let field = app.descendants(matching: .any).matching(NSPredicate(
            format: "identifier == %@ AND elementType IN %@", "handoff-instruction",
            [XCUIElement.ElementType.textField.rawValue, XCUIElement.ElementType.textView.rawValue])).element
        sheet.waitFor(field, stage: "editor", hittable: true)
        sheet.stage("capture")
        captureInboxLook(app, look: look, name: "sheet")
        sheet.stage("focus")
        field.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), sheet.state())
        sheet.stage("input")
        field.typeText("Keep my instructions")
        XCTAssertTrue((field.value as? String)?.contains("Keep my instructions") == true, sheet.state())
        sheet.stage("choose")
        openInboxDrawer(app)
        inboxChoice(app, "handoff-main", "主对话").tap()
        XCTAssertTrue(app.buttons["handoff-more"].waitForNonExistence(timeout: 5), inboxControls(app))
        XCTAssertEqual(app.buttons["handoff-target"].value as? String, "主对话", inboxControls(app))
        sheet.stage("draft")
        XCTAssertTrue(field.waitForExistence(timeout: 5), sheet.state())
        XCTAssertTrue((field.value as? String)?.contains("Keep my instructions") == true, inboxControls(app))
        XCTAssertTrue(sheet.send.exists, sheet.state())
        sheet.stage("done")
    }

    // MARK: - Helpers

    /// The Last time chip, on its own or folded into its row's label.
    @MainActor private func lastTime(_ app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "上次")).firstMatch
    }

    @MainActor private func open(_ app: XCUIApplication, _ hub: String, item: String, run: String) -> Sheet {
        let start = ProcessInfo.processInfo.systemUptime
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments += ["-pairURL", pair, "-tab", "mail", "-inbox.kind", "", "-inbox.source", "",
                                "-openInboxItem", item]
        print("Inbox sheet \(run) launch ms=0")
        app.launchPinned()
        acceptIconAlert()

        // Use the legacy item's real action once its navigation transition has finished.
        let sheet = Sheet(app: app, run: run, start: start)
        let entry = app.buttons["交给 AI"]
        sheet.waitFor(entry, stage: "entry", hittable: true)
        sheet.stage("tap")
        entry.tap()
        sheet.waitFor(sheet.send, stage: "navigation")
        return sheet
    }

    @MainActor private struct Sheet {
        let app: XCUIApplication
        let run: String
        let start: TimeInterval
        let deadline = ProcessInfo.processInfo.systemUptime + 20

        var send: XCUIElement { app.navigationBars["交给 AI"].buttons["发送"] }

        func stage(_ name: String) {
            let ms = Int((ProcessInfo.processInfo.systemUptime - start) * 1000)
            print("Inbox sheet \(run) \(name) ms=\(ms)")
        }

        func waitFor(_ element: XCUIElement, stage name: String, hittable: Bool = false,
                     file: StaticString = #filePath, line: UInt = #line) {
            stage(name)
            var remaining: TimeInterval { deadline - ProcessInfo.processInfo.systemUptime }
            XCTAssertTrue(element.waitForExistence(timeout: max(0, remaining)), state(), file: file, line: line)
            if hittable {
                XCTAssertTrue(element.wait(for: \.isHittable, toEqual: true, timeout: max(0, remaining)) && element.isEnabled,
                              state(), file: file, line: line)
            }
        }

        // One failure snapshot. Never log a label, field value or hierarchy.
        func state() -> String {
            stage("failure")
            guard let root = try? app.snapshot() else { return "Inbox sheet snapshot unavailable" }
            var entry = 0, nav = 0, send = 0, marker = 0, field = 0, view = 0, prompt = 0, bar = 0, target = 0, keyboard = 0
            func visit(_ node: XCUIElementSnapshot, inSheet: Bool) {
                let title = node.elementType == .navigationBar && (node.identifier == "交给 AI" || node.label == "交给 AI")
                if title { nav += 1 }
                if node.elementType == .button {
                    if node.label == "交给 AI" { entry += 1 }
                    if inSheet && node.label == "发送" { send += 1 }
                    if node.identifier == "handoff-target" { target += 1 }
                }
                if node.identifier == "handoff-instruction" {
                    marker += 1
                    if node.elementType == .textField { field += 1 }
                    if node.elementType == .textView { view += 1 }
                }
                if (node.elementType == .textField || node.elementType == .textView),
                   node.placeholderValue == "总结一下，告诉我要做什么，给出建议的回复" { prompt += 1 }
                if node.identifier == "handoff-field" { bar += 1 }
                if node.elementType == .keyboard { keyboard += 1 }
                for child in node.children { visit(child, inSheet: inSheet || title) }
            }
            visit(root, inSheet: false)
            return "Inbox sheet counts entry=\(entry) nav=\(nav) send=\(send) marker=\(marker) field=\(field) view=\(view)"
                + " prompt=\(prompt) bar=\(bar) target=\(target) keyboard=\(keyboard)"
        }
    }

    private func mockHub() throws -> String {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_INBOX_EVENTS=legacy MOCK_EVENT_MUTES=1 (PERSONA_MOCK_HUB)")
        }
        return hub
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        let png = app.screenshot().pngRepresentation
        let a = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        let env = ProcessInfo.processInfo.environment
        if let dir = env["PERSONA_SHOTS"] {
            let look = env["PERSONA_SHOTS_APPEARANCE"].map { "-" + $0 } ?? ""
            try? png.write(to: URL(fileURLWithPath: dir).appending(path: "handoff-\(name)-\(UITestStyle.name)\(look).png"))
        }
    }
}
