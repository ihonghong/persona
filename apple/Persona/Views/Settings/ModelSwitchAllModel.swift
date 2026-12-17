import Foundation
import Observation
import PersonaWire

/// Pure formatting, derivation, and wire-request helpers for Switch all models and direction pins (`model-switch-all`,
/// `model-pick-pin`), kept off SwiftUI `body` (P4) and unit-tested directly without UI dependencies.
nonisolated enum ModelSwitchAllLogic {
    private static let isoWithFraction = Date.ISO8601FormatStyle(includingFractionalSeconds: true)
    private static let isoBasic = Date.ISO8601FormatStyle(includingFractionalSeconds: false)

    static func parseDate(_ raw: String?) -> Date? {
        guard let raw = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
        return (try? isoWithFraction.parse(raw)) ?? (try? isoBasic.parse(raw))
    }

    static func friendlyModelName(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        let named = ModelNames.displayName(trimmed)
        return named.isEmpty ? trimmed : named
    }

    static func sourceDisplayName(_ provider: String, sources: [ModelSwitchSource]) -> String {
        if let matched = sources.first(where: { $0.provider == provider }), !matched.name.isEmpty {
            return matched.name
        }
        return provider.hasPrefix("launcher.") ? String(provider.dropFirst("launcher.".count)) : provider
    }

    static func healthText(_ health: ModelSwitchSourceHealth) -> String? {
        switch health {
        case .limited: String(localized: "limited [Switch All]")
        case .down: String(localized: "unavailable [Switch All]")
        case .unknownValue: String(localized: "status unknown [Switch All]")
        case .ok, .unknown: nil
        }
    }

    /// Health (when not `.ok`) and remaining quota percent for a switch source row.
    static func sourceStatus(_ source: ModelSwitchSource) -> String? {
        var parts: [String] = []
        if source.health != .ok {
            let note = source.healthNote?.trimmingCharacters(in: .whitespacesAndNewlines)
            if let note, !note.isEmpty {
                parts.append(note)
            } else if let fallback = healthText(source.health) {
                parts.append(fallback)
            }
        }
        if let pct = source.quotaLeftPercent {
            parts.append(String(localized: "\(pct)% left [Switch All]"))
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    static func groupTitle(_ group: ModelSwitchSourceGroup) -> String {
        switch group {
        case .launcher: String(localized: "Agents on your computers [Switch All]")
        case .managed: String(localized: "Managed by Persona [Switch All]")
        case .api: String(localized: "API connections [Switch All]")
        case .unknown(let raw): raw
        }
    }

    static func bindingText(_ binding: ModelSwitchBinding) -> String {
        let provider = (binding.providerName?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
            ?? (binding.provider?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
        let model = friendlyModelName(binding.model) ?? String(localized: "Source's default model [Switch All]")
        let effort = (binding.effort?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
            .flatMap { ModelConfigurationModel.resolvedEffortDisplay($0) ?? $0 }
        return [provider, model, effort].compactMap { $0 }.joined(separator: " · ")
    }

    static func pinText(_ pin: ModelDirectionPin, sources: [ModelSwitchSource]) -> String {
        let provider = sourceDisplayName(pin.provider, sources: sources)
        let model = friendlyModelName(pin.model) ?? String(localized: "Source's default model [Switch All]")
        let effort = (pin.effort?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 }
            .flatMap { ModelConfigurationModel.resolvedEffortDisplay($0) ?? $0 }
        return [provider, model, effort].compactMap { $0 }.joined(separator: " · ")
    }

    static func directionLeadTitle(_ lead: ModelDirectionLead) -> String {
        let trimmed = lead.title.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmed.isEmpty { return trimmed }
        return String(lead.directionId.rawValue.prefix(8))
    }

    /// Counts current pinned direction leads and pinned ordinary conversations (excluding pinned leads).
    /// When the server provides `pins.leads`, only pins belonging to active leads count.
    static func pinnedCounts(pins: ModelDirectionPins?, picks: ModelConversationPicks?) -> (directions: Int, conversations: Int) {
        let activeLeads: Set<SessionID>? = pins?.leads.map { Set($0.map(\.directionId)) }
        let pinnedLeadIDs = Set((pins?.pins ?? []).map(\.directionId).filter { activeLeads == nil || activeLeads!.contains($0) })
        let pinnedConversations = (picks?.conversations ?? []).filter { $0.pinned == true && !pinnedLeadIDs.contains($0.sessionId) }.count
        return (pinnedLeadIDs.count, pinnedConversations)
    }

    static func isPinnedSkip(_ skip: ModelSwitchSkipped) -> Bool {
        skip.code == .pinnedDirection || skip.code == .pinnedConversation
    }

    static func isBackgroundKeptSkip(_ skip: ModelSwitchSkipped) -> Bool {
        skip.code == .backgroundKept
    }

    static func roleLabel(_ role: ModelConversationRole) -> String? {
        switch role {
        case .main: String(localized: "Main conversation [Switch All]")
        case .supervisor: String(localized: "Supervisor [Switch All]")
        case .other, .unknown: nil
        }
    }

    static func pickSourceLabel(_ source: ModelPickSource?) -> String? {
        switch source {
        case .app: String(localized: "Chosen in the conversation [Switch All]")
        case .start: String(localized: "Started on this model [Switch All]")
        case .tier: String(localized: "Started on a tier [Switch All]")
        case .switch: String(localized: "Set by a conversation switch [Switch All]")
        case .chat: String(localized: "Set by a chat command [Switch All]")
        case .lastGood: String(localized: "Put back on the last working setting [Switch All]")
        case .unknown, nil: nil
        }
    }

    static func modelOptionLabel(_ model: ModelSwitchSourceModel) -> String {
        let name = model.name?.trimmingCharacters(in: .whitespacesAndNewlines)
        if let name, !name.isEmpty { return name }
        return friendlyModelName(model.id.rawValue) ?? model.id.rawValue
    }

    static func pinnedEntrySummary(directions: Int, conversations: Int) -> String? {
        var parts: [String] = []
        if directions > 0 {
            parts.append(String(localized: "Pinned directions: \(directions) [Switch All]"))
        }
        if conversations > 0 {
            parts.append(String(localized: "Pinned conversations: \(conversations) [Switch All]"))
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    static func willSkipText(directions: Int, conversations: Int) -> String? {
        if directions > 0 && conversations > 0 {
            return String(localized: "Pinned to skip — directions: \(directions), conversations: \(conversations) [Switch All]")
        }
        if directions > 0 {
            return String(localized: "Pinned directions to skip: \(directions) [Switch All]")
        }
        if conversations > 0 {
            return String(localized: "Pinned conversations to skip: \(conversations) [Switch All]")
        }
        return nil
    }
}

/// Manages Settings › Model configuration › Switch all models and direction lead pins (`model-switch-all`,
/// `model-pick-pin`), scoped to the selected Manager (`ModelSettingsOwner`).
@Observable final class ModelSwitchAllModel {
    enum Mode: String, Equatable, Hashable, CaseIterable {
        case single
        case balanced
    }

    enum Busy: Equatable {
        case preview, apply, undo
    }

    struct BalancedPick: Identifiable, Equatable, Hashable {
        var id: String { provider }
        var provider: String
        var model: String
    }

    struct FollowAcrossAgents: Equatable, Sendable {
        var on: Bool
        var segments: Bool
    }

    struct PinDraft: Equatable {
        var directionID: String
        var name: String
        var provider: String
        var model: String
        /// Preserved on save because the direction pin editor has no effort control.
        var effort: String
    }

    struct SourceGroupSection: Identifiable, Equatable {
        var id: String { group.rawValue }
        var group: ModelSwitchSourceGroup
        var title: String
        var items: [SourceDisplayRow]
    }

    struct SourceDisplayRow: Identifiable, Equatable {
        var id: String { source.provider }
        var source: ModelSwitchSource
        var status: String?
        var isDown: Bool
        var modelOptions: [(id: String, label: String)]

        static func == (lhs: SourceDisplayRow, rhs: SourceDisplayRow) -> Bool {
            lhs.source == rhs.source && lhs.status == rhs.status && lhs.isDown == rhs.isDown
                && lhs.modelOptions.map(\.id) == rhs.modelOptions.map(\.id)
                && lhs.modelOptions.map(\.label) == rhs.modelOptions.map(\.label)
        }
    }

    struct PreviewChangeRow: Identifiable, Equatable {
        var id: String
        var targetID: String
        var name: String
        var detail: String
        var balanced: Bool
    }

    struct PreviewConversationRow: Identifiable, Equatable {
        var id: String
        var sessionID: String
        var title: String
        var role: String?
        var detail: String
        var badge: String?
        var badgeIsHandoff: Bool
    }

    struct PreviewSkipRow: Identifiable, Equatable {
        var id: String
        var targetID: String
        var name: String
        var code: ModelSwitchSkipCode
        var reason: String
    }

    struct DirectionLeadRow: Identifiable, Equatable {
        var id: String
        var lead: ModelDirectionLead
        var title: String
        var pin: ModelDirectionPin?
        var statusText: String
    }

    struct Deps {
        var api: () -> APIClient?
        var revision: () -> String? = { nil }
        var reloadCatalog: () async -> Void = {}
        var now: () -> Date = { AppClock.now }

        static var live: Deps {
            let app = AppModel.shared
            let scope = AssistantSettingsRequestScope(app)
            return Deps(api: { scope.api(app) })
        }
    }

    private(set) var sources: [ModelSwitchSource]? = nil
    private(set) var groupedSources: [SourceGroupSection] = []
    private(set) var pinSources: [ModelSwitchSource] = []
    private(set) var balancedSupported = false
    private(set) var backgroundOptInSupported = false
    /// True when the Hub/Manager answers 404 for switch-sources so the entry hides cleanly.
    private(set) var unavailable = false
    private(set) var loadingSources = false

    private(set) var mode: Mode = .single
    private(set) var provider = ""
    private(set) var model = ""
    private(set) var effort = ""
    private(set) var balancedPicks: [BalancedPick] = []

    /// All options start off by default (`model-switch-all`).
    private(set) var includeBackground = false
    private(set) var legacyBackgroundConfirmed = false
    private(set) var includeOverrides = false
    private(set) var includeTiers = false
    private(set) var replaceBalancedTiers = false
    private(set) var clearRoutines = false
    private(set) var followDefaults = false

    private(set) var across: FollowAcrossAgents? = nil
    private(set) var acrossBusy = false
    private(set) var acrossError: String? = nil

    private(set) var pins: ModelDirectionPins? = nil
    private(set) var picks: ModelConversationPicks? = nil
    private(set) var pinnedDirectionsCount = 0
    private(set) var pinnedConversationsCount = 0
    private(set) var directionLeadRows: [DirectionLeadRow] = []
    var pinDraft: PinDraft? = nil
    private(set) var pinBusyID: String? = nil
    private(set) var pinNotice: String? = nil
    private(set) var pinError: String? = nil

    private(set) var preview: ModelSwitchAllResult? = nil
    private(set) var previewReplacesBalanced = false
    private(set) var previewChangeRows: [PreviewChangeRow] = []
    private(set) var previewConversationRows: [PreviewConversationRow] = []
    private(set) var previewBackgroundSkips: [PreviewSkipRow] = []
    private(set) var previewPinnedSkips: [PreviewSkipRow] = []
    private(set) var previewOtherSkips: [PreviewSkipRow] = []

    private(set) var applied: ModelSwitchAllResult? = nil
    private(set) var undone = false
    private(set) var busy: Busy? = nil
    private(set) var error: String? = nil
    private(set) var undoError: String? = nil

    @ObservationIgnored private let injectedDeps: Deps?
    @ObservationIgnored var owner: ModelSettingsOwner = .current {
        didSet {
            guard oldValue != owner else { return }
            requestAPI = nil
            resetForManagerChange()
        }
    }
    @ObservationIgnored var revisionProvider: (() -> String?)? = nil
    @ObservationIgnored var catalogReloader: (() async -> Void)? = nil
    @ObservationIgnored private var requestAPI: APIClient? = nil
    @ObservationIgnored private var requestGeneration: UInt64 = 0

    /// Trivial init (P3: `@State` initial values must do zero work).
    init(deps: Deps? = nil) {
        self.injectedDeps = deps
    }

    private var deps: Deps { injectedDeps ?? .live }

    private func client() -> APIClient? {
        if let existing = requestAPI { return existing }
        guard let api = deps.api().map({ owner.client($0) }) else { return nil }
        requestAPI = api
        return api
    }

    private func currentRevision() -> String? {
        if let rev = revisionProvider?(), !rev.isEmpty { return rev }
        if let rev = deps.revision(), !rev.isEmpty { return rev }
        return nil
    }

    private func reloadCatalog() async {
        if let reloader = catalogReloader {
            await reloader()
        } else {
            await deps.reloadCatalog()
        }
    }

    var isBalanced: Bool { balancedSupported && mode == .balanced }

    var selectedSource: ModelSwitchSource? {
        sources?.first { $0.provider == provider }
    }

    var availableModelOptions: [(id: String, label: String)] {
        groupedSources.lazy.flatMap(\.items).first { $0.source.provider == provider }?.modelOptions ?? []
    }

    var availableEfforts: [String] {
        selectedSource?.models.first { $0.id.rawValue == model }?.efforts ?? []
    }

    var balancedLauncherCount: Int {
        guard let sources else { return 0 }
        return balancedPicks.filter { pick in
            guard let s = sources.first(where: { $0.provider == pick.provider }) else { return false }
            return s.group == .launcher || s.group == .managed
        }.count
    }

    var canPreview: Bool {
        if isBalanced {
            return balancedPicks.count >= 2 && balancedPicks.count <= 3 && balancedLauncherCount >= 2
        }
        return !provider.isEmpty
    }

    var needsLegacyBackgroundConfirmation: Bool {
        sources != nil && !backgroundOptInSupported
    }

    var canApply: Bool {
        guard busy == nil, canPreview,
              !needsLegacyBackgroundConfirmation || legacyBackgroundConfirmed,
              let preview else { return false }
        return !preview.changes.isEmpty || !preview.conversations.isEmpty || preview.willCreateProfile == true
    }

    var showsReplaceBalancedPreview: Bool {
        previewReplacesBalanced && (preview?.changes.contains { $0.kind == .preset && $0.balanced != true } == true)
    }

    var pinnedEntrySummary: String? {
        ModelSwitchAllLogic.pinnedEntrySummary(directions: pinnedDirectionsCount, conversations: pinnedConversationsCount)
    }

    var willSkipText: String? {
        ModelSwitchAllLogic.willSkipText(
            directions: pinnedDirectionsCount,
            conversations: followDefaults ? pinnedConversationsCount : 0
        )
    }

    // MARK: Loading

    func loadPinCounts() async {
        guard let api = client() else { return }
        async let pinsReq: ModelDirectionPins? = try? api.modelDirectionPins()
        async let picksReq: ModelConversationPicks? = try? api.modelConversationPicks()
        let (loadedPins, loadedPicks) = await (pinsReq, picksReq)
        pins = loadedPins
        picks = loadedPicks
        rebuildPinState()
    }

    func loadAll() async {
        async let s: Void = loadSources()
        async let p: Void = loadPinCounts()
        async let a: Void = loadAcross()
        _ = await (s, p, a)
    }

    func loadSources(force: Bool = false) async {
        guard force || sources == nil, !loadingSources else { return }
        guard let api = client() else {
            error = String(localized: "Not connected to the hub yet")
            return
        }
        legacyBackgroundConfirmed = false
        invalidatePreview()
        requestGeneration &+= 1
        let generation = requestGeneration
        loadingSources = true
        defer { if requestGeneration == generation { loadingSources = false } }
        do {
            let reply = try await api.modelSwitchSources()
            guard requestGeneration == generation else { return }
            unavailable = false
            sources = reply.sources
            balancedSupported = reply.balanced == true
            if !balancedSupported && mode == .balanced {
                mode = .single
            }
            backgroundOptInSupported = reply.backgroundOptIn == true
            if !backgroundOptInSupported && includeBackground {
                includeBackground = false
            }
            error = nil
            rebuildSourceGroups()
            rebuildPinState()
        } catch let apiError as APIError where apiError.status == 404 {
            guard requestGeneration == generation else { return }
            unavailable = true
            sources = nil
            balancedSupported = false
            backgroundOptInSupported = false
            includeBackground = false
            groupedSources = []
            pinSources = []
            error = nil
        } catch {
            if requestGeneration == generation { self.error = error.localizedDescription }
        }
    }

    func loadAcross() async {
        guard let api = client() else { return }
        async let assistantReq: APIClient.AssistantState? = try? api.assistant()
        async let segmentsReq: Bool = api.assistantSegmentsEnabled()
        let (state, segments) = await (assistantReq, segmentsReq)
        if let flag = state?.followDefaultsAcrossAgents {
            across = FollowAcrossAgents(on: flag, segments: segments)
        } else {
            across = nil
        }
    }

    // MARK: Choice mutations

    private func invalidatePreview() {
        requestGeneration &+= 1
        preview = nil
        previewReplacesBalanced = false
        previewChangeRows = []
        previewConversationRows = []
        previewBackgroundSkips = []
        previewPinnedSkips = []
        previewOtherSkips = []
        busy = nil
        error = nil
    }

    private func resetForManagerChange() {
        requestGeneration &+= 1
        sources = nil
        groupedSources = []
        pinSources = []
        balancedSupported = false
        backgroundOptInSupported = false
        unavailable = false
        loadingSources = false
        mode = .single
        provider = ""
        model = ""
        effort = ""
        balancedPicks = []
        includeBackground = false
        legacyBackgroundConfirmed = false
        includeOverrides = false
        includeTiers = false
        replaceBalancedTiers = false
        clearRoutines = false
        followDefaults = false
        across = nil
        pins = nil
        picks = nil
        applied = nil
        undone = false
        undoError = nil
        pinDraft = nil
        invalidatePreview()
    }

    /// A dismissed page invalidates outstanding previews/applies and clears the legacy-risk acknowledgment.
    func close() {
        legacyBackgroundConfirmed = false
        invalidatePreview()
    }

    func pickMode(_ next: Mode) {
        guard next != mode else { return }
        mode = next
        invalidatePreview()
    }

    func pickSource(_ nextProvider: String) {
        guard nextProvider != provider else { return }
        provider = nextProvider
        model = ""
        effort = ""
        invalidatePreview()
    }

    func pickModel(_ nextModel: String) {
        guard nextModel != model else { return }
        model = nextModel
        effort = ""
        invalidatePreview()
    }

    func pickEffort(_ nextEffort: String) {
        guard nextEffort != effort else { return }
        effort = nextEffort
        invalidatePreview()
    }

    func toggleBalancedSource(_ targetProvider: String) {
        if let idx = balancedPicks.firstIndex(where: { $0.provider == targetProvider }) {
            balancedPicks.remove(at: idx)
            invalidatePreview()
            return
        }
        guard balancedPicks.count < 3 else { return }
        balancedPicks.append(BalancedPick(provider: targetProvider, model: ""))
        invalidatePreview()
    }

    func pickBalancedModel(provider targetProvider: String, model nextModel: String) {
        guard let idx = balancedPicks.firstIndex(where: { $0.provider == targetProvider }) else { return }
        balancedPicks[idx].model = nextModel
        invalidatePreview()
    }

    func setIncludeBackground(_ on: Bool) {
        guard !on || backgroundOptInSupported else { return }
        guard includeBackground != on else { return }
        includeBackground = on
        invalidatePreview()
    }

    func confirmLegacyBackgroundSwitch(_ confirmed: Bool) {
        guard needsLegacyBackgroundConfirmation, legacyBackgroundConfirmed != confirmed else { return }
        legacyBackgroundConfirmed = confirmed
        invalidatePreview()
    }

    func setIncludeOverrides(_ on: Bool) {
        guard includeOverrides != on else { return }
        includeOverrides = on
        invalidatePreview()
    }

    func setIncludeTiers(_ on: Bool) {
        guard includeTiers != on else { return }
        includeTiers = on
        if !on { replaceBalancedTiers = false }
        invalidatePreview()
    }

    func setReplaceBalancedTiers(_ on: Bool) {
        guard includeTiers, replaceBalancedTiers != on else { return }
        replaceBalancedTiers = on
        invalidatePreview()
    }

    func setClearRoutines(_ on: Bool) {
        guard clearRoutines != on else { return }
        clearRoutines = on
        invalidatePreview()
    }

    func setFollowDefaults(_ on: Bool) {
        guard followDefaults != on else { return }
        followDefaults = on
        invalidatePreview()
    }

    // MARK: Cross-agent setting (saved immediately via PUT /api/v1/assistant)

    func setAcross(_ on: Bool) async -> Bool {
        guard let before = across, !acrossBusy, before.on != on, let api = client() else { return false }
        acrossBusy = true
        acrossError = nil
        across = FollowAcrossAgents(on: on, segments: before.segments)
        defer { acrossBusy = false }
        do {
            var body = APIClient.AssistantConfigBody()
            body.followDefaultsAcrossAgents = on
            let saved = try await api.setAssistant(body)
            let expectedManager = api.managerID
            if let expectedManager, !expectedManager.isEmpty, let returnedManager = saved.manager, !returnedManager.isEmpty,
               returnedManager != expectedManager {
                throw APIError(status: 409, message: String(localized: "Couldn't save cross-agent setting [Switch All]"))
            }
            guard saved.followDefaultsAcrossAgents == on else {
                throw APIError(status: 400, message: String(localized: "Couldn't save cross-agent setting [Switch All]"))
            }
            let segments = await api.assistantSegmentsEnabled()
            across = FollowAcrossAgents(on: on, segments: segments)
            invalidatePreview()
            return true
        } catch {
            across = before
            acrossError = error.localizedDescription
            return false
        }
    }

    // MARK: Direction pins

    func startPinEdit(for lead: ModelDirectionLead) {
        let existing = pins?.pins.first { $0.directionId == lead.directionId }
        let defaultProvider = existing?.provider ?? pinSources.first?.provider ?? ""
        pinDraft = PinDraft(
            directionID: lead.directionId.rawValue,
            name: ModelSwitchAllLogic.directionLeadTitle(lead),
            provider: defaultProvider,
            model: existing?.model ?? "",
            effort: existing?.effort ?? ""
        )
        pinError = nil
    }

    func cancelPinEdit() {
        pinDraft = nil
        pinError = nil
    }

    func savePin() async -> String? {
        guard let draft = pinDraft, pinBusyID == nil, !draft.provider.isEmpty, let api = client() else { return nil }
        pinBusyID = draft.directionID
        pinError = nil
        defer { pinBusyID = nil }
        do {
            let req = ModelDirectionPinRequest(
                provider: draft.provider,
                model: draft.model.isEmpty ? nil : draft.model,
                effort: draft.effort.isEmpty ? nil : draft.effort
            )
            let saved = try await api.putModelDirectionPin(draft.directionID, body: req)
            let target = ModelSwitchAllLogic.pinText(saved, sources: sources ?? [])
            let notice = String(localized: "Pinned “\(draft.name)” to \(target) [Switch All]")
            pinDraft = nil
            pinNotice = notice
            invalidatePreview()
            await loadPinCounts()
            return notice
        } catch {
            pinError = error.localizedDescription
            return nil
        }
    }

    func clearPin(for lead: ModelDirectionLead) async -> String? {
        guard pinBusyID == nil, let api = client() else { return nil }
        let id = lead.directionId.rawValue
        pinBusyID = id
        pinError = nil
        defer { pinBusyID = nil }
        do {
            try await api.deleteModelDirectionPin(id)
            if pinDraft?.directionID == id { pinDraft = nil }
            let name = ModelSwitchAllLogic.directionLeadTitle(lead)
            let notice = String(localized: "“\(name)” now follows the global defaults [Switch All]")
            pinNotice = notice
            invalidatePreview()
            await loadPinCounts()
            return notice
        } catch {
            pinError = error.localizedDescription
            return nil
        }
    }

    // MARK: Request builder, Preview, Apply, Undo

    func buildRequest(dryRun: Bool, revision: String) -> ModelSwitchAllRequest {
        // Omit include_background (nil) unless the selected Manager advertised background_opt_in and the user opted in,
        // so older Managers decoding strictly (RejectUnknownMembers) accept requests during rolling upgrades.
        let includeBackgroundParam: Bool? = (backgroundOptInSupported && includeBackground) ? true : nil
        if isBalanced, !balancedPicks.isEmpty {
            return ModelSwitchAllRequest(
                provider: balancedPicks[0].provider,
                sources: balancedPicks.map { ModelSwitchSourceTarget(provider: $0.provider, model: $0.model.isEmpty ? nil : $0.model) },
                includeBackground: includeBackgroundParam,
                includeOverrides: includeOverrides,
                includeTiers: true,
                tiersMode: nil,
                followDefaults: followDefaults,
                clearRoutineOverrides: clearRoutines,
                dryRun: dryRun,
                expectedRevision: revision
            )
        }
        return ModelSwitchAllRequest(
            provider: provider,
            model: model.isEmpty ? nil : model,
            effort: effort.isEmpty ? nil : effort,
            includeBackground: includeBackgroundParam,
            includeOverrides: includeOverrides,
            includeTiers: includeTiers,
            tiersMode: includeTiers ? (replaceBalancedTiers ? .allValue : .keepBalanced) : nil,
            followDefaults: followDefaults,
            clearRoutineOverrides: clearRoutines,
            dryRun: dryRun,
            expectedRevision: revision
        )
    }

    func runPreview() async -> Bool {
        await submit(dryRun: true)
    }

    func runApply() async -> Bool {
        await submit(dryRun: false)
    }

    private func submit(dryRun: Bool) async -> Bool {
        guard busy == nil, canPreview, (dryRun || canApply) else { return false }
        guard let rev = currentRevision(), let api = client() else {
            error = String(localized: "Not connected to the hub yet")
            return false
        }
        busy = dryRun ? .preview : .apply
        requestGeneration &+= 1
        let generation = requestGeneration
        error = nil
        if dryRun { applied = nil; undone = false } else { undoError = nil }
        defer { if requestGeneration == generation { busy = nil } }
        let req = buildRequest(dryRun: dryRun, revision: rev)
        do {
            let result = try await api.switchAllModels(req)
            guard requestGeneration == generation else { return false }
            if dryRun {
                preview = result
                previewReplacesBalanced = !isBalanced && req.tiersMode == .allValue
                rebuildPreviewProjection()
                return true
            } else {
                applied = result
                undone = false
                invalidatePreview()
                await reloadCatalog()
                await loadPinCounts()
                return true
            }
        } catch let apiError as APIError where apiError.status == 409 {
            guard requestGeneration == generation else { return false }
            invalidatePreview()
            error = String(localized: "The models changed since they were loaded. They are up to date now: preview again. [Switch All]")
            await reloadCatalog()
            return false
        } catch {
            guard requestGeneration == generation else { return false }
            self.error = error.localizedDescription
            return false
        }
    }

    func runUndo() async -> Bool {
        guard busy == nil, let receipt = applied?.undoReceipt, let api = client() else { return false }
        busy = .undo
        undoError = nil
        defer { busy = nil }
        do {
            _ = try await api.restoreModelOverrides(receipt)
            applied = nil
            undone = true
            await reloadCatalog()
            await loadPinCounts()
            return true
        } catch let apiError as APIError where apiError.status == 410 {
            applied?.undoReceipt = nil
            undoError = String(localized: "The 10 minutes to undo this switch have passed. [Switch All]")
            return false
        } catch let apiError as APIError where apiError.status == 409 {
            applied?.undoReceipt = nil
            undoError = String(localized: "The models changed after the switch, so it cannot be undone as it was. Change them on this page. [Switch All]")
            await reloadCatalog()
            return false
        } catch {
            undoError = error.localizedDescription
            return false
        }
    }

    // MARK: Precomputed projections (P4: keep body pure)

    private func rebuildSourceGroups() {
        guard let sources else {
            groupedSources = []
            pinSources = []
            return
        }
        let orderedGroups: [ModelSwitchSourceGroup] = [.launcher, .managed, .api]
        var sections: [SourceGroupSection] = []
        for group in orderedGroups {
            let matching = sources.filter { $0.group == group }
            guard !matching.isEmpty else { continue }
            sections.append(SourceGroupSection(
                group: group,
                title: ModelSwitchAllLogic.groupTitle(group),
                items: matching.map { source in
                    SourceDisplayRow(
                        source: source,
                        status: ModelSwitchAllLogic.sourceStatus(source),
                        isDown: source.health == .down,
                        modelOptions: source.models.map { ($0.id.rawValue, ModelSwitchAllLogic.modelOptionLabel($0)) }
                    )
                }
            ))
        }
        groupedSources = sections
        pinSources = sources.filter { $0.provider.hasPrefix("launcher.") && $0.health != .down }
    }

    private func rebuildPinState() {
        let counts = ModelSwitchAllLogic.pinnedCounts(pins: pins, picks: picks)
        pinnedDirectionsCount = counts.directions
        pinnedConversationsCount = counts.conversations
        let activeSources = sources ?? []
        let pinByDirection = Dictionary(uniqueKeysWithValues: (pins?.pins ?? []).map { ($0.directionId, $0) })
        directionLeadRows = (pins?.leads ?? []).map { lead in
            let pin = pinByDirection[lead.directionId]
            let statusText = pin.map { ModelSwitchAllLogic.pinText($0, sources: activeSources) }
                ?? String(localized: "Follows the defaults [Switch All]")
            return DirectionLeadRow(
                id: lead.directionId.rawValue,
                lead: lead,
                title: ModelSwitchAllLogic.directionLeadTitle(lead),
                pin: pin,
                statusText: statusText
            )
        }
    }

    private func rebuildPreviewProjection() {
        guard let preview else {
            previewChangeRows = []
            previewConversationRows = []
            previewBackgroundSkips = []
            previewPinnedSkips = []
            previewOtherSkips = []
            return
        }
        previewChangeRows = preview.changes.map { change in
            let afterBinding: String
            if let candidates = change.afterCandidates, !candidates.isEmpty {
                afterBinding = candidates.map(ModelSwitchAllLogic.bindingText).joined(separator: " + ")
            } else {
                afterBinding = ModelSwitchAllLogic.bindingText(change.after)
            }
            let afterText = change.kind == .routine
                ? String(localized: "Follows defaults · \(afterBinding) [Switch All]")
                : afterBinding
            let beforeText = ModelSwitchAllLogic.bindingText(change.before)
            return PreviewChangeRow(
                id: "\(change.kind.rawValue):\(change.id.rawValue)",
                targetID: change.id.rawValue,
                name: change.name,
                detail: "\(beforeText) → \(afterText)",
                balanced: change.balanced == true
            )
        }
        let now = deps.now()
        previewConversationRows = preview.conversations.map { pick in
            let binding = ModelSwitchAllLogic.bindingText(pick.current)
            let sourceLabel = ModelSwitchAllLogic.pickSourceLabel(pick.source)
            let whenDate = ModelSwitchAllLogic.parseDate(pick.pickedAt)
            let whenText = whenDate.map { WhenText.text($0, now: now) }.flatMap { $0.isEmpty ? nil : $0 }
            var parts = [binding]
            if let sourceLabel, let whenText {
                parts.append(sourceLabel)
                parts.append(whenText)
            } else if let sourceLabel {
                parts.append(sourceLabel)
            } else if let whenText {
                parts.append(String(localized: "Model set \(whenText) [Switch All]"))
            }
            let badge: String?
            let isHandoff: Bool
            if pick.otherEngine == true {
                badge = String(localized: "Hands off next message [Switch All]")
                isHandoff = true
            } else if pick.launcherChange == true {
                badge = String(localized: "New launcher next turn [Switch All]")
                isHandoff = false
            } else {
                badge = nil
                isHandoff = false
            }
            return PreviewConversationRow(
                id: "\(pick.machineId.rawValue):\(pick.sessionId.rawValue)",
                sessionID: pick.sessionId.rawValue,
                title: pick.title,
                role: ModelSwitchAllLogic.roleLabel(pick.role),
                detail: parts.joined(separator: " · "),
                badge: badge,
                badgeIsHandoff: isHandoff
            )
        }
        let toSkipRow: (ModelSwitchSkipped) -> PreviewSkipRow = { skip in
            PreviewSkipRow(
                id: "\(skip.kind.rawValue):\(skip.id.rawValue)",
                targetID: skip.id.rawValue,
                name: skip.name,
                code: skip.code,
                reason: skip.reason
            )
        }
        let nonPinnedSkips = preview.skipped.filter { !ModelSwitchAllLogic.isPinnedSkip($0) }
        previewBackgroundSkips = nonPinnedSkips.filter(ModelSwitchAllLogic.isBackgroundKeptSkip).map(toSkipRow)
        previewPinnedSkips = preview.skipped.filter(ModelSwitchAllLogic.isPinnedSkip).map(toSkipRow)
        previewOtherSkips = nonPinnedSkips.filter { !ModelSwitchAllLogic.isBackgroundKeptSkip($0) }.map(toSkipRow)
    }
}
