#if os(iOS)
import SwiftUI

/// The existing hand-off field in the detail bar and the instructions form.
struct InboxTargetLabel: View {
    let handOff: InboxHandOffModel
    let bar: Bool

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(handOff.target.symbol).font(Theme.Font.label)
            Text(handOff.destinationTitle).lineLimit(1)
            if handOff.lastTime {
                Chip(text: String(localized: "Last time [Inbox Hand-Off]"), look: .tint(Theme.accent), compact: true)
                    .fixedSize()
            }
            ThemedIcon(Theme.Icon.choices).font(Theme.Font.label).foregroundStyle(.secondary)
        }
        .font(Theme.Font.secondaryStrong)
        .foregroundStyle(Theme.accent)
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.sm)
        .background(Theme.accent.opacity(0.12), in: .capsule)
        .frame(maxWidth: bar ? (handOff.lastTime ? Theme.Size.box200 : Theme.Size.box120) : .infinity, alignment: .leading)
        .fixedSize(horizontal: false, vertical: true)
        // The plain button includes the space after the leading capsule, especially in the form.
        .contentShape(.rect)
    }
}

/// InboxDetailView owns the hand-off placement, including More. Only an existing
/// field can present this drawer. Opening New Agent waits for the drawer to leave.
struct InboxDestinationDrawer: ViewModifier {
    let handOff: InboxHandOffModel
    let bar: Bool
    @Binding var showing: Bool
    let newAgent: () -> Void
    @State private var startAgent = false

    func body(content: Content) -> some View {
        content
            .buttonStyle(.plain)
            .disabled(handOff.sending || handOff.preparing || handOff.queued != nil)
            .accessibilityLabel(String(localized: "Hand To"))
            .accessibilityValue(handOff.lastTime ? String(localized: "\(handOff.destinationTitle), last time") : handOff.destinationTitle)
            .accessibilityIdentifier("handoff-target")
            .task { await handOff.restore(bar: bar) }
            .sheet(isPresented: $showing, onDismiss: {
                if startAgent {
                    startAgent = false
                    newAgent()
                }
            }) {
                if let route = handOff.route {
                    InboxHandOffPicker(route: route, selection: handOff.selectionReady ? handOff.target : nil) { target, title in
                        if let target { handOff.choose(target, title: title, bar: bar) }
                        else { startAgent = true }
                        showing = false
                    }
                    .presentationDetents([.medium, .large])
                    .presentationDragIndicator(.visible)
                }
            }
    }
}

extension InboxHandOffModel {
    var destinationTitle: String {
        guard selectionReady else { return String(localized: "Hand To") }
        return name(target)
    }

    func name(_ target: Target) -> String {
        switch target {
        case .main: String(localized: "Main Chat")
        case .newChat: String(localized: "New Chat [Inbox Hand-Off]")
        case .agent: selectionTitle ?? String(localized: "Agent")
        case .conversation: selectionTitle ?? String(localized: "Chats")
        }
    }
}

extension InboxHandOffModel.Target {
    @MainActor var symbol: String {
        switch self {
        case .main: Theme.Icon.persona
        case .newChat: Theme.Icon.newConversation
        case .agent: Theme.Icon.agents
        case .conversation: Theme.Icon.conversation
        }
    }
}

private struct InboxHandOffPicker: View {
    typealias Target = InboxHandOffModel.Target
    typealias Group = AssistantFullSearch.Scope
    let route: InboxHandOffRoute
    let selection: Target?
    let choose: (Target?, String?) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var group: Group
    @State private var rows: [InboxDestination] = []
    @State private var first: [InboxDestination] = []
    @State private var loading = true
    @State private var failed = false
    @State private var attempt = 0
    @State private var loaded: Group?

    private struct ExpandedGroup: Identifiable {
        let id: Group
        let rows: [InboxDestination]
    }

    @State private var expanded: ExpandedGroup?
    @State private var picked: InboxDestination?

    init(route: InboxHandOffRoute, selection: Target?, choose: @escaping (Target?, String?) -> Void) {
        self.route = route
        self.selection = selection
        self.choose = choose
        if case .agent? = selection { _group = State(initialValue: .agents) }
        else { _group = State(initialValue: .chats) }
    }

