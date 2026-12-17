import PersonaWire

/// One owner's accepted placement projections for the Apple shell hosts (iOS, iPadOS, and macOS).
///
/// This is a pure value projection over the existing `UIPlacementProjection` snapshots. It holds no
/// persistence, introduces no parallel state machine, and preserves legacy/default visibility when a
/// projection is absent.
public struct AppleShellPlacements: Equatable, Sendable {
    public let scope: AppleUIPlacementScope
    public let header: UIPlacementProjection?
    public let messages: UIPlacementProjection?
    public let composer: UIPlacementProjection?
    public let sidebar: UIPlacementProjection?
    public let phoneTabs: UIPlacementProjection?

    public init(
        scope: AppleUIPlacementScope,
        header: UIPlacementProjection? = nil,
        messages: UIPlacementProjection? = nil,
        composer: UIPlacementProjection? = nil,
        sidebar: UIPlacementProjection? = nil,
        phoneTabs: UIPlacementProjection? = nil
    ) {
        self.scope = scope
        self.header = header
        self.messages = messages
        self.composer = composer
        self.sidebar = sidebar
        self.phoneTabs = phoneTabs
    }

    /// Canonical `UIPlacementReader` region registration shared by iOS, iPadOS, and macOS hosts.
    @MainActor
    public static func makeReader(for scope: AppleUIPlacementScope) -> UIPlacementReader {
        UIPlacementReader(
            scope: scope,
            region: ConversationHeaderPlacement.region,
            additionalRegions: [MessageProcessBlock.registration(on: scope)]
                + (scope == .mac ? [] : [MessageFooterPlacement.region, ComposerActionPlacement.region])
                + (scope == .iPhone ? [PhoneTabPlacement.region] : [])
                + SecondaryPlacementRegion.registrations(on: scope)
        )
    }

    // MARK: - Conversation Header

    /// Explicit accepted visibility for a conversation header control, or `nil` when unconfigured.
    public func headerVisibility(_ action: ConversationHeaderPlacement) -> UIPlacementVisibility? {
        header?.visibility(of: action.id)
    }

    /// Resolved visibility for a conversation header control, falling back to the scope's default.
    public func effectiveHeaderVisibility(_ action: ConversationHeaderPlacement) -> UIPlacementVisibility {
        action.visibility(in: header, on: scope)
    }

    public var showsNewChatShortcut: Bool {
        scope != .iPhone || (headerVisibility(.newChat) ?? .pinned) == .pinned
    }

    public var showsNewChatInMore: Bool {
        scope == .iPhone && headerVisibility(.newChat) == .more
    }

    public var showsKnowledgeShortcut: Bool {
        headerVisibility(.knowledge) == .pinned
    }

    public var showsKnowledgeInMenu: Bool {
        headerVisibility(.knowledge) != .hidden
    }

    public var showsShareInMenu: Bool {
        headerVisibility(.share) != .hidden
    }

    public var showsOverviewInTitle: Bool {
        (headerVisibility(.overview) ?? .pinned) == .pinned
    }

    public var showsOverviewInMore: Bool {
        headerVisibility(.overview) == .more
    }

    public var showsOverviewInMenu: Bool {
        headerVisibility(.overview) != .hidden
    }

    /// Whether the macOS Loom session header's overflow menu may expose the Terminal action.
    public var allowsMacTerminalMoreMenu: Bool {
        scope == .mac && effectiveHeaderVisibility(.terminal) == .more
    }

    /// The first eligible pinned agent header action alongside the native title and overflow menu.
    public func pinnedAgentHeaderAction(
        canFiles: Bool,
        canRename: Bool,
        canTerminal: Bool
    ) -> ConversationHeaderPlacement? {
        guard let header else { return nil }
        return header.entries.lazy.filter { $0.visibility == .pinned }
            .compactMap { ConversationHeaderPlacement(rawValue: $0.id.rawValue) }
            .first { action in
                switch action {
                case .files: canFiles
                case .rename: canRename
                case .terminal: canTerminal
                case .overview, .newChat, .share, .knowledge: false
                }
            }
    }

    // MARK: - Sidebar & Phone Navigation

    public var showsDirectionBadge: Bool {
        SidebarConversationPlacement.directionBadge.shows(in: sidebar)
    }

    public var phoneMessagesPlacement: UIPlacementVisibility? {
        guard scope == .iPhone else { return nil }
        return phoneTabs?.deviceVisibility(of: PhoneTabPlacement.messages)
    }

    // MARK: - Composer & Message Footer

    public func deviceVisibility(of action: ComposerActionPlacement) -> UIPlacementVisibility? {
        composer?.deviceVisibility(of: action.id)
    }

    public func composerVisibility(_ action: ComposerActionPlacement) -> UIPlacementVisibility {
        deviceVisibility(of: action) ?? action.defaultVisibility
    }

    public func showsComposerAction(_ action: ComposerActionPlacement) -> Bool {
        action.shows(in: composer)
    }

    public var composerLocalFilesPlacement: UIPlacementVisibility? {
        composer?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id)
    }

    public func showsComposerLocalFilesSection(hasAttachPanel: Bool) -> Bool {
        !hasAttachPanel || composerLocalFilesPlacement == .more
    }

    public var showsComposerLocalFilesMenuItem: Bool {
        let choice = composerLocalFilesPlacement
        return choice == nil || choice == .more
    }

    public func messageVisibility(_ action: MessageFooterPlacement) -> UIPlacementVisibility {
        action.visibility(in: messages)
    }

    public func messageDeviceChoice(_ action: MessageFooterPlacement) -> UIPlacementVisibility? {
        messages?.deviceVisibility(of: action.id)
    }

    // MARK: - Secondary Regions

    public func secondaryVisibility<Action: SecondaryPlacementAction>(
        _ action: Action,
        in projection: UIPlacementProjection?
    ) -> UIPlacementVisibility {
        action.visibility(in: projection, native: action.defaultVisibility(on: scope))
    }
}

/// Where pending approval / confirmation interaction cards live in the conversation shell.
/// Both Assistant and Agent hosts keep pending decisions reachable independently of optional placements.
public enum ConversationDecisionHost: Equatable, Sendable {
    case assistant
    case agent
    case none
}

/// Protected conversation controls that optional UI placements can never hide or disable.
///
/// Send, Stop (interrupt), Pending Decision Cards (approval/confirmation), and Recovery (retry/resume)
/// belong to the shell host and depend only on conversation/session state, never on `UIPlacementProjection`.
public struct ConversationEssentialControls: Equatable, Sendable {
    public let canSend: Bool
    public let showsStop: Bool
    public let decisionHost: ConversationDecisionHost
    public let showsRecovery: Bool

    public init(
        canSend: Bool,
        isRunning: Bool,
        canInterrupt: Bool,
        hasPendingDecisions: Bool,
        viewingHistory: Bool,
        isAssistant: Bool,
        needsRecovery: Bool
    ) {
        self.canSend = canSend
        self.showsStop = isRunning && canInterrupt && !canSend
        self.decisionHost = Self.decisionHost(
            hasPendingDecisions: hasPendingDecisions,
            viewingHistory: viewingHistory,
            isAssistant: isAssistant
        )
        self.showsRecovery = needsRecovery
    }

    public var showsPendingDecisions: Bool {
        decisionHost != .none
    }

    public static func decisionHost(
        hasPendingDecisions: Bool,
        viewingHistory: Bool,
        isAssistant: Bool
    ) -> ConversationDecisionHost {
        guard hasPendingDecisions, !viewingHistory else { return .none }
        return isAssistant ? .assistant : .agent
    }
}
