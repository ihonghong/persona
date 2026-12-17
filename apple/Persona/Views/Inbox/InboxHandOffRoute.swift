#if os(iOS)
import Foundation

/// The original hub and assistant own both the detail and its receipts, even during the Undo window.
@MainActor final class InboxHandOffRoute {
    typealias Target = InboxHandOffModel.Target
    let item: InboxItem
    let model: AppModel
    let group: String
    var manager: String? { model.itemManager(item.manager) }
    private var defaultID: String? { model.managerRoster?.defaultID }
    private let originalDefault: String?
    let owner: String
    private let visit: UInt64
    private var pending: (ask: String, request: Request)?

    init(item: InboxItem, model: AppModel) {
        self.item = item
        self.model = model
        group = model.hubGroup
        originalDefault = model.managerRoster?.defaultID
        owner = InboxDestination.owner(item.manager, defaultID: model.managerRoster?.defaultID)
        visit = InboxStore.shared.hubVisit
    }

    static var unavailable: APIError {
        APIError(status: 409, message: String(localized: "Choose another destination or try again."))
    }

    private var memory: InboxHandOffMemory { InboxHandOffMemory(group: group) }
    private func storedKey(_ id: String) -> String {
        InboxItem.key(id: id, manager: owner.isEmpty ? nil : owner)
    }

    private var barKey: String { storedKey(InboxHandOffModel.lastTargetKey) }

    func recall(bar: Bool, defaults: UserDefaults) throws -> (value: String, source: Bool)? {
        let entries = try InboxHandOffMemory(group: group, defaults: defaults).readEntries()
        if let source = InboxHandOffMemory.key(item) {
            if let entry = entries.first(where: { $0.source == storedKey(source) }) { return (entry.target, true) }
            if manager == nil, let old = entries.first(where: { $0.source == source }) { return (old.target, true) }
        }
        guard bar else { return nil }
        if let entry = entries.first(where: { $0.source == barKey }) { return (entry.target, false) }
        // Only the default assistant of the default hub inherits the old unscoped bar preference.
        if group.isEmpty, manager == nil, let saved = defaults.object(forKey: InboxHandOffModel.lastTargetKey) {
            guard let old = saved as? String else { throw Self.unavailable }
            return (old, false)
        }
        return nil
    }

    func rememberBar(_ target: Target) { memory.remember(barKey, target: target) }

    func rememberSource(_ target: Target) {
        guard visit == InboxStore.shared.hubVisit, let source = InboxHandOffMemory.key(item) else { return }
        memory.remember(storedKey(source), target: target)
    }

    // The roster can finish loading after a stamped Inbox item opens. Its explicit owner
    // remains authoritative. An unstamped item must never follow a change of default.
    private var sameAssistant: Bool {
        guard let roster = model.managerRoster else { return originalDefault == nil }
        guard roster.canPick(owner) else { return false }
        return roster.defaultID == originalDefault || (originalDefault == nil && !owner.isEmpty)
    }

    func owns(_ machine: Machine) -> Bool {
        visit == InboxStore.shared.hubVisit && machine.group == group && model.hubGroup == group &&
            sameAssistant &&
            InboxDestination.owner(machine.manager, defaultID: defaultID) == owner
    }

    func client() throws -> APIClient {
        try Task.checkCancellation()
        guard visit == InboxStore.shared.hubVisit, let api = model.api, api.group == group,
              model.hubGroup == group, sameAssistant else {
            throw Self.unavailable
        }
        return api.manager(manager)
    }

    func page() async throws -> InboxHandOffPage {
        let page = try await client().handOffPage(item.id)
        _ = try client()
        guard page.item.id == item.id,
              page.item.manager == nil || model.itemManager(page.item.manager) == manager else { throw Self.unavailable }
        return page
    }

    /// The sidebar lists legacy directions before pins. In orthogonal mode only explicit pins lead.
    func chatPins() async throws -> [String] {
        let api = try client()
        let leaders: [String]
        let pins: [String]
        if model.assistantManagerID == manager, model.assistantConfig != nil {
            leaders = model.conversationPinsOrthogonal ? [] : model.assistantLeaders
            pins = model.pinnedConversationIDs
        } else {
            let state = try await api.assistant()
            _ = try client()
            guard state.manager == nil || model.itemManager(state.manager) == manager else { throw Self.unavailable }
            let scope = group + "|" + (manager ?? "")
            let orthogonal = state.conversationPinsSupported && state.conversationPinsOrthogonal
            let saved = (state.leaders ?? []).filter { !$0.isEmpty && $0 != state.main }
            let ordered = LeaderOrderArrange.shared.shown(in: scope, saved: saved)
            let pending = model.conversationPinsPending
            leaders = orthogonal ? [] : pending.effectiveLeaders(ordered, in: scope)
                .filter { !$0.isEmpty && $0 != state.main }
            let savedLeaders = orthogonal ? Set<String>() : Set(saved)
            let savedPins = state.pinnedConversations.filter { !savedLeaders.contains($0.conversationId) }
            var excluded = Set(leaders)
            if let main = state.main { excluded.insert(main) }
            if let background = state.backgroundSupervisor { excluded.insert(background) }
            pins = state.conversationPinsSupported
                ? pending.effectivePins(savedPins, in: scope, excluding: excluded).map(\.conversationId)
                : []
        }
        var seen = Set<String>()
        return (leaders + pins).filter { !$0.isEmpty && seen.insert($0).inserted }
    }

