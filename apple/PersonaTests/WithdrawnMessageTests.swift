import Foundation
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// A message Claude Code took back before answering it (#24231, docs/protocol/protocol.md "Withdrawn messages"): Esc,
/// or the app's Interrupt, before any reply puts its words back into Claude's input box and the hub marks its items
/// `withdrawn`. No device draws it or waits for a reply to it; the device that sent it gets its words and pictures back
/// in its composer, once, while it is still the newest message of the owner's; a device that did not send it puts
/// nothing back.
@MainActor
@Suite(.serialized)
struct WithdrawnMessageTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    /// Its own chat: drafts are kept app-wide (`AppModel.savedDrafts`), not in the test's folder.
    private let key = SessionKey(machineID: "m", sessionID: "withdrawn-\(UUID().uuidString)")
    /// The app's disk: a folder of the test's own (#1637).
    private let folder = FileManager.default.temporaryDirectory.appending(path: "withdrawn-\(UUID().uuidString)")

    private func item(_ seq: Int, _ kind: ItemKind = .text, role: String = "user", text: String? = nil, part: Int = 0,
                      ts: Date? = nil, client: UUID? = nil, withdrawn: Bool = false, image: ImagePayload? = nil) -> Item {
        var it = Item(id: "l\(seq)#\(part)", seq: seq, ts: ts, role: role, kind: kind, text: text, toolUseID: nil,
                      toolName: nil, toolInput: nil, isError: nil, image: image)
        it.clientMsgID = client?.uuidString
        if withdrawn { it.withdrawn = true }
        return it
    }

    /// A finished exchange.
    private func before() -> [Item] {
        [item(1, text: "What time is it in Lisbon?", ts: now.addingTimeInterval(-600)),
         item(2, role: "assistant", text: "It is 14:05 there.", ts: now.addingTimeInterval(-590))]
    }

    /// The transcript's copy of `p` at line 3: its words, and a picture when it carried one.
    private func copy(of p: PendingMessage, withdrawn: Bool = false) -> [Item] {
        var out = [item(3, text: p.text, ts: now.addingTimeInterval(-3), client: p.id, withdrawn: withdrawn)]
        if let photo = p.images.first {
            out.append(item(3, .image, part: 1, ts: now.addingTimeInterval(-3), client: p.id, withdrawn: withdrawn, image: photo))
        }
        return out
    }

    private func photo() throws -> ImagePayload {
        let image = UIGraphicsImageRenderer(size: CGSize(width: 2, height: 2)).image { _ in }
        return ImagePayload(mime: "image/png", data: try #require(image.pngData()).base64EncodedString())
    }

    private func sent(_ text: String, images: [ImagePayload] = []) -> PendingMessage {
        var p = PendingMessage(text: text, images: images)
        p.state = .sent
        return p
    }

    private func rebuilt(_ store: ChatStore) async {
        for _ in 0..<400 where store.isRebuilding { try? await Task.sleep(for: .milliseconds(5)) }
    }

    private static let agent = "Claude"
    private var notice: String { String(localized: "Interrupted before \(Self.agent) replied. Your message is back in the input box.") }

    /// Leaves no draft of this chat behind in the app-wide drafts file, nor the test's folder.
    private func clean(_ models: AppModel...) {
        for model in models { model.drafts[key] = nil }
        try? FileManager.default.removeItem(at: folder)
    }

    // MARK: The wire

    @Test func decodesWithdrawnAndReadsItsAbsenceAsNot() throws {
        let marked = #"{"id":"l3#0","seq":3,"role":"user","kind":"text","text":"Plan it","client_msg_id":"A","withdrawn":true}"#
        let plain = #"{"id":"l3#0","seq":3,"role":"user","kind":"text","text":"Plan it"}"#
        #expect(try JSON.decoder.decode(Item.self, from: Data(marked.utf8)).isWithdrawn)
        #expect(try !JSON.decoder.decode(Item.self, from: Data(plain.utf8)).isWithdrawn, "an older hub leaves it out: sent")
        // The chat cache keeps it.
        let cached = try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(JSON.decoder.decode(Item.self, from: Data(marked.utf8))))
        #expect(cached.isWithdrawn)
    }

    // MARK: (a) Not drawn, no turn, nothing awaited

    @Test func aWithdrawnMessageIsNotDrawnAndStartsNoTurn() {
        let id = UUID()
        let withdrawn = before() + [item(3, text: "Book a table", ts: now.addingTimeInterval(-3), client: id, withdrawn: true),
                                    item(3, .image, part: 1, ts: now.addingTimeInterval(-3), client: id, withdrawn: true,
                                         image: ImagePayload(mime: "image/png", data: "eA=="))]
        let sentOnly = before() + [item(3, text: "Book a table", ts: now.addingTimeInterval(-3), client: id)]

        let blocks = ChatStore.rebuild(withdrawn, settled: nil).blocks
        #expect(blocks.map(\.id) == ["turn-l1#0"], "no turn opens with it")
        guard case .turn(let t)? = blocks.last else { Issue.record("expected the finished turn"); return }
        #expect(t.answer?.id == "l2#0")
        let lines = ChatLines(openWork: []).build(blocks, live: nil)
        #expect(lines.map(\.id) == ["l1#0", "l2#0"], "neither its words nor its picture are drawn")
        #expect(ChatStore.buildRows(withdrawn.filter { $0.seq == 3 }).isEmpty)

        // Not a reply awaited: sent, the same message would be the running turn before the hub says working (#3853).
        let control = ChatStore.rebuild(sentOnly, settled: nil).blocks
        #expect(ChatAwaitingTurn.of(pending: [], last: control.last, status: .idle, failedSince: nil, now: now) == .echoed(id: "l3#0"))
        #expect(ChatAwaitingTurn.of(pending: [], last: blocks.last, status: .idle, failedSince: nil, now: now) == .none)
        #expect(ChatAwaitingTurn.deadline(pending: [], last: blocks.last) == nil)

        // The rows built before it turned withdrawn are not reused for it.
        let settled = ChatStore.rebuild(sentOnly, settled: nil).settled
        #expect(ChatStore.rebuild(withdrawn, settled: settled).blocks.map(\.id) == ["turn-l1#0"])
        #expect(!LiveText.opens(withdrawn[2]), "nor does it open an exchange for an agent's live reply")
    }

    /// The store keeps it (history, search), settles its send — no Sending, no Processing, no failed bubble — and says
    /// it was withdrawn once, whether its copy came withdrawn or turned withdrawn later.
    @Test(arguments: [false, true])
    func theStoreSettlesTheSendAndKeepsTheItems(echoedFirst: Bool) async {
        defer { try? FileManager.default.removeItem(at: folder) }
        let store = ChatStore(key: key, cacheFolder: folder)
        var told: [String] = []
        var arrived: [UUID] = []
        store.onWithdrawn = { told += $0 }
        store.onArrivedMessages = { arrived += $0.map(\.id) }
        store.apply(before(), span: ItemSpan())
        let p = sent("Book a table")
        store.pending = [p]
        store.beginSendFeedback(p)
        store.settleSendFeedback(p.id, state: .sent)
        #expect(store.sendFeedback?.phase == .processing)

        if echoedFirst {
            store.apply(copy(of: p), span: ItemSpan())
            #expect(store.pending.isEmpty)
            #expect(store.sendFeedback?.phase == .processing, "an echo alone ends nothing")
            #expect(told.isEmpty)
            await rebuilt(store) // its rows are in: its bubble no longer drawn as arriving
            #expect(store.blocks.map(\.id) == ["turn-l1#0", "turn-l3#0"])
        }
        store.apply(copy(of: p, withdrawn: true), span: ItemSpan())
        #expect(store.pending.isEmpty)
        #expect(store.arriving.isEmpty, "its bubble is not drawn while the rows are built")
        #expect(store.sendFeedback?.phase == .finished)
        #expect(told == [p.id.uuidString], "its words and its picture are one message")
        #expect(arrived == [p.id])
        #expect(store.items.filter(\.isWithdrawn).map(\.id) == ["l3#0"])
        #expect(store.lastPromptID == "l1#0")

        // The same page again (a reconnect) says nothing new; a late answer to the send neither revives nor fails it.
        store.apply(copy(of: p, withdrawn: true), span: ItemSpan())
        #expect(told.count == 1)
        store.settleSendFeedback(p.id, state: .sent)
        store.settleSendFeedback(p.id, state: .failed)
        #expect(store.sendFeedback?.phase == .finished)
        #expect(store.pending.isEmpty)

        await rebuilt(store)
        #expect(store.blocks.map(\.id) == ["turn-l1#0"])
        #expect(store.images.isEmpty)
    }

    // MARK: (b) The sending device gets it back, once

    @Test func theSendingDeviceGetsItsWordsAndPictureBackOnce() async throws {
        let model = AppModel(stateFolder: folder)
        defer { clean(model) }
        let store = model.chat(key)
        store.apply(before(), span: ItemSpan())
        let p = sent("Book a table for two at eight", images: [try photo()])
        store.pending = [p]
        store.apply(copy(of: p), span: ItemSpan())
        #expect(store.pending.isEmpty)
        model.drafts[key] = "Also ask about parking"

        store.replace(with: before() + copy(of: p, withdrawn: true), hasMore: false, span: ItemSpan(history: "h.w1", to: 3))
        await model.withdrawals?.value
        #expect(model.drafts[key] == "Also ask about parking\nBook a table for two at eight", "added under what the box held")
        #expect(model.composerAttachments(key).images.count == 1)
        #expect(model.composerAttachments(key).images.first?.1.data == p.images[0].data)
        #expect(model.toast?.message == notice)
        #expect(model.toast?.style == .info)

        // (d) The chat read again brings it again: it is not put back twice.
        model.toast = nil
        store.replace(with: before() + copy(of: p, withdrawn: true), hasMore: false, span: ItemSpan(history: "h.w1", to: 3))
        await model.withdrawals?.value
        #expect(model.drafts[key] == "Also ask about parking\nBook a table for two at eight")
        #expect(model.composerAttachments(key).images.count == 1)
        #expect(model.toast == nil)
    }

    // MARK: (c) Another device puts nothing back

    @Test func aDeviceThatDidNotSendItPutsNothingBack() async {
        let model = AppModel(stateFolder: folder)
        defer { clean(model) }
        let store = model.chat(key)
        // Typed on the computer, or sent from another phone: this one has no record of the id.
        store.apply(before() + [item(3, text: "Book a table", ts: now, client: UUID(), withdrawn: true)], span: ItemSpan())
        await model.withdrawals?.value
        #expect(model.drafts[key] == nil)
        #expect(model.composerAttachments(key).images.isEmpty)
        #expect(model.toast == nil)
        await rebuilt(store)
        #expect(store.blocks.map(\.id) == ["turn-l1#0"], "it only stops drawing it")
    }

    // MARK: (d) Across a relaunch

    @Test func aRelaunchDoesNotPutItBackAgain() async throws {
        let p = sent("Book a table")
        let first = AppModel(stateFolder: folder)
        defer { clean(first) }
        first.chat(key).apply(before(), span: ItemSpan())
        first.chat(key).pending = [p]
        first.chat(key).apply(copy(of: p, withdrawn: true), span: ItemSpan())
        await first.withdrawals?.value
        #expect(first.drafts[key] == "Book a table")
        first.drafts[key] = nil // sent again, say: the relaunched app's composer starts empty (drafts are app-wide)
        try await Task.sleep(for: .milliseconds(800)) // its record written (300 ms after a change)

        let second = AppModel(stateFolder: folder)
        defer { clean(second) }
        second.restoreOwnSends()
        await second.ownSendsLoad?.value
        second.chat(key).replace(with: before() + copy(of: p, withdrawn: true), hasMore: false, span: ItemSpan(history: "h.w1", to: 3))
        await second.withdrawals?.value
        #expect(second.drafts[key] == nil)
        #expect(second.toast == nil)
    }

    /// Sent, its copy in, then the app ended before Claude took it back: the words come back after the relaunch, the
    /// pictures (kept in memory only) do not; they are still in Claude's input box.
    @Test func wordsComeBackAfterARelaunchBetweenTheSendAndTheWithdrawal() async throws {
        let p = sent("Book a table", images: [try photo()])
        let first = AppModel(stateFolder: folder)
        defer { clean(first) }
        first.chat(key).apply(before(), span: ItemSpan())
        first.chat(key).pending = [p]
        first.chat(key).apply(copy(of: p), span: ItemSpan())
        try await Task.sleep(for: .milliseconds(800))

        let second = AppModel(stateFolder: folder)
        defer { clean(second) }
        second.restoreOwnSends() // not awaited: the withdrawal waits for it
        second.chat(key).replace(with: before() + copy(of: p, withdrawn: true), hasMore: false, span: ItemSpan(history: "h.w1", to: 3))
        await second.withdrawals?.value
        #expect(second.drafts[key] == "Book a table")
        #expect(second.composerAttachments(key).images.isEmpty)
        #expect(second.toast?.message == notice)
    }

    // MARK: (e) No longer the newest

    @Test func aWithdrawnMessageNoLongerTheNewestIsNotPutBack() async {
        let model = AppModel(stateFolder: folder)
        defer { clean(model) }
        let store = model.chat(key)
        store.apply(before(), span: ItemSpan())
        let p = sent("Book a table")
        store.pending = [p]
        store.apply(copy(of: p), span: ItemSpan())
        // A message typed on the computer after it, then the hub reads the first one as withdrawn from the file alone.
        let later = item(4, text: "Never mind, I booked it", ts: now)
        store.replace(with: before() + copy(of: p, withdrawn: true) + [later], hasMore: false, span: ItemSpan(history: "h.w1", to: 4))
        await model.withdrawals?.value
        #expect(model.drafts[key] == nil)
        #expect(model.toast == nil)

        // Handled for good: the later message going away does not bring it back.
        store.replace(with: before() + copy(of: p, withdrawn: true), hasMore: false, span: ItemSpan(history: "h.w2", to: 3))
        await model.withdrawals?.value
        #expect(model.drafts[key] == nil)
    }

    @Test func aLaterMessageOfThisDeviceStillOnItsWayKeepsItOut() {
        let p = sent("Book a table")
        let items = before() + copy(of: p, withdrawn: true)
        #expect(WithdrawnMessages.isNewest(p.id.uuidString, items: items, pending: [], sentAt: p.createdAt))
        #expect(WithdrawnMessages.isNewest(p.id.uuidString.lowercased(), items: items, pending: [], sentAt: p.createdAt))
        #expect(!WithdrawnMessages.isNewest(p.id.uuidString, items: items, pending: [sent("Make it nine")], sentAt: p.createdAt))
        // Text Persona typed in for the model and another session's message are not the owner's.
        var relay = item(4, text: "Hello from the other session", ts: now)
        relay.from = "planner"
        #expect(WithdrawnMessages.isNewest(p.id.uuidString, items: items + [relay], pending: [], sentAt: p.createdAt))
        // A later message Claude took back too leaves it the newest.
        #expect(WithdrawnMessages.isNewest(p.id.uuidString, items: items + [item(4, text: "And dessert", client: UUID(), withdrawn: true)],
                                           pending: [], sentAt: p.createdAt))
        #expect(!WithdrawnMessages.isNewest(UUID().uuidString, items: items, pending: [], sentAt: nil), "not in the chat")
    }

    // MARK: (f) A started turn that was interrupted is unchanged

    @Test(arguments: ["已中断", "Interrupted"]) // i18n-ignore: hub transcript interruption notices
    func aStartedTurnInterruptedKeepsItsReplyAndNotice(interruption: String) async {
        defer { try? FileManager.default.removeItem(at: folder) }
        let store = ChatStore(key: key, cacheFolder: folder)
        var told: [String] = []
        store.onWithdrawn = { told += $0 }
        let p = sent("Book a table")
        store.pending = [p]
        store.apply(before() + [item(3, text: p.text, ts: now, client: p.id),
                                item(4, role: "assistant", text: "Looking for tables at eight", ts: now),
                                item(5, .notice, role: "system", text: interruption, ts: now)], span: ItemSpan())
        #expect(told.isEmpty)
        await rebuilt(store)
        #expect(store.blocks.map(\.id) == ["turn-l1#0", "turn-l3#0"])
        let lines = ChatLines(openWork: []).build(store.blocks, live: nil).map(\.id)
        #expect(lines == ChatLines(openWork: []).build(ChatStore.rebuild(store.items, settled: nil).blocks, live: nil).map(\.id))
        #expect(Array(lines.prefix(3)) == ["l1#0", "l2#0", "l3#0"])
        #expect(lines.last == "l4#0" || lines.last == "l5#0", "its partial reply stays the answer")
        #expect(lines.contains("l4#0"), "the partial reply")
        #expect(lines.contains("l5#0") || lines.contains("w-l3#0"), "the interruption, as a line or in the work line")
        if interruption == "已中断" { // i18n-ignore: hub transcript interruption notice
            #expect(lines == ["l1#0", "l2#0", "l3#0", "l4#0", "l5#0"], "the message, its partial reply and the notice")
        }
    }

    // MARK: The record

    @Test func theRecordKeepsPicturesOfTheNewestSendsOnlyAndHandsEachOutOnce() throws {
        var own = OwnSends()
        let image = ImagePayload(mime: "image/png", data: "eA==")
        let sends = (0..<6).map { n in PendingMessage(text: "message \(n)", images: [image]) }
        for p in sends { own.record(p) }
        #expect(own.entries.map(\.imageCount) == Array(repeating: 1, count: 6))
        #expect(own.entries.map(\.images.count) == [0, 0, 1, 1, 1, 1], "pictures stay in memory for the newest few")
        let taken = own.take(sends[5].id.uuidString.lowercased())
        let again = own.take(sends[5].id.uuidString)
        let stranger = own.take(UUID().uuidString)
        #expect(taken?.text == "message 5")
        #expect(again == nil, "once")
        #expect(stranger == nil, "not this device's")

        // Written to disk without the pictures, and read back under what the new run recorded.
        let saved = try JSON.decoder.decode(OwnSends.self, from: JSON.encoder.encode(own))
        let noPictures = saved.entries.allSatisfy { $0.images.isEmpty }
        #expect(noPictures)
        #expect(saved.entries.map(\.imageCount) == Array(repeating: 1, count: 5))
        var next = OwnSends()
        next.record(PendingMessage(text: "after the relaunch", images: []))
        next.adopt(saved)
        #expect(next.entries.map(\.text) == ["message 0", "message 1", "message 2", "message 3", "message 4", "after the relaunch"])
        let handledBefore = next.take(sends[5].id.uuidString)
        let older = next.take(sends[0].id.uuidString)
        #expect(handledBefore == nil, "handled before the relaunch")
        #expect(older?.text == "message 0")

        // Bounded, and a day old is forgotten.
        var many = OwnSends()
        for n in 0..<(OwnSends.limit + 5) { many.record(PendingMessage(text: "\(n)", images: [])) }
        #expect(many.entries.count == OwnSends.limit)
        var old = PendingMessage(text: "yesterday", images: [])
        old.createdAt = Date().addingTimeInterval(-OwnSends.keep - 60)
        var aged = OwnSends()
        aged.record(old)
        aged.record(PendingMessage(text: "today", images: []))
        #expect(aged.entries.map(\.text) == ["today"])
    }

    // MARK: Native queue deletion (#32509)

    @Test func withdrawnQueuedIDsDecodeAndSettlePendingWithoutComposerRestore() throws {
        let withIDs = #"{"machine_id":"m","session_id":"s","title":"t","cwd":"/tmp","status":"working","state":"working","withdrawn_queued_ids":["ABC-123"]}"#
        let decoded = try JSON.decoder.decode(Session.self, from: Data(withIDs.utf8))
        #expect(decoded.withdrawnQueuedIDs == ["ABC-123"])

        let summaryJSON = #"{"machine_id":"m","session_id":"s","title":"t","cwd":"/tmp","status":"working","state":"working","waiting":true}"#
        let summary = try JSON.decoder.decode(Session.self, from: Data(summaryJSON.utf8))
        #expect(summary.preservingDetails(from: decoded).withdrawnQueuedIDs == ["ABC-123"])

        let store = ChatStore(key: key, cacheFolder: folder)
        var told: [String] = []
        store.onWithdrawn = { told += $0 }
        let msg = sent("Delete me in Codex")
        store.pending = [msg]
        store.beginSendFeedback(msg, now: now)
        store.settleSendFeedback(msg.id, state: .sent, now: now)
        #expect(store.sendFeedback?.phase == .processing)

        let removed = store.settleWithdrawnQueued([msg.id.uuidString.lowercased()])
        #expect(removed)
        #expect(store.pending.isEmpty)
        #expect(store.sendFeedback?.phase == .finished)
        #expect(told.isEmpty, "external Codex queue deletion must not trigger Claude composer restore")
    }
}
