import Foundation
import LoomCore
import LoomCompiler
import XCTest
import PersonaMacKit
@testable import PersonaMacLoom

/// Every screen compiles against the Persona profile, every string key it uses exists in all three languages,
/// and the JSON bridge round-trips hub payloads. The screens' behaviour tests (`*.test.loom`) run with
/// `loomc test --profile Sources/PersonaMacLoom/Profile` on macOS.
final class ScreenTests: XCTestCase {
    @MainActor
    func testEveryScreenCompiles() throws {
        let profile = try loadBundledProfile()
        XCTAssertGreaterThanOrEqual(profile.screens.count, 15)
        XCTAssertEqual(profile.screens, profile.screens.sorted())
        XCTAssertThrowsError(try profile.source(of: "sidebar.test"))
        for screen in profile.screens {
            XCTAssertNoThrow(try profile.compile(screen), screen)
        }
    }

    func testStringTablesMatchAndCoverTheScreens() async throws {
        let profile = try await PersonaProfile.bundled()
        let english = Set((profile.strings["en"] ?? [:]).keys)
        for language in PersonaProfile.languages {
            XCTAssertEqual(Set((profile.strings[language] ?? [:]).keys), english, language)
        }
        let pattern = try NSRegularExpression(pattern: #"l10n\("([A-Za-z0-9_.]+)""#)
        let sources = try profile.screens.map { ($0, try profile.source(of: $0)) }
        for (screen, text) in sources + [("prelude", profile.prelude)] {
            for match in pattern.matches(in: text, range: NSRange(text.startIndex..., in: text)) {
                guard let range = Range(match.range(at: 1), in: text) else { continue }
                let key = String(text[range])
                if key.hasSuffix(".") { continue }
                XCTAssertTrue(english.contains(key), "\(screen) uses missing key \(key)")
            }
        }
        for code in ["bad_path", "unreachable", "pin_mismatch", "unauthorized", "http", "bad_response", "app_too_old", "hub_too_old"] {
            XCTAssertTrue(english.contains("Error.\(code)"), code)
        }
        for key in [
            "Link.AppTooOld", "Link.HubTooOld",
            "Compat.AppTooOld.Title", "Compat.AppTooOld.Body", "Compat.AppTooOld.OpenWeb",
            "Compat.HubTooOld.Title", "Compat.HubTooOld.Body", "Compat.HubTooOld.OpenSettings",
            "Compat.CheckAgain", "Compat.Checking",
            "Compat.MacVersion", "Compat.HubVersion",
            "Compat.Menu.AppTooOld", "Compat.Menu.HubTooOld",
        ] {
            XCTAssertTrue(english.contains(key), "missing compatibility key \(key)")
        }
        for error in DictationError.allCases {
            XCTAssertTrue(english.contains("Dictation.Error.\(error.rawValue)"), error.rawValue)
        }
        for key in DictationKey.allCases {
            XCTAssertTrue(english.contains("Dictation.Key.\(key.rawValue)"), key.rawValue)
        }
        XCTAssertEqual(profile.errorCode("conflict"), "http")
        XCTAssertEqual(profile.errorCode("unreachable"), "unreachable")
    }

    func testLanguageFallback() async throws {
        let profile = try await PersonaProfile.bundled()
        XCTAssertEqual(profile.strings(for: ["zh-Hans-CN"])["Nav.Todos"], "待办")
        XCTAssertEqual(profile.strings(for: ["ja-JP"])["Nav.Settings"], "設定")
        XCTAssertEqual(profile.strings(for: ["fr"])["Nav.Settings"], "Settings")
    }

    func testJSONBridgeRoundTrips() throws {
        let json = #"{"a":1,"b":1.5,"c":true,"d":null,"e":["x",{"f":false}]}"#
        let value = try ValueJSON.value(data: Data(json.utf8))
        guard case let .record(r) = value else { return XCTFail("not a record") }
        XCTAssertEqual(r["a"], .int(1))
        XCTAssertEqual(r["b"], .double(1.5))
        XCTAssertEqual(r["c"], .bool(true))
        XCTAssertEqual(r["d"], .null)
        let back = try JSONSerialization.data(withJSONObject: ValueJSON.object(value), options: [.sortedKeys])
        XCTAssertEqual(try ValueJSON.value(data: back), value)
    }

    @MainActor
    func testSidebarCompilesAndAcceptsIncompatibleLinkStates() throws {
        let profile = try loadBundledProfile()
        let libs = profile.libraries()
        let doc = try Document(data: profile.compile("sidebar", libraries: libs).encoded())
        let runtime = LoomRuntime(document: doc, libraries: libs, trust: .app)
        runtime.set("link", .string("app_too_old"))
        XCTAssertEqual(runtime.value(of: "link"), .string("app_too_old"))
        runtime.set("link", .string("hub_too_old"))
        XCTAssertEqual(runtime.value(of: "link"), .string("hub_too_old"))
        // Direction badge starts hidden by default and follows the shell placement projection.
        XCTAssertEqual(runtime.value(of: "directionMarkVisible"), .bool(false))
        runtime.set("directionMarkVisible", .bool(true))
        XCTAssertEqual(runtime.value(of: "directionMarkVisible"), .bool(true))
    }

    @MainActor
    func testSessionAndPersonaKeepEssentialControlsWhenOptionalPlacementsAreHidden() throws {
        let profile = try loadBundledProfile()
        let libs = profile.libraries()

        let sessionDoc = try Document(data: profile.compile("session", libraries: libs).encoded())
        let sessionRuntime = LoomRuntime(document: sessionDoc, libraries: libs, trust: .app)
        sessionRuntime.set("terminalPlacement", .string("hidden"))
        sessionRuntime.set("savedPromptChoices", .list([]))
        sessionRuntime.set("draft", .string("continue"))
        sessionRuntime.set("cards", .list([.record(["id": .string("card-1"), "kind": .string("permission"), "summary": .string("Allow command")])]))
        XCTAssertEqual(sessionRuntime.value(of: "terminalPlacement"), .string("hidden"))
        XCTAssertEqual(sessionRuntime.value(of: "draft"), .string("continue"))
        XCTAssertEqual(sessionRuntime.value(of: "cards")?.asList?.count, 1)

        let personaDoc = try Document(data: profile.compile("persona", libraries: libs).encoded())
        let personaRuntime = LoomRuntime(document: personaDoc, libraries: libs, trust: .app)
        personaRuntime.set("savedPromptChoices", .list([]))
        personaRuntime.set("draft", .string("hello"))
        XCTAssertEqual(personaRuntime.value(of: "draft"), .string("hello"))
    }
}
