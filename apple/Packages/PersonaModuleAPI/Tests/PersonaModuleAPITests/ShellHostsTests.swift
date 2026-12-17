import Foundation
import PersonaModuleAPI
import PersonaWire
import Testing

struct ShellHostsTests {
    private func projection(
        _ region: UIPlacementRegion,
        scope: AppleUIPlacementScope,
        entries: [(UIPlacementID, UIPlacementVisibility)],
        hosts: [String]? = nil
    ) -> UIPlacementProjection {
        let hostList = hosts ?? (scope == .mac ? ["macos"] : ["ios"])
        let baseline = UIPlacementBucket(
            scope: .init("global"),
            regionId: region.id,
            entries: entries.map { UIPlacementEntry(id: $0.0, binding: .init(hosts: hostList), visibility: .more) }
        )
        let override = UIPlacementBucket(
            scope: .init(scope.rawValue),
            regionId: region.id,
            entries: entries.map { UIPlacementEntry(id: $0.0, visibility: $0.1) }
        )
        return UIPlacementProjection(
            layout: .init(baseline: [baseline], overrides: [override]),
            recommendation: .init(baseline: [baseline]),
            scope: scope,
            region: region
        )
    }

    @MainActor
    @Test func readerRegistersCanonicalRegionsPerScope() async {
        let data = Data(#"""
        {"layout":{"owner":{"kind":"hub_public","hub_scope":"example","manager_id":"layout"},"revision":"1"},
         "recommendation":{"digest":"example","baseline":[]}}
        """#.utf8)
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example", managerId: .init("layout"))
        let hello = UIPlacementHello(features: [UIPlacementHello.feature], owner: owner)

        for scope in AppleUIPlacementScope.allCases {
            let reader = AppleShellPlacements.makeReader(for: scope)
            await reader.hello(hello) { data }?.value
            #expect(reader.projection != nil)
            #expect(reader.projection(in: MessageProcessBlock.regionID) != nil)
            #expect(reader.projection(in: SidebarConversationPlacement.region.id) != nil)
            #expect(reader.projection(in: SecondaryPlacementRegion.inboxList.id) != nil)
            #expect(reader.projection(in: SecondaryPlacementRegion.agentDirectory.id) != nil)
            #expect((reader.projection(in: MessageFooterPlacement.region.id) != nil) == (scope != .mac))
            #expect((reader.projection(in: ComposerActionPlacement.region.id) != nil) == (scope != .mac))
            #expect((reader.projection(in: PhoneTabPlacement.region.id) != nil) == (scope == .iPhone))
        }
    }

    @Test func legacyDefaultsPreserveInstallAndUpgradeBehaviorAcrossScopes() {
        for scope in AppleUIPlacementScope.allCases {
            let placements = AppleShellPlacements(scope: scope)
            #expect(placements.showsNewChatShortcut)
            #expect(!placements.showsNewChatInMore)
            #expect(!placements.showsKnowledgeShortcut)
            #expect(placements.showsKnowledgeInMenu)
            #expect(placements.showsShareInMenu)
            #expect(placements.showsOverviewInTitle)
            #expect(!placements.showsOverviewInMore)
            #expect(placements.showsOverviewInMenu)
            #expect(!placements.showsDirectionBadge)
            #expect(placements.phoneMessagesPlacement == nil)
            #expect(!placements.allowsMacTerminalMoreMenu)
            #expect(placements.effectiveHeaderVisibility(.terminal) == (scope == .mac ? .pinned : .more))
            #expect(placements.composerVisibility(.openAttachments) == .pinned)
            #expect(placements.composerVisibility(.model) == .pinned)
            #expect(placements.composerVisibility(.dictation) == .pinned)
            #expect(placements.composerVisibility(.expand) == .pinned)
            #expect(placements.showsComposerLocalFilesSection(hasAttachPanel: false))
            #expect(!placements.showsComposerLocalFilesSection(hasAttachPanel: true))
            #expect(placements.showsComposerLocalFilesMenuItem)
            #expect(placements.messageVisibility(.copy) == .more)
            #expect(placements.messageDeviceChoice(.shareImage) == nil)
            #expect(placements.secondaryVisibility(InboxListPlacement.history, in: nil) == .pinned)
            #expect(placements.secondaryVisibility(AgentDirectoryPlacement.search, in: nil) == (scope == .mac ? .pinned : .hidden))
            #expect(placements.secondaryVisibility(AgentDirectoryPlacement.filters, in: nil) == .pinned)
        }
    }

    @Test func macTerminalMoreMenuOnlyOpensWhenTerminalIsInMore() {
        let pinned = AppleShellPlacements(
            scope: .mac,
            header: projection(ConversationHeaderPlacement.region, scope: .mac, entries: [(ConversationHeaderPlacement.terminal.id, .pinned)])
        )
        let more = AppleShellPlacements(
            scope: .mac,
            header: projection(ConversationHeaderPlacement.region, scope: .mac, entries: [(ConversationHeaderPlacement.terminal.id, .more)])
        )
        let hidden = AppleShellPlacements(
            scope: .mac,
            header: projection(ConversationHeaderPlacement.region, scope: .mac, entries: [(ConversationHeaderPlacement.terminal.id, .hidden)])
        )
        let iosMore = AppleShellPlacements(
            scope: .iPhone,
            header: projection(ConversationHeaderPlacement.region, scope: .iPhone, entries: [(ConversationHeaderPlacement.terminal.id, .more)])
        )

        #expect(!pinned.allowsMacTerminalMoreMenu)
        #expect(more.allowsMacTerminalMoreMenu)
        #expect(!hidden.allowsMacTerminalMoreMenu)
        #expect(!iosMore.allowsMacTerminalMoreMenu)
    }

    @Test func hidingAllOptionalPlacementsPreservesEssentialConversationControls() {
        let allHeaderHidden = projection(
            ConversationHeaderPlacement.region,
            scope: .iPhone,
            entries: ConversationHeaderPlacement.allCases.map { ($0.id, .hidden) }
        )
        let allMessagesHidden = projection(
            MessageFooterPlacement.region,
            scope: .iPhone,
            entries: MessageFooterPlacement.allCases.map { ($0.id, .hidden) }
        )
        let allComposerHidden = projection(
            ComposerActionPlacement.region,
            scope: .iPhone,
            entries: ComposerActionPlacement.allCases.map { ($0.id, .hidden) }
        )
        let allSidebarHidden = projection(
            UIPlacementRegion(
                id: SidebarConversationPlacement.region.id,
                entries: Set(SidebarConversationPlacement.allCases.map(\.id))
            ),
            scope: .iPhone,
            entries: SidebarConversationPlacement.allCases.map { ($0.id, .hidden) }
        )
        let allTabsHidden = projection(
            PhoneTabPlacement.region,
            scope: .iPhone,
            entries: [(PhoneTabPlacement.messages, .hidden)]
        )

        let hiddenLayout = AppleShellPlacements(
            scope: .iPhone,
            header: allHeaderHidden,
            messages: allMessagesHidden,
            composer: allComposerHidden,
            sidebar: allSidebarHidden,
            phoneTabs: allTabsHidden
        )

        // All optional controls are hidden.
        #expect(!hiddenLayout.showsNewChatShortcut)
        #expect(!hiddenLayout.showsNewChatInMore)
        #expect(!hiddenLayout.showsKnowledgeShortcut)
        #expect(!hiddenLayout.showsKnowledgeInMenu)
        #expect(!hiddenLayout.showsShareInMenu)
        #expect(!hiddenLayout.showsOverviewInTitle)
        #expect(!hiddenLayout.showsOverviewInMenu)
        #expect(!hiddenLayout.showsDirectionBadge)
        #expect(hiddenLayout.phoneMessagesPlacement == UIPlacementVisibility.hidden)
        #expect(hiddenLayout.composerVisibility(.openAttachments) == .hidden)
        #expect(hiddenLayout.composerVisibility(.model) == .hidden)
        #expect(hiddenLayout.composerVisibility(.dictation) == .hidden)
        #expect(hiddenLayout.composerVisibility(.expand) == .hidden)
        #expect(!hiddenLayout.showsComposerAction(.voiceCall))
        #expect(!hiddenLayout.showsComposerLocalFilesMenuItem)
        #expect(hiddenLayout.messageVisibility(.copy) == .hidden)
        #expect(hiddenLayout.messageVisibility(.selectMessages) == .hidden)
        #expect(hiddenLayout.pinnedAgentHeaderAction(canFiles: true, canRename: true, canTerminal: true) == nil)

        // Essential controls remain reachable and unaffected by optional placement state.
        let sending = ConversationEssentialControls(
            canSend: true,
            isRunning: true,
            canInterrupt: true,
            hasPendingDecisions: true,
            viewingHistory: false,
            isAssistant: true,
            needsRecovery: true
        )
        #expect(sending.canSend)
        #expect(!sending.showsStop)
        #expect(sending.decisionHost == .assistant)
        #expect(sending.showsPendingDecisions)
        #expect(sending.showsRecovery)

        let running = ConversationEssentialControls(
            canSend: false,
            isRunning: true,
            canInterrupt: true,
            hasPendingDecisions: true,
            viewingHistory: false,
            isAssistant: false,
            needsRecovery: true
        )
        #expect(!running.canSend)
        #expect(running.showsStop)
        #expect(running.decisionHost == .agent)
        #expect(running.showsPendingDecisions)
        #expect(running.showsRecovery)

        let history = ConversationEssentialControls(
            canSend: false,
            isRunning: false,
            canInterrupt: false,
            hasPendingDecisions: true,
            viewingHistory: true,
            isAssistant: false,
            needsRecovery: false
        )
        #expect(history.decisionHost == .none)
        #expect(!history.showsPendingDecisions)
    }
}