    func chats(_ page: InboxHandOffPage, pins: [String]) -> [InboxDestination] {
        page.chats(group: group, pins: pins).filter { row in
            if model.isDeletedConversation(row.id) { return false }
            if let machine = model.machine(row.id.machineRef), !owns(machine) { return false }
            if let known = model.latest(row.id), !known.assistant || model.itemManager(known.manager) != manager { return false }
            return true
        }
    }

    func agents(_ page: InboxHandOffPage) async throws -> [InboxDestination] {
        let sessions = try await client().handOffAgents()
        _ = try client()
        let machines = Dictionary(model.machines.filter { owns($0) }.map { ($0.ref, $0) }, uniquingKeysWith: { first, _ in first })
        let pins = model.pinsStore(group)?.pins.sessions ?? []
        let (owner, defaultID) = (self.owner, self.defaultID)
        return await Task.detached(priority: .userInitiated) {
            let rows = sessions.compactMap {
                InboxDestination.agent($0, machine: machines[$0.machineRef], owner: owner, defaultID: defaultID, offers: page.offers)
            }
            return InboxDestination.ordered(rows, pins: pins, pinID: AppModel.pinKey(session:))
        }.value
    }

    /// Used both for restoration and immediately before enqueue. Never look up a bare session id or title.
    func resolve(_ target: Target, page: InboxHandOffPage) async throws -> InboxDestination {
        let row: InboxDestination?
        switch target {
        case .conversation(let key):
            row = chats(page, pins: []).first { $0.id == key }
        case .agent(let key):
            guard key.group == group, let s = try await client().sessionListDetail(key, title: ""), s.key == key else {
                throw Self.unavailable
            }
            _ = try client()
            row = InboxDestination.agent(s, machine: model.machine(key.machineRef), owner: owner,
                                         defaultID: defaultID, offers: page.offers)
        case .main, .newChat: throw Self.unavailable
        }
        guard let row else { throw Self.unavailable }
        if let reason = row.explanation { throw APIError(status: 409, message: reason) }
        return row
    }

    func agentItem(_ key: SessionKey) async throws -> InboxItem {
        let page = try await page()
        let row = try await resolve(.agent(key), page: page)
        guard let agent = row.agent else { throw Self.unavailable }
        if let cached = model.latest(key) {
            guard !cached.assistant, model.itemManager(cached.manager) == manager else { throw Self.unavailable }
        } else {
            // The complete picker can reach an Agent outside the sidebar's current window.
            model.adopt(agent)
        }
        return page.item
    }

    nonisolated struct Request: Encodable, Sendable {
        var session: InboxHandOffPage.Address
        var text: String
        var version: String?
        var title: String
        var mark_done: Bool
        var client_id = UUID().uuidString.lowercased()
    }

    nonisolated struct Receipt: Decodable, Sendable {
        nonisolated struct Failure: Decodable, Sendable {
            var detail: String?
            var error: String?
        }
        var operation_id: String
        var state: String
        var session: InboxHandOffPage.Address?
        var target: InboxHandOffPage.Address?
        var error: Failure?

        func matches(_ request: Request) -> Bool {
            operation_id == request.client_id && (target == nil || target == request.session) &&
                (session == nil || session == request.session)
        }
    }

    /// The manager records (and optionally files) this hand-off. Never repeat that work via the Agent outbox.
    func conversation(_ key: SessionKey, ask: String, file: Bool) async throws {
        let page = try await page()
        let row = try await resolve(.conversation(key), page: page)
        let request: Request
        if let pending, pending.ask == ask, pending.request.session == .init(key) {
            request = pending.request
        } else {
            request = Request(session: .init(key), text: InboxHandOffSheet.message(page.item, ask: ask),
                              version: page.item.version, title: row.title, mark_done: file)
            pending = (ask, request)
        }
        let api = try client()
        let uncertain = APIError(status: 502, message: String(localized: "It may have reached the computer already. Check the chat before sending it again."),
                                 fields: ["delivered": "unknown"])
        let deadline = ContinuousClock.now.advanced(by: .seconds(240))
        var receipt: Receipt = try await api.post("/api/v1/inbox/" + item.id + "/handoff/queue", body: request)
        while true {
            _ = try client()
            guard receipt.matches(request) else { throw uncertain }
            switch receipt.state {
            case "recording", "done":
                guard receipt.session == request.session, let id = UUID(uuidString: request.client_id) else { throw uncertain }
                pending = nil
                model.showSent(key, text: request.text, images: [], id: id)
                if model === AppModel.shared { InboxStore.shared.reload() }
                Task { await model.refreshAssistant() }
                return
            case "failed":
                pending = nil
                throw APIError(status: 409, message: receipt.error?.detail ?? receipt.error?.error ?? Self.unavailable.message)
            case "queued", "running", "pending":
                guard ContinuousClock.now < deadline else { throw uncertain }
                try await Task.sleep(for: .milliseconds(600))
                do {
                    receipt = try await client().get("/api/v1/assistant/turns/" + request.client_id)
                } catch { throw uncertain }
            default: throw uncertain
            }
        }
    }
}
#endif
