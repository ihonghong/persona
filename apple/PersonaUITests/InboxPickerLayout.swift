#if os(iOS)
import CryptoKit
import UIKit
import XCTest

extension InboxHandOffPickerTests {
    @MainActor func testDrawerBoundsAndBothPreviewOrdersLight() throws {
        try checkAppearance(.light)
    }

    @MainActor func testDrawerBoundsAndBothPreviewOrdersDark() throws {
        try checkAppearance(.dark)
    }

    @MainActor private func checkAppearance(_ appearance: XCUIDevice.Appearance) throws {
        continueAfterFailure = false
        let env = ProcessInfo.processInfo.environment
        guard let url = env["PERSONA_INBOX_DESTINATIONS"], let hub = URL(string: url),
              hub.scheme == "http", hub.host == "127.0.0.1", hub.port != nil else {
            throw XCTSkip("Requires the dedicated inbox destinations fixture")
        }
        withInboxLooks(only: appearance) { app, look in
            checkLayout(app, url: url, look: look)
        }
    }

    @MainActor private func checkLayout(_ app: XCUIApplication, url: String, look: String?) {
        let picker = InboxPickerProbe(app: app, run: look ?? "layout")
        picker.stage("launch")
        let pair = "persona://pair?url=" + url.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments += ["-pairURL", pair, "-tab", "mail", "-inbox.kind", "", "-inbox.source", "",
                                "-openInboxItem", "lark:oc_demo1:100"]
        app.launchPinned()
        picker.stage("launched")
        acceptIconAlert()
        picker.stage("target")
        let target = app.buttons["handoff-target"]
        XCTAssertTrue(target.waitForExistence(timeout: 20))
        picker.stage("capture-bar")
        captureInboxLook(app, look: look, name: "bar")
        picker.stage("drawer")
        openInboxDrawer(app, stage: { picker.stage($0) })
        picker.stage("drawer-open")
        let more = app.buttons["handoff-more"].firstMatch
        let back = app.buttons["handoff-back"].firstMatch
        let chats = app.buttons["对话"].firstMatch
        let agents = app.buttons["Agent"].firstMatch
        let screen = app.frame

        func checkDrawer() {
            picker.stage("more-ready")
            XCTAssertTrue(more.waitForExistence(timeout: 5))
            // Loading can finish before the presentation animation. Share the existing readiness budget.
            let deadline = ProcessInfo.processInfo.systemUptime + 10
            XCTAssertTrue(more.wait(for: \.isEnabled, toEqual: true, timeout: 10))
            picker.stage("hit-test")
            XCTAssertTrue(more.wait(for: \.isHittable, toEqual: true, timeout: max(0, deadline - ProcessInfo.processInfo.systemUptime)))
            XCTAssertTrue(chats.isHittable && agents.isHittable)
            picker.stage("frames")
            let tabs = chats.frame, footer = more.frame
            print("Inbox layout screen=\(screen) tabs=\(tabs) more=\(footer)")
            // Measure the controls, since SwiftUI does not expose the detent itself to XCTest.
            XCTAssertGreaterThan(tabs.midY, screen.minY + screen.height * 0.4)
            XCTAssertLessThan(tabs.midY, screen.minY + screen.height * 0.7)
            XCTAssertLessThanOrEqual(footer.maxY, screen.maxY)
            XCTAssertGreaterThan(footer.midY, screen.minY + screen.height * 0.8)
        }

        func preview(_ group: InboxPickerProbe.Group) {
            picker.stage(group.rawValue)
            let names = group.first
            let first = picker.preview(group.prefix + names[0])
            XCTAssertTrue(first.waitForExistence(timeout: 10))
            checkDrawer()
            picker.stage("capture-preview")
            captureInboxLook(app, look: look, name: group.rawValue)
            picker.stage("read-preview")
            var order = picker.order(group, more: false)
            // A lazy List may not create its last cells until the drawer expands.
            if order.count < names.count {
                picker.stage("scroll-preview")
                first.swipeUp()
                XCTAssertTrue(picker.preview(group.prefix + names[4]).waitForExistence(timeout: 5))
                order = picker.order(group, more: false)
            }
            print("Inbox preview \(group.prefix) \(order.map { group.prefix + $0 })")
            XCTAssertEqual(order, names)
            picker.openMore(group)
            picker.stage("capture-more")
            captureInboxLook(app, look: look, name: "more-" + group.rawValue)
            XCTAssertLessThan(back.frame.midY, screen.minY + screen.height * 0.25)
            picker.stage("tap-back")
            back.tap()
            XCTAssertTrue(back.waitForNonExistence(timeout: 5))
            XCTAssertTrue(first.waitForExistence(timeout: 5))
            XCTAssertTrue(more.isHittable)
            picker.stage("returned")
        }

        picker.stage("tabs")
        XCTAssertTrue(chats.waitForExistence(timeout: 5))
        if !chats.isSelected { chats.tap() }
        preview(.chats)
        picker.stage("switch-agents")
        agents.tap()
        XCTAssertTrue(app.buttons["handoff-new-agent"].waitForExistence(timeout: 5))
        preview(.agents)
        picker.stage("done")
    }
}
extension XCTestCase {
    /// Launch with the app's own window override. A changed device setting alone does not prove
    /// an already presented sheet has redrawn. Only repeat read-only UI steps, never a send.
    @MainActor func withInboxLooks(only requested: XCUIDevice.Appearance? = nil,
                                   _ inspect: (XCUIApplication, String?) -> Void) {
        let capture = ProcessInfo.processInfo.environment["INBOX_PICKER_LOOKS"] == "1"
        guard capture || requested != nil else {
            inspect(XCUIApplication(), nil)
            return
        }
        let device = XCUIDevice.shared
        let original = device.appearance
        defer { device.appearance = original }
        let appearances = requested.map { [$0] } ?? [.light, .dark]
        for appearance in appearances {
            if device.appearance != appearance { device.appearance = appearance }
            let look = appearance == .dark ? "dark" : "light"
            let app = XCUIApplication()
            app.launchArguments += ["-ui.scheme", look, "-showSameIcon", "YES"]
            defer { app.terminate() }
            inspect(app, capture ? look : nil)
        }
    }