    var body: some View {
        NavigationStack {
            VStack(spacing: Theme.Space.s) {
                SegmentedChoice(String(localized: "Hand To"), [
                    (Group.chats, String(localized: "Chats")), (.agents, String(localized: "Agent"))
                ], selection: $group)
                .padding(.horizontal, Theme.Space.page)
                List {
                    if group == .chats {
                        fixed(.main, String(localized: "Main Chat"))
                        fixed(.newChat, String(localized: "New Chat [Inbox Hand-Off]"))
                    } else {
                        fixed(nil, String(localized: "New Agent…"))
                    }
                    if loading || loaded != group {
                        ProgressView()
                    } else if failed {
                        Button("Retry", action: retry)
                    } else {
                        ForEach(first) { row in destination(row, id: "handoff-destination") { select(row) } }
                    }
                }
                .listStyle(.plain)
                .safeAreaInset(edge: .bottom) {
                    Button(action: expand) {
                        Label("More…", systemImage: Theme.Icon.search).lineLimit(1)
                            .frame(maxWidth: .infinity).padding(.vertical, Theme.Space.sm)
                    }
                    .background(.bar)
                    .disabled(loading || loaded != group || failed)
                    .accessibilityIdentifier("handoff-more")
                }
            }
            .navigationTitle("Hand To")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose { dismiss() } }
            .task(id: group) { await load() }
            .id(attempt)
            .fullScreenCover(item: $expanded, onDismiss: {
                if let picked { select(picked) }
            }) { page in
                InboxHandOffSearch(route: route, group: page.id, rows: page.rows) { row in
                    destination(row, id: "handoff-result") {
                        picked = row
                        expanded = nil
                    }
                }
            }
        }
    }

    private func retry() {
        loading = true
        attempt += 1
    }

    private func expand() {
        picked = nil
        expanded = ExpandedGroup(id: group, rows: rows)
    }

    /// New Agent opens its prefilled form and never becomes the selected destination.
    private func fixed(_ target: Target?, _ name: String) -> some View {
        let selected = target != nil && selection == target
        let id = target.map { "handoff-\($0.stored)" } ?? "handoff-new-agent"
        return CheckRow(on: selected, title: name, id: id) {
            choose(target, nil)
        } content: {
            Label(name, systemImage: target?.symbol ?? Theme.Icon.add).lineLimit(1)
        }
        .accessibilityLabel(Text(name))
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private func select(_ row: InboxDestination) {
        choose(row.agent == nil ? .conversation(row.id) : .agent(row.id), row.title.isEmpty ? nil : row.title)
    }

    private func destination(_ row: InboxDestination, id: String, action: @escaping () -> Void) -> some View {
        let target: Target = row.agent == nil ? .conversation(row.id) : .agent(row.id)
        let title = row.title.isEmpty ? String(localized: "Chats") : row.title
        let label = [title, row.hit?.snippet, row.machine, row.explanation].compactMap { $0 }.joined(separator: ", ")
        return CheckRow(on: selection == target, title: label, id: id, action: action) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(row.pinned ? Theme.Icon.pinned : target.symbol)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).lineLimit(1)
                    if let hit = row.hit { SearchSaidLine(hit: hit) }
                    if let machine = row.machine { Text(machine).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1) }
                }
                Spacer()
                if let reason = row.explanation {
                    Text(reason).font(Theme.Font.caption).lineLimit(1)
                }
            }
        }
        .disabled(row.reason != nil)
        .accessibilityAddTraits(selection == target ? .isSelected : [])
    }

    private func load() async {
        loading = true
        failed = false
        do {
            let page = try await route.page()
            let all: [InboxDestination]
            if group == .chats {
                let pins = try await route.chatPins()
                all = route.chats(page, pins: pins)
            } else {
                all = try await route.agents(page)
            }
            _ = try route.client()
            rows = all
            first = InboxDestination.listed(all, more: false)
        } catch {
            guard !Task.isCancelled else { return }
            failed = true
        }
        loaded = group
        loading = false
    }
}

private struct InboxHandOffSearch<Row: View>: View {
    let route: InboxHandOffRoute
    let group: AssistantFullSearch.Scope
    let rows: [InboxDestination]
    let row: (InboxDestination) -> Row
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var matches: [InboxDestination] = []
    @State private var partial = false
    @State private var searching = false

    var body: some View {
        NavigationStack {
            List {
                if searching { ProgressView() }
                if partial { Text("Some messages may be missing from search.").font(Theme.Font.caption).foregroundStyle(.secondary) }
                if matches.isEmpty && !searching { Text("No results").foregroundStyle(.secondary) }
                ForEach(matches, content: row)
            }
            .listStyle(.plain)
            .scrollDismissesKeyboard(.interactively)
            .navigationTitle(group == .chats ? String(localized: "Chats") : String(localized: "Agent"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button { dismiss() } label: { Label("Back", systemImage: Theme.Icon.back) }
                        .keyboardShortcut(.cancelAction)
                        .accessibilityIdentifier("handoff-back")
                }
            }
            .pageSearchable(text: $query, placement: .navigationBarDrawer(displayMode: .always), prompt: String(localized: "Search"))
            .searchPresentationToolbarBehavior(.avoidHidingContent)
            .accessibilityAction(.escape) { dismiss() }
            .task(id: query) { await search(AssistantChatSearch.trimmed(query)) }
        }
    }

    private func search(_ q: String) async {
        partial = false
        matches = InboxDestination.listed(rows, more: true, query: q)
        searching = !q.isEmpty
        guard searching else { return }
        do {
            try await Task.sleep(for: AssistantChatSearch.settle)
            let api = try route.client()
            if group == .chats {
                guard route.model.hubFeatures.contains(AssistantChatSearch.feature) else { throw URLError(.unsupportedURL) }
                let answer: AssistantSearchAnswer = try await api.getDecodedOffMain("/api/v1/assistant/search", query: ["q": q, "limit": "50"])
                _ = try route.client()
                matches = InboxDestination.listed(rows, more: true, query: q, chats: answer)
                partial = answer.partial || answer.results.count == 50
            } else {
                guard let hits = try await api.searchAgentSessions(q, limit: 50) else { throw URLError(.unsupportedURL) }
                _ = try route.client()
                partial = hits.count == 50
                let keys = hits.filter { route.model.itemManager($0.manager) == route.manager }.map(\.key)
                matches = InboxDestination.listed(rows, more: true, query: q, agents: Set(keys))
            }
        } catch {
            guard !Task.isCancelled else { return }
            partial = true
        }
        searching = false
    }
}
#endif
