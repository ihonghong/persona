import Foundation
import Testing
import PersonaWire

struct DirectionClearWireTests {
    private func refusal(_ code: String) throws -> DirectionClearRefusal {
        let body = #"{"code":"\#(code)","message":"The hub's own words","state":null}"#
        return try JSON.decoder.decode(DirectionClearRefusal.self, from: Data(body.utf8))
    }

    @Test(arguments: [
        ("segment_confirmation_required", DirectionClearRefusal.Code.confirmationRequired),
        ("segment_confirmation_expired", .confirmationExpired),
        ("segment_turn_changed", .turnChanged),
        ("segment_interaction_pending", .interactionPending),
        ("segment_clear_epoch_changed", .epochChanged),
        ("segment_clear_unsupported", .unsupported),
        ("segment_clear_ineligible", .ineligible),
        ("segment_clear_not_logged_in", .notLoggedIn),
    ])
    func everyServerRefusalCodeDecodesToItsOwnCase(wire: String, code: DirectionClearRefusal.Code) throws {
        let answer = try refusal(wire)
        #expect(answer.code == code)
        #expect(code.rawValue == wire)
        #expect(answer.message == "The hub's own words")
    }

    @Test func aSignedOutConnectionKeepsTheHubsMessage() throws {
        let body = #"{"code":"segment_clear_not_logged_in","message":"Sign in to Claude Code on this computer, then clear again.","launcher":"claude"}"#
        let answer = try JSON.decoder.decode(DirectionClearRefusal.self, from: Data(body.utf8))
        #expect(answer.code == .notLoggedIn)
        #expect(answer.message == "Sign in to Claude Code on this computer, then clear again.")
        #expect(answer.state == nil && answer.confirmationToken == nil)
    }

    @Test func aCodeFromANewerHubStaysUnknown() throws {
        #expect(try refusal("segment_clear_something_new").code == .unknown)
    }
}