    @MainActor func captureInboxLook(_ app: XCUIApplication, look: String?, name: String) {
        guard let look else { return }
        XCTAssertEqual(XCUIDevice.shared.appearance, look == "dark" ? .dark : .light)
        let image = app.screenshot()
        let png = image.pngRepresentation
        let shot = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
        shot.name = "inbox-\(name)-\(look)"
        shot.lifetime = .keepAlways
        add(shot)
        print("Inbox capture \(name) \(look) bytes=\(png.count) \(SHA256.hash(data: png))")

        // Sample inside the drawer, away from the dimmed page and the home indicator.
        // Report at teardown so a bad capture cannot hide an interaction failure.
        let level = inboxBrightness(image.image.cgImage)
        print("Inbox brightness \(name) \(look) median=\(level)")
        if !(look == "dark" ? (0...95).contains(level) : (160...255).contains(level)) {
            addTeardownBlock { XCTFail("Inbox appearance mismatch: \(name) \(look)") }
        }
    }

    private func inboxBrightness(_ image: CGImage?) -> Int {
        guard let image else { return -1 }
        let band = CGRect(x: 0, y: image.height * 6 / 10, width: image.width, height: image.height * 3 / 10)
        guard let crop = image.cropping(to: band) else { return -1 }
        var samples = [UInt8](repeating: 0, count: 32 * 32)
        return samples.withUnsafeMutableBytes { (buffer: UnsafeMutableRawBufferPointer) -> Int in
            guard let context = CGContext(data: buffer.baseAddress, width: 32, height: 32, bitsPerComponent: 8,
                                          bytesPerRow: 32, space: CGColorSpaceCreateDeviceGray(),
                                          bitmapInfo: CGImageAlphaInfo.none.rawValue) else { return -1 }
            context.draw(crop, in: CGRect(x: 0, y: 0, width: 32, height: 32))
            return Int(buffer.sorted()[buffer.count / 2])
        }
    }
}
#endif
